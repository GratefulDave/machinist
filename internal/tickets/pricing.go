package tickets

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"os"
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
	// Earlier releases stored a range for a step with only a token total.
	if _, err := s.q().ExecContext(ctx, `UPDATE run_stages SET estimated_cost=NULL,estimated_cost_high=NULL WHERE estimated_cost_high IS NOT NULL`); err != nil {
		return err
	}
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
		if _, err := s.q().ExecContext(ctx, `UPDATE run_stages SET estimated_cost=?,no_list_price=? WHERE run=? AND position=?`,
			r.stage.EstimatedCost, boolToInt(r.stage.NoListPrice), r.run, r.position); err != nil {
			return err
		}
	}
	return nil
}

// stepUsage is what a step of an earlier release spent, as read from the
// agents' own session files.
type stepUsage struct {
	Run      string `json:"run_id"`
	Position int    `json:"position"`
	// Tokens is the step's stored total, which says the row is the one meant.
	Tokens int64 `json:"step_tokens"`
	// Split is the tokens whose cost is not already stored as reported.
	Split []protocol.TokenUse `json:"split"`
	// Model, when set, names the model of an agent that recorded none.
	Model string `json:"model"`
}

// ImportStepUsage gives steps stored without tokens by kind the ones in the
// file at path, for PriceStages to price. A step that has them is left alone,
// so reading the file again changes nothing. No file is not an error.
func (s *Store) ImportStepUsage(ctx context.Context, path string) error {
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var steps []stepUsage
	if err := json.Unmarshal(body, &steps); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return s.inTx(ctx, func(tx querier) error {
		for _, step := range steps {
			if len(step.Split) == 0 || slices.ContainsFunc(step.Split, negative) {
				continue
			}
			var stored string
			err := tx.QueryRowContext(ctx, `SELECT agents FROM run_stages
  WHERE run=? AND position=? AND tokens=? AND token_split='' AND cost_unknown<>0`, step.Run, step.Position, step.Tokens).Scan(&stored)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			var agents []protocol.Agent
			if step.Model != "" && json.Unmarshal([]byte(stored), &agents) == nil {
				for i := range agents {
					if agents[i].Model == "" {
						agents[i].Model, agents[i].ModelSource = step.Model, protocol.ModelReported
						named, err := json.Marshal(agents)
						if err != nil {
							return err
						}
						stored = string(named)
					}
				}
			}
			split, err := json.Marshal(step.Split)
			if err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE run_stages SET token_split=?,agents=?,estimated_cost=NULL,no_list_price=0 WHERE run=? AND position=?`,
				string(split), stored, step.Run, step.Position); err != nil {
				return err
			}
		}
		return nil
	})
}

func negative(use protocol.TokenUse) bool {
	return min(use.Input, use.CacheRead, use.CacheWrite, use.Output) < 0
}

// priceStage estimates what a step spent and did not report, from its tokens
// by kind. A step with only a token total keeps what its runner estimated, and
// is otherwise left without a price rather than guessed at. A step whose model
// has no price says so and is never counted as free.
func priceStage(stage *protocol.StageResult, list prices.List) {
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
}
