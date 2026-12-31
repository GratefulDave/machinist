package tickets

import (
	"context"
	"database/sql"
	"fmt"
	"math"
	"strings"
	"time"
)

// CIRun is what one GitHub workflow run cost on runners that are paid for.
// Own and free runners cost nothing.
type CIRun struct {
	Repo    string
	ID      int64
	Attempt int
	Branch  string
	Created time.Time
	Minutes int
	USD     float64
}

// SaveCIRun stores a run. A later attempt replaces the earlier figures, which
// it includes.
func (s *Store) SaveCIRun(ctx context.Context, run CIRun) error {
	_, err := s.q().ExecContext(ctx, `INSERT INTO ci_runs(repo,run_id,attempt,branch,created_at,minutes,usd) VALUES(?,?,?,?,?,?,?)
  ON CONFLICT(repo,run_id) DO UPDATE SET attempt=excluded.attempt,minutes=excluded.minutes,usd=excluded.usd`,
		run.Repo, run.ID, run.Attempt, run.Branch, stamp(run.Created), run.Minutes, run.USD)
	return err
}

// CIRead says which attempt of each of a repository's runs since then is
// stored, and when the newest of them was created.
func (s *Store) CIRead(ctx context.Context, repo string, since time.Time) (map[int64]int, time.Time, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT run_id,attempt,created_at FROM ci_runs WHERE repo=? AND created_at>=?`, repo, stamp(since))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer rows.Close()
	read, newest := map[int64]int{}, ""
	for rows.Next() {
		var id int64
		var attempt int
		var created string
		if err := rows.Scan(&id, &attempt, &created); err != nil {
			return nil, time.Time{}, err
		}
		read[id], newest = attempt, max(newest, created)
	}
	at, _ := time.Parse(time.RFC3339Nano, newest)
	return read, at, rows.Err()
}

// Repos lists every repository a job was made for.
func (s *Store) Repos(ctx context.Context) ([]string, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT DISTINCT repo FROM tickets WHERE repo<>'' ORDER BY repo`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var repos []string
	for rows.Next() {
		var repo string
		if err := rows.Scan(&repo); err != nil {
			return nil, err
		}
		repos = append(repos, repo)
	}
	return repos, rows.Err()
}

// TicketCI is what a job's CI cost: the runs on its branch.
func (s *Store) TicketCI(ctx context.Context, ticket Ticket) (float64, error) {
	var usd float64
	err := s.q().QueryRowContext(ctx, `SELECT COALESCE(SUM(usd),0) FROM ci_runs WHERE repo=? AND branch=?`, ticket.Repo, ticket.Branch()).Scan(&usd)
	return usd, err
}

// Spend is what one job's runs and branch CI cost, matching the job page
// and dashboard merged-job totals.
type Spend struct {
	AgentCost     float64
	CICost        float64
	Total         float64
	Tokens        int64
	HasAgentPrice bool
	UnknownStages bool
}

// TicketSpend adds up a job's reported and estimated run/stage costs plus its
// branch CI cost.
func (s *Store) TicketSpend(ctx context.Context, ticket Ticket) (Spend, error) {
	rows, err := s.q().QueryContext(ctx, `SELECT
  COALESCE(r.tokens,(SELECT CAST(SUM(s.tokens) AS BIGINT) FROM run_stages s WHERE s.run=r.id),0),
  COALESCE(r.cost,(SELECT SUM(s.cost) FROM run_stages s WHERE s.run=r.id)),
  COALESCE((SELECT SUM(s.estimated_cost) FROM run_stages s WHERE s.run=r.id),0),
  EXISTS (SELECT 1 FROM run_stages s WHERE s.run=r.id AND `+unpricedStage+`)
  FROM runs r WHERE r.ticket_id=?`, ticket.ID)
	if err != nil {
		return Spend{}, err
	}
	defer rows.Close()
	var spend Spend
	for rows.Next() {
		var tokens int64
		var cost sql.NullFloat64
		var estimated float64
		var unpriced bool
		if err := rows.Scan(&tokens, &cost, &estimated, &unpriced); err != nil {
			return Spend{}, err
		}
		spend.Tokens += tokens
		spend.AgentCost += cost.Float64 + estimated
		spend.HasAgentPrice = spend.HasAgentPrice || cost.Valid || estimated > 0
		spend.UnknownStages = spend.UnknownStages || unpriced
	}
	if err := rows.Err(); err != nil {
		return Spend{}, err
	}
	ciCost, err := s.TicketCI(ctx, ticket)
	if err != nil {
		return Spend{}, err
	}
	spend.CICost = ciCost
	spend.Total = spend.AgentCost + ciCost
	return spend, nil
}

func formatUSD(value float64) string {
	rounded := math.Round(value*100) / 100
	if rounded < 0 {
		rounded = 0
	}
	raw := fmt.Sprintf("%.2f", rounded)
	if rounded < 1000 {
		return "$" + raw
	}
	whole, frac, _ := strings.Cut(raw, ".")
	var grouped strings.Builder
	for i, ch := range whole {
		if i > 0 && (len(whole)-i)%3 == 0 {
			grouped.WriteByte(',')
		}
		grouped.WriteRune(ch)
	}
	return "$" + grouped.String() + "." + frac
}

func formatSmallUSD(value float64) string {
	if value > 0 && value < 0.005 {
		return "under $0.01"
	}
	return formatUSD(value)
}

// FormatSpendSummary renders a job's spend for GitHub comments without a "+"
// suffix. It returns "" when no spend or unknown-price stage was recorded.
func FormatSpendSummary(spend Spend) string {
	if !spend.HasAgentPrice && spend.CICost <= 0 && !spend.UnknownStages {
		return ""
	}
	if !spend.HasAgentPrice && spend.CICost <= 0 && spend.UnknownStages {
		return "price not known"
	}
	total := formatSmallUSD(spend.Total)
	if spend.CICost > 0 {
		if !spend.UnknownStages {
			return fmt.Sprintf("%s (Agents %s · CI %s)", total, formatUSD(spend.AgentCost), formatSmallUSD(spend.CICost))
		}
		return fmt.Sprintf("%s (CI %s; some agent steps had no list price)", total, formatSmallUSD(spend.CICost))
	}
	if !spend.UnknownStages {
		return total
	}
	return fmt.Sprintf("%s (some steps had no list price)", total)
}

// ciStats adds what CI cost to the spend since first and since the month
// began. A job's CI counts as list-price spend of the day it ran; CI on a
// branch no job owns is only shown on its own.
func (s *Store) ciStats(ctx context.Context, stats *Stats, first, month time.Time, repo string, index map[string]int, presets, repos, sources map[string]*StatsGroup) error {
	owners := map[[2]string][2]string{}
	where, args := repoClause("repo", repo, nil)
	rows, err := s.q().QueryContext(ctx, `SELECT id,repo,agent,origin FROM tickets WHERE 1=1`+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var ticket Ticket
		var preset, source string
		if err := rows.Scan(&ticket.ID, &ticket.Repo, &preset, &source); err != nil {
			return err
		}
		owners[[2]string{ticket.Repo, ticket.Branch()}] = [2]string{preset, source}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	since := first
	if month.Before(since) {
		since = month
	}
	where, args = repoClause("repo", repo, []any{stamp(since)})
	runs, err := s.q().QueryContext(ctx, `SELECT repo,branch,created_at,usd FROM ci_runs WHERE usd>0 AND created_at>=?`+where, args...)
	if err != nil {
		return err
	}
	defer runs.Close()
	for runs.Next() {
		var repoName, branch, created string
		var usd float64
		if err := runs.Scan(&repoName, &branch, &created, &usd); err != nil {
			return err
		}
		inRange := created >= stamp(first)
		owner, owned := owners[[2]string{repoName, branch}]
		if !owned {
			if inRange && !strings.HasPrefix(branch, "machinist/") {
				stats.CIOutside += usd
			}
			continue
		}
		if created >= stamp(month) {
			stats.MonthSpend.EstimatedCost += usd
			stats.MonthSpend.CICost += usd
		}
		if !inRange {
			continue
		}
		stats.EstimatedCost += usd
		stats.CICost += usd
		if i, ok := index[created[:len(time.DateOnly)]]; ok {
			stats.Daily[i].EstimatedCost += usd
		}
		for _, group := range []*StatsGroup{presets[owner[0]], repos[repoName], sources[owner[1]]} {
			if group != nil {
				group.EstimatedCost += usd
			}
		}
	}
	return runs.Err()
}
