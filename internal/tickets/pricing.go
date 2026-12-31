package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"time"

	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

// priceList is the last good downloaded list, or the built-in one when there
// is none.
func (s *Store) priceList(ctx context.Context) (prices.List, error) {
	var body string
	err := s.q().QueryRowContext(ctx, `SELECT body FROM price_list WHERE id=1`).Scan(&body)
	if errors.Is(err, sql.ErrNoRows) {
		return prices.Builtin(), nil
	}
	if err != nil {
		return nil, err
	}
	var list prices.List
	if err := json.Unmarshal([]byte(body), &list); err != nil || len(list) == 0 {
		return prices.Builtin(), nil
	}
	return list, nil
}

// PricesFetchedAt is when the stored list was downloaded, or zero.
func (s *Store) PricesFetchedAt(ctx context.Context) (time.Time, error) {
	var at string
	err := s.q().QueryRowContext(ctx, `SELECT fetched_at FROM price_list WHERE id=1`).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, nil
	}
	if err != nil {
		return time.Time{}, err
	}
	return time.Parse(time.RFC3339Nano, at)
}

// SetPrices keeps a checked list as the current one and prices the steps that
// had no price until now. Estimates already made stay as they were.
func (s *Store) SetPrices(ctx context.Context, list prices.List) error {
	body, err := json.Marshal(list)
	if err != nil {
		return err
	}
	if _, err := s.q().ExecContext(ctx, `INSERT INTO price_list(id,fetched_at,body) VALUES(1,?,?)
  ON CONFLICT(id) DO UPDATE SET fetched_at=excluded.fetched_at,body=excluded.body`, stamp(s.now()), string(body)); err != nil {
		return err
	}
	return s.PriceStages(ctx)
}

// PriceStages estimates the steps with tokens that have no price yet,
// including those recorded before Machinist kept tokens by kind.
func (s *Store) PriceStages(ctx context.Context) error {
	list, err := s.priceList(ctx)
	if err != nil {
		return err
	}
	rows, err := s.q().QueryContext(ctx, `SELECT run,position,tokens,cost,agents,token_split FROM run_stages
  WHERE cost_unknown<>0 AND (estimated_cost IS NULL OR no_list_price<>0)`)
	if err != nil {
		return err
	}
	defer rows.Close()
	type row struct {
		run      string
		position int
		stage    protocol.StageResult
	}
	var found []row
	for rows.Next() {
		var r row
		var tokens sql.NullInt64
		var cost sql.NullFloat64
		var agents, split string
		if err := rows.Scan(&r.run, &r.position, &tokens, &cost, &agents, &split); err != nil {
			return err
		}
		r.stage.CostUnknown, r.stage.NoListPrice = true, true
		if tokens.Valid {
			r.stage.Tokens = &tokens.Int64
		}
		if cost.Valid {
			r.stage.Cost = &cost.Float64
		}
		// Unreadable values leave the step unpriced.
		_ = json.Unmarshal([]byte(agents), &r.stage.Agents)
		_ = json.Unmarshal([]byte(split), &r.stage.Unpriced)
		found = append(found, r)
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, r := range found {
		priceStage(&r.stage, list)
		if r.stage.EstimatedCost == nil {
			continue
		}
		if _, err := s.q().ExecContext(ctx, `UPDATE run_stages SET estimated_cost=?,estimated_cost_high=?,no_list_price=? WHERE run=? AND position=?`,
			r.stage.EstimatedCost, r.stage.EstimatedCostHigh, boolToInt(r.stage.NoListPrice), r.run, r.position); err != nil {
			return err
		}
	}
	return nil
}

func negative(use protocol.TokenUse) bool {
	return min(use.Input, use.CacheRead, use.CacheWrite, use.Output) < 0
}

// priceStage estimates what a step spent and did not report. With tokens by
// kind it is one figure. With only the total it is a range, from every token
// read from cache to every token written as output. A step whose model has no
// price says so and is never counted as free.
func priceStage(stage *protocol.StageResult, list prices.List) {
	stage.EstimatedCostHigh = nil
	// Counts below zero are not tokens: neither they nor what a runner made
	// of them is kept.
	if slices.ContainsFunc(stage.Unpriced, negative) {
		stage.Unpriced, stage.EstimatedCost = nil, nil
	}
	if !stage.CostUnknown {
		return
	}
	if len(stage.Unpriced) > 0 {
		total, missing := 0.0, false
		for _, use := range stage.Unpriced {
			price, ok := list.Find(use.Model)
			if !ok {
				missing = true
				continue
			}
			total += price.Cost(use)
		}
		stage.EstimatedCost, stage.NoListPrice = &total, missing
		if missing && total == 0 {
			stage.EstimatedCost = nil
		}
		return
	}
	// An older runner's own estimate stands.
	if stage.EstimatedCost != nil && !stage.NoListPrice {
		return
	}
	if stage.Tokens == nil || *stage.Tokens <= 0 || len(stage.Agents) == 0 {
		return
	}
	low, high := math.Inf(1), 0.0
	for _, agent := range stage.Agents {
		price, ok := list.Find(agent.Model)
		if !ok {
			stage.NoListPrice = true
			return
		}
		low, high = min(low, price.CacheRead), max(high, price.Output)
	}
	low, high = low*float64(*stage.Tokens)/1e6, high*float64(*stage.Tokens)/1e6
	// Part of the total may already be in a reported cost, which the range
	// then leaves out.
	if stage.Cost != nil {
		low, high = 0, max(high-*stage.Cost, 0)
	}
	stage.EstimatedCost, stage.EstimatedCostHigh, stage.NoListPrice = &low, &high, false
}
