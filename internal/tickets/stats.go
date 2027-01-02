package tickets

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"math"
	"path"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

// JobCounts counts jobs by where they are now.
// unpricedStage matches a run_stages row s whose spend is missing from both
// the reported and the estimated totals, in part or whole. The stats'
// cost_unknown counts these, so a total is not shown as complete.
const unpricedStage = "s.cost_unknown<>0 AND (s.estimated_cost IS NULL OR s.no_list_price<>0)"

type JobCounts struct {
	Total     int `json:"total"`
	Active    int `json:"active"`
	Waiting   int `json:"waiting"`
	Done      int `json:"done"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

// RunCounts counts the runs that ended. Timed-out and lost runs are failed.
type RunCounts struct {
	Total     int `json:"total"`
	Succeeded int `json:"succeeded"`
	Failed    int `json:"failed"`
	Cancelled int `json:"cancelled"`
}

// Spread is the median and 90th percentile of a duration, in milliseconds.
// Both are nil when nothing was measured.
type Spread struct {
	Median *int64 `json:"median"`
	P90    *int64 `json:"p90"`
}

// StatsDay is one UTC day: the jobs created, the runs that ended, the pull
// requests opened and merged, spend, human touches, and how many times each
// step ran.
type StatsDay struct {
	Day       string `json:"day"`
	Jobs      int    `json:"jobs"`
	Succeeded int    `json:"succeeded"`
	Failed    int    `json:"failed"`
	Cancelled int    `json:"cancelled"`
	Opened    int    `json:"opened"`
	Merged    int    `json:"merged"`
	// Cost is reported USD spend for runs that ended this day.
	Cost float64 `json:"cost"`
	// EstimatedCost is list price for tokens with no reported cost.
	EstimatedCost float64 `json:"estimated_cost"`
	// HasCost is true when at least one run that ended this day reported a cost.
	HasCost bool `json:"has_cost"`
	// Tokens is the token total for runs that ended this day.
	Tokens int64 `json:"tokens"`
	// CostUnknown is how many runs that ended this day had at least one stage
	// with spend in neither Cost nor EstimatedCost.
	CostUnknown int `json:"cost_unknown"`
	// Touches is the total human touches (replies, reruns and reviews) on pull
	// requests that merged this day.
	Touches int `json:"touches"`
	// Steps counts the steps of the runs that ended this day, by step name.
	// A step that was skipped did not run.
	Steps map[string]int `json:"steps"`
}

// PRCounts counts the pull requests opened and merged in the range.
type PRCounts struct {
	Opened int `json:"opened"`
	Merged int `json:"merged"`
	// MergeRate is the share of the pull requests opened in the range that
	// have merged, from 0 to 1. It is nil when none was opened.
	MergeRate *float64 `json:"merge_rate"`
}

// StatsMergeGate summarises merge-gate verdicts for tickets created in the
// selected range, optionally filtered to one repository.
type StatsMergeGate struct {
	Evaluated    int `json:"evaluated"`
	Approved     int `json:"approved"`
	AutoMerged   int `json:"auto_merged"`
	HeldPolicy   int `json:"held_policy"`
	HeldTripwire int `json:"held_tripwire"`
	LowRisk      int `json:"low_risk"`
	MediumRisk   int `json:"medium_risk"`
	HighRisk     int `json:"high_risk"`
}

// Cycle is how long the jobs whose pull request merged in the range took,
// from the job starting to its pull request merging, and where the time went.
// A job that merged without a review from a person has no review times.
type Cycle struct {
	Merged   int `json:"merged"`
	Reviewed int `json:"reviewed"`
	// ToMerge is started to merged, ToPR started to pull request opened,
	// ToReview pull request opened to its first review from a person, and
	// ReviewToMerge that review to merged.
	ToMerge       Spread `json:"to_merge"`
	ToPR          Spread `json:"to_pr"`
	ToReview      Spread `json:"to_review"`
	ReviewToMerge Spread `json:"review_to_merge"`
}

// MergedJob is one job whose pull request merged in the range.
type MergedJob struct {
	ID       string    `json:"id"`
	Title    string    `json:"title"`
	Repo     string    `json:"repo"`
	PRNumber int       `json:"pr_number,omitempty"`
	MergedIn int       `json:"merged_in,omitempty"`
	MergedAt time.Time `json:"merged_at"`
	// Millis is the job's start to its merge.
	Millis int64 `json:"millis"`
	// Cost and EstimatedCost are the spend of all the job's runs. Priced is
	// false when any of it is unknown, or none was recorded.
	Cost          float64 `json:"cost"`
	EstimatedCost float64 `json:"estimated_cost"`
	Priced        bool    `json:"priced"`
	// CICost is the part of EstimatedCost that its branch's CI cost.
	CICost float64 `json:"ci_cost"`
	// Deleted is true when the job was soft-deleted from Jobs views while
	// keeping its spend and timing history in dashboard totals.
	Deleted bool `json:"deleted,omitempty"`
}

// Touches counts the times a person stepped in on the jobs whose pull request
// merged in the range, up to the merge: replies that ran the job again,
// reruns, and reviews from people. Fewer is better.
type Touches struct {
	Replies int `json:"replies"`
	Reruns  int `json:"reruns"`
	Reviews int `json:"reviews"`
	// PerPR is all touches over the merged pull requests. It is nil when none
	// merged.
	PerPR *float64 `json:"per_pr"`
}

// StewardStats summarises automatic PR Steward fixes and rescued pull requests
// in the selected range.
type StewardStats struct {
	Retries int `json:"retries"`
	Rescued int `json:"rescued"`
}

// StatsGroup is the jobs and spend for one preset, repository or source.
type StatsGroup struct {
	Name      string `json:"name"`
	JobCounts `json:"jobs"`
	// RunMillis is the median length of this group's runs that ended.
	RunMillis *int64  `json:"run_millis"`
	Runs      int     `json:"runs"`
	Tokens    int64   `json:"tokens"`
	Cost      float64 `json:"cost"`
	// EstimatedCost is list price for tokens with no reported cost.
	EstimatedCost float64        `json:"estimated_cost"`
	HasCost       bool           `json:"has_cost"`
	CostUnknown   int            `json:"cost_unknown"`
	MergedPRs     int            `json:"merged_prs"`
	JobCost       JobCostMetrics `json:"job_cost"`
}

// JobCostMetrics summarises finished job outcomes, spend, and per-job cost
// averages. Cancelled jobs are tracked separately and excluded from
// FinishedJobs, FailedJobs, TotalSpend, and all four averages. Unpriced jobs
// are excluded from spend totals and denominators so missing prices never
// deflate averages.
type JobCostMetrics struct {
	FinishedJobs       int     `json:"finished_jobs"`
	SuccessJobs        int     `json:"success_jobs"`
	FailedJobs         int     `json:"failed_jobs"`
	CancelledJobs      int     `json:"cancelled_jobs"`
	PricedJobs         int     `json:"priced_jobs"`
	PricedSuccessJobs  int     `json:"priced_success_jobs"`
	PricedFailedJobs   int     `json:"priced_failed_jobs"`
	UnknownJobs        int     `json:"unknown_jobs"`
	UnknownSuccessJobs int     `json:"unknown_success_jobs"`
	UnknownFailedJobs  int     `json:"unknown_failed_jobs"`
	TotalSpend         float64 `json:"total_spend"`
	SuccessSpend       float64 `json:"success_spend"`
	FailedSpend        float64 `json:"failed_spend"`
	CancelledSpend     float64 `json:"cancelled_spend"`
	// TotalSpendPerSuccess is (SuccessSpend + FailedSpend) / PricedSuccessJobs.
	TotalSpendPerSuccess *float64 `json:"total_spend_per_success"`
	// AvgCostPerJob is (SuccessSpend + FailedSpend) / PricedJobs.
	AvgCostPerJob *float64 `json:"avg_cost_per_job"`
	// AvgCostPerSuccess is SuccessSpend / PricedSuccessJobs.
	AvgCostPerSuccess *float64 `json:"avg_cost_per_success"`
	// AvgCostPerFailed is FailedSpend / PricedFailedJobs.
	AvgCostPerFailed *float64 `json:"avg_cost_per_failed"`
}

// DailyJobCost is one UTC day's finished job cost metrics.
type DailyJobCost struct {
	Day string `json:"day"`
	JobCostMetrics
}

// TimingBucket summarises a set of measured durations in milliseconds.
type TimingBucket struct {
	Count        int    `json:"count"`
	TotalMillis  int64  `json:"total_millis"`
	AvgMillis    *int64 `json:"avg_millis"`
	MedianMillis *int64 `json:"median_millis"`
}

// TimingSplit groups timing buckets by overall finished, successful, and
// failed jobs. Cancelled jobs are excluded.
type TimingSplit struct {
	Total      TimingBucket `json:"total"`
	Successful TimingBucket `json:"successful"`
	Failed     TimingBucket `json:"failed"`
}

// StepTiming summarises duration metrics for one pipeline step.
type StepTiming struct {
	Step   string      `json:"step"`
	Timing TimingSplit `json:"timing"`
}

// PipelineTiming summarises overall and per-step duration metrics for one
// pipeline.
type PipelineTiming struct {
	Pipeline string       `json:"pipeline"`
	Overall  TimingSplit  `json:"overall"`
	Steps    []StepTiming `json:"steps"`
}

// MonthSpend summarises calendar UTC month-to-date spend, tokens and unknown
// cost runs.
type MonthSpend struct {
	// CICost is the part of EstimatedCost that jobs' CI cost.
	CICost float64 `json:"ci_cost"`
	// Month is the UTC calendar month, YYYY-MM.
	Month string  `json:"month"`
	Cost  float64 `json:"cost"`
	// EstimatedCost is list price for tokens with no reported cost.
	EstimatedCost   float64  `json:"estimated_cost"`
	HasCost         bool     `json:"has_cost"`
	Tokens          int64    `json:"tokens"`
	Runs            int      `json:"runs"`
	CostUnknown     int      `json:"cost_unknown"`
	MergedPRs       int      `json:"merged_prs"`
	CostPerMergedPR *float64 `json:"cost_per_merged_pr"`
}

// ModelStats summarises one harness and model across the selected range.
// When Step is non-empty, the figures cover that step only.
type ModelStats struct {
	Step    string `json:"step,omitempty"`
	Harness string `json:"harness"`
	Model   string `json:"model"`
	// Command is the omp script of an Oh My Pi row.
	Command        string   `json:"command,omitempty"`
	Runs           int      `json:"runs"`
	Steps          int      `json:"steps"`
	Passed         int      `json:"passed"`
	Failed         int      `json:"failed"`
	Cancelled      int      `json:"cancelled"`
	PassRate       *float64 `json:"pass_rate"`
	OpenedPRs      int      `json:"opened_prs"`
	MergedPRs      int      `json:"merged_prs"`
	MergeRate      *float64 `json:"merge_rate"`
	DurationMillis Spread   `json:"duration_millis"`
	Tokens         int64    `json:"tokens"`
	Cost           float64  `json:"cost"`
	// EstimatedCost is list price for tokens with no reported cost.
	EstimatedCost  float64  `json:"estimated_cost"`
	HasCost        bool     `json:"has_cost"`
	MedianCost     *float64 `json:"median_cost"`
	MedianEstimate *float64 `json:"median_estimate"`
	// NoListPrice counts steps whose model has no list price.
	NoListPrice  int      `json:"no_list_price"`
	CostUnknown  int      `json:"cost_unknown"`
	TouchesPerPR *float64 `json:"touches_per_pr"`
	ReworkRate   *float64 `json:"rework_rate"`
}

// Stats is what the dashboard shows for the last Days days, optionally filtered
// to one repository.
type Stats struct {
	Days int `json:"days"`
	// Repo is the repository filter when set.
	Repo string `json:"repo,omitempty"`
	// Repositories lists every repository seen in tickets, unfiltered by Repo,
	// so the dashboard filter can switch between them.
	Repositories []string  `json:"repositories"`
	Jobs         JobCounts `json:"jobs"`
	Runs         RunCounts `json:"runs"`
	// SuccessRate is succeeded over succeeded plus failed runs, from 0 to 1.
	// Cancelled runs do not count. It is nil when no run finished.
	SuccessRate *float64 `json:"success_rate"`
	RunMillis   Spread   `json:"run_millis"`
	WaitMillis  Spread   `json:"wait_millis"`
	Tokens      int64    `json:"tokens"`
	Cost        float64  `json:"cost"`
	// EstimatedCost is list price for tokens with no reported cost.
	EstimatedCost   float64  `json:"estimated_cost"`
	HasCost         bool     `json:"has_cost"`
	CostUnknown     int      `json:"cost_unknown"`
	CostPerMergedPR *float64 `json:"cost_per_merged_pr"`
	// CICost is the part of EstimatedCost that jobs' CI cost. CIOutside is CI
	// on branches no job owns, which no total includes.
	CICost     float64      `json:"ci_cost"`
	CIOutside  float64      `json:"ci_outside"`
	MonthSpend MonthSpend   `json:"month_spend"`
	Daily      []StatsDay   `json:"daily"`
	Presets    []StatsGroup `json:"presets"`
	Repos      []StatsGroup `json:"repos"`
	// Sources groups the jobs by where they came from, such as web or linear.
	Sources    []StatsGroup   `json:"sources"`
	Models     []ModelStats   `json:"models"`
	ModelSteps []ModelStats   `json:"model_steps"`
	PRs        PRCounts       `json:"prs"`
	MergeGate  StatsMergeGate `json:"merge_gate"`
	Cycle      Cycle          `json:"cycle"`
	// MergedJobs lists the newest merge first.
	MergedJobs []MergedJob  `json:"merged_jobs"`
	Touches    Touches      `json:"touches"`
	Steward    StewardStats `json:"steward"`
	// Steps names every step that ran in the range, the most run first.
	Steps []string `json:"steps"`
	// JobCost summarises finished job spend and cost-per-job averages.
	JobCost JobCostMetrics `json:"job_cost"`
	// DailyJobCost lists one UTC day's finished job cost metrics in order.
	DailyJobCost []DailyJobCost `json:"daily_job_cost"`
	// PipelineDailyCost maps each pipeline name to its DailyJobCost series.
	PipelineDailyCost map[string][]DailyJobCost `json:"pipeline_daily_cost"`
	// PipelineTimings summarises overall and per-step timings per pipeline.
	PipelineTimings []PipelineTiming `json:"pipeline_timings"`
	// StepTimings summarises overall timings per step across pipelines.
	StepTimings []StepTiming `json:"step_timings"`
}

func countJob(counts *JobCounts, state string) {
	counts.Total++
	switch state {
	case StateWorking:
		counts.Active++
	case StateWaiting:
		counts.Waiting++
	case StatePRReady, StateDone:
		counts.Done++
	case StateCancelled:
		counts.Cancelled++
	default:
		counts.Failed++
	}
}

func repoClause(column, repo string, args []any) (string, []any) {
	if repo == "" {
		return "", args
	}
	return " AND " + column + "=?", append(args, repo)
}

// Stats summarises the jobs created and runs ended in the last days days,
// today included. A non-empty repo restricts every figure (except Repositories)
// to that repository.
func (s *Store) Stats(ctx context.Context, days int, repo string) (Stats, error) {
	now := s.now().UTC()
	today := now.Truncate(24 * time.Hour)
	first := today.AddDate(0, 0, 1-days)
	stats := Stats{
		Days:              days,
		Repo:              repo,
		Repositories:      []string{},
		Daily:             make([]StatsDay, 0, days),
		DailyJobCost:      make([]DailyJobCost, 0, days),
		PipelineDailyCost: map[string][]DailyJobCost{},
		PipelineTimings:   []PipelineTiming{},
		StepTimings:       []StepTiming{},
		Models:            []ModelStats{},
		ModelSteps:        []ModelStats{},
		MergedJobs:        []MergedJob{},
	}
	index := map[string]int{}
	for day := first; !day.After(today); day = day.AddDate(0, 0, 1) {
		dayKey := day.Format(time.DateOnly)
		index[dayKey] = len(stats.Daily)
		stats.Daily = append(stats.Daily, StatsDay{Day: dayKey, Steps: map[string]int{}})
		stats.DailyJobCost = append(stats.DailyJobCost, DailyJobCost{Day: dayKey})
	}

	repoRows, err := s.q().QueryContext(ctx, `SELECT DISTINCT repo FROM tickets WHERE repo<>'' ORDER BY repo`)
	if err != nil {
		return Stats{}, err
	}
	defer repoRows.Close()
	for repoRows.Next() {
		var name string
		if err := repoRows.Scan(&name); err != nil {
			return Stats{}, err
		}
		stats.Repositories = append(stats.Repositories, name)
	}
	if err := repoRows.Err(); err != nil {
		return Stats{}, err
	}

	presets, repos, sources := map[string]*StatsGroup{}, map[string]*StatsGroup{}, map[string]*StatsGroup{}
	group := func(groups map[string]*StatsGroup, name string) *StatsGroup {
		if groups[name] == nil {
			groups[name] = &StatsGroup{Name: name}
		}
		return groups[name]
	}

	jobsWhere, jobsArgs := repoClause("repo", repo, []any{stamp(first)})
	jobs, err := s.q().QueryContext(ctx, `SELECT substr(created_at,1,10),state,agent,repo,origin FROM tickets WHERE created_at>=?`+jobsWhere, jobsArgs...)
	if err != nil {
		return Stats{}, err
	}
	defer jobs.Close()
	for jobs.Next() {
		var day, state, preset, repoName, source string
		if err := jobs.Scan(&day, &state, &preset, &repoName, &source); err != nil {
			return Stats{}, err
		}
		countJob(&stats.Jobs, state)
		countJob(&group(presets, preset).JobCounts, state)
		countJob(&group(repos, repoName).JobCounts, state)
		countJob(&group(sources, source).JobCounts, state)
		if i, ok := index[day]; ok {
			stats.Daily[i].Jobs++
		}
	}
	if err := jobs.Err(); err != nil {
		return Stats{}, err
	}

	runsWhere, runsArgs := repoClause("t.repo", repo, []any{stamp(first)})
	runs, err := s.q().QueryContext(ctx, `SELECT r.status,r.queued_at,r.started_at,r.ended_at,
  COALESCE(r.tokens,(SELECT CAST(SUM(s.tokens) AS BIGINT) FROM run_stages s WHERE s.run=r.id),0),
  COALESCE(r.cost,(SELECT SUM(s.cost) FROM run_stages s WHERE s.run=r.id)),
  EXISTS (SELECT 1 FROM run_stages s WHERE s.run=r.id AND `+unpricedStage+`),
  COALESCE((SELECT SUM(s.estimated_cost) FROM run_stages s WHERE s.run=r.id),0),
  t.agent,t.repo,t.origin
  FROM runs r JOIN tickets t ON t.id=r.ticket_id WHERE r.ended_at>=?`+runsWhere, runsArgs...)
	if err != nil {
		return Stats{}, err
	}
	defer runs.Close()
	var lengths, waits []int64
	presetLengths, repoLengths, sourceLengths := map[string][]int64{}, map[string][]int64{}, map[string][]int64{}
	for runs.Next() {
		var status, preset, repoName, source string
		var queued, started, ended sql.NullString
		var tokens int64
		var cost sql.NullFloat64
		var costUnknown bool
		var estimated float64
		if err := runs.Scan(&status, &queued, &started, &ended, &tokens, &cost, &costUnknown, &estimated, &preset, &repoName, &source); err != nil {
			return Stats{}, err
		}
		stats.Tokens += tokens
		stats.EstimatedCost += estimated
		if cost.Valid {
			stats.Cost += cost.Float64
			stats.HasCost = true
		}
		if costUnknown {
			stats.CostUnknown++
		}
		stats.Runs.Total++

		addGroupRun := func(g *StatsGroup) {
			g.Runs++
			g.Tokens += tokens
			g.EstimatedCost += estimated
			if cost.Valid {
				g.Cost += cost.Float64
				g.HasCost = true
			}
			if costUnknown {
				g.CostUnknown++
			}
		}
		addGroupRun(group(presets, preset))
		addGroupRun(group(repos, repoName))
		addGroupRun(group(sources, source))

		endedAt := parseTime(ended)
		day := -1
		if endedAt != nil {
			if i, ok := index[endedAt.Format(time.DateOnly)]; ok {
				day = i
				stats.Daily[day].Tokens += tokens
				stats.Daily[day].EstimatedCost += estimated
				if cost.Valid {
					stats.Daily[day].Cost += cost.Float64
					stats.Daily[day].HasCost = true
				}
				if costUnknown {
					stats.Daily[day].CostUnknown++
				}
			}
		}
		switch status {
		case RunSucceeded:
			stats.Runs.Succeeded++
			if day >= 0 {
				stats.Daily[day].Succeeded++
			}
		case RunCancelled:
			stats.Runs.Cancelled++
			if day >= 0 {
				stats.Daily[day].Cancelled++
			}
		case RunWaiting:
			// A run that paused at a gate did not fail and does not affect SuccessRate.
		default:
			stats.Runs.Failed++
			if day >= 0 {
				stats.Daily[day].Failed++
			}
		}
		startedAt := parseTime(started)
		if startedAt == nil || endedAt == nil {
			continue
		}
		length := endedAt.Sub(*startedAt).Milliseconds()
		lengths = append(lengths, length)
		presetLengths[preset] = append(presetLengths[preset], length)
		repoLengths[repoName] = append(repoLengths[repoName], length)
		sourceLengths[source] = append(sourceLengths[source], length)
		if queuedAt := parseTime(queued); queuedAt != nil {
			waits = append(waits, startedAt.Sub(*queuedAt).Milliseconds())
		}
	}
	if err := runs.Err(); err != nil {
		return Stats{}, err
	}
	if finished := stats.Runs.Succeeded + stats.Runs.Failed; finished > 0 {
		rate := float64(stats.Runs.Succeeded) / float64(finished)
		stats.SuccessRate = &rate
	}
	stats.RunMillis, stats.WaitMillis = spread(lengths), spread(waits)
	if err := s.pullRequestStats(ctx, &stats, first, repo, index, presets, repos, sources); err != nil {
		return Stats{}, err
	}
	if err := s.mergeGateStats(ctx, &stats, first, repo); err != nil {
		return Stats{}, err
	}
	if stats.PRs.Merged > 0 && stats.HasCost {
		perPR := stats.Cost / float64(stats.PRs.Merged)
		stats.CostPerMergedPR = &perPR
	}
	if err := s.monthSpendStats(ctx, &stats, now, repo); err != nil {
		return Stats{}, err
	}
	month := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if err := s.ciStats(ctx, &stats, first, month, repo, index, presets, repos, sources); err != nil {
		return Stats{}, err
	}
	if err := s.jobCostAndTimingStats(ctx, &stats, first, repo, index, presets, repos, sources); err != nil {
		return Stats{}, err
	}
	stats.Presets = groups(presets, presetLengths)
	stats.Repos = groups(repos, repoLengths)
	stats.Sources = groups(sources, sourceLengths)
	if err := s.stewardStats(ctx, &stats, first, repo); err != nil {
		return Stats{}, err
	}
	if err := s.stepStats(ctx, &stats, first, repo, index); err != nil {
		return Stats{}, err
	}
	if err := s.modelStats(ctx, &stats, first, repo); err != nil {
		return Stats{}, err
	}
	return stats, nil
}

// stewardStats counts PR Steward automatic retries across tickets created or
// updated in the range and merged pull requests rescued by PR Steward in the range.
func (s *Store) stewardStats(ctx context.Context, stats *Stats, first time.Time, repo string) error {
	since := stamp(first)
	retriesWhere, retriesArgs := repoClause("repo", repo, []any{since, since})
	if err := s.q().QueryRowContext(ctx, `SELECT COALESCE(SUM(COALESCE(steward_retries,0)),0) FROM tickets WHERE (updated_at>=? OR created_at>=?)`+retriesWhere, retriesArgs...).Scan(&stats.Steward.Retries); err != nil {
		return err
	}
	rescuedWhere, rescuedArgs := repoClause("repo", repo, []any{since})
	if err := s.q().QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE merged_at>=? AND COALESCE(steward_retries,0)>0`+rescuedWhere, rescuedArgs...).Scan(&stats.Steward.Rescued); err != nil {
		return err
	}
	return nil
}

// monthSpendStats computes calendar UTC month-to-date spend, tokens,
// unknown-cost runs, and merged PRs.
func (s *Store) monthSpendStats(ctx context.Context, stats *Stats, now time.Time, repo string) error {
	monthStart := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	mtd := MonthSpend{Month: monthStart.Format("2006-01")}
	runsWhere, runsArgs := repoClause("t.repo", repo, []any{stamp(monthStart)})
	rows, err := s.q().QueryContext(ctx, `SELECT
  COALESCE(r.tokens,(SELECT CAST(SUM(s.tokens) AS BIGINT) FROM run_stages s WHERE s.run=r.id),0),
  COALESCE(r.cost,(SELECT SUM(s.cost) FROM run_stages s WHERE s.run=r.id)),
  EXISTS (SELECT 1 FROM run_stages s WHERE s.run=r.id AND `+unpricedStage+`),
  COALESCE((SELECT SUM(s.estimated_cost) FROM run_stages s WHERE s.run=r.id),0)
  FROM runs r JOIN tickets t ON t.id=r.ticket_id WHERE r.ended_at>=?`+runsWhere, runsArgs...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var tokens int64
		var cost sql.NullFloat64
		var costUnknown bool
		var estimated float64
		if err := rows.Scan(&tokens, &cost, &costUnknown, &estimated); err != nil {
			return err
		}
		mtd.Runs++
		mtd.Tokens += tokens
		mtd.EstimatedCost += estimated
		if cost.Valid {
			mtd.Cost += cost.Float64
			mtd.HasCost = true
		}
		if costUnknown {
			mtd.CostUnknown++
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	mergedWhere, mergedArgs := repoClause("repo", repo, []any{stamp(monthStart)})
	if err := s.q().QueryRowContext(ctx, `SELECT COUNT(*) FROM tickets WHERE merged_at>=?`+mergedWhere, mergedArgs...).Scan(&mtd.MergedPRs); err != nil {
		return err
	}
	if mtd.MergedPRs > 0 && mtd.HasCost {
		perPR := mtd.Cost / float64(mtd.MergedPRs)
		mtd.CostPerMergedPR = &perPR
	}
	stats.MonthSpend = mtd
	return nil
}

// mergedJobSpend adds up what each merged job's runs cost.
func (s *Store) mergedJobSpend(ctx context.Context, jobs []MergedJob, since, repo string) error {
	where, args := repoClause("t.repo", repo, []any{since})
	rows, err := s.q().QueryContext(ctx, `SELECT r.ticket_id,
  COALESCE(r.cost,(SELECT SUM(s.cost) FROM run_stages s WHERE s.run=r.id)),
  COALESCE((SELECT SUM(s.estimated_cost) FROM run_stages s WHERE s.run=r.id),0),
  EXISTS (SELECT 1 FROM run_stages s WHERE s.run=r.id AND `+unpricedStage+`)
  FROM runs r JOIN tickets t ON t.id=r.ticket_id WHERE t.merged_at>=?`+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	byID := map[string]*MergedJob{}
	for i := range jobs {
		byID[jobs[i].ID] = &jobs[i]
	}
	unknown := map[string]bool{}
	for rows.Next() {
		var id string
		var cost sql.NullFloat64
		var estimated float64
		var unpriced bool
		if err := rows.Scan(&id, &cost, &estimated, &unpriced); err != nil {
			return err
		}
		job := byID[id]
		if job == nil {
			continue
		}
		job.Cost += cost.Float64
		job.EstimatedCost += estimated
		unknown[id] = unknown[id] || unpriced
		job.Priced = job.Priced || cost.Valid || estimated > 0
	}
	for id := range unknown {
		if unknown[id] {
			byID[id].Priced = false
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for i := range jobs {
		usd, err := s.TicketCI(ctx, Ticket{ID: jobs[i].ID, Repo: jobs[i].Repo})
		if err != nil {
			return err
		}
		jobs[i].CICost = usd
		jobs[i].EstimatedCost += usd
	}
	return nil
}

// pullRequestStats fills in the pull requests, cycle times and human touches.
// Every number comes from times Machinist stored: when the job was created,
// when GitHub says its pull request opened and merged, when the first person
// reviewed it, and when someone replied or ran it again.
func (s *Store) pullRequestStats(ctx context.Context, stats *Stats, first time.Time, repo string, index map[string]int, presets, repos, sources map[string]*StatsGroup) error {
	since := stamp(first)
	openedWhere, openedArgs := repoClause("repo", repo, []any{since})
	opened, err := s.q().QueryContext(ctx, `SELECT substr(pr_opened_at,1,10),merged_at IS NOT NULL FROM tickets WHERE pr_opened_at>=?`+openedWhere, openedArgs...)
	if err != nil {
		return err
	}
	defer opened.Close()
	openedMerged := 0
	for opened.Next() {
		var day string
		var merged bool
		if err := opened.Scan(&day, &merged); err != nil {
			return err
		}
		stats.PRs.Opened++
		if merged {
			openedMerged++
		}
		if i, ok := index[day]; ok {
			stats.Daily[i].Opened++
		}
	}
	if err := opened.Err(); err != nil {
		return err
	}
	if stats.PRs.Opened > 0 {
		rate := float64(openedMerged) / float64(stats.PRs.Opened)
		stats.PRs.MergeRate = &rate
	}

	group := func(groups map[string]*StatsGroup, name string) *StatsGroup {
		if groups[name] == nil {
			groups[name] = &StatsGroup{Name: name}
		}
		return groups[name]
	}

	mergedWhere, mergedArgs := repoClause("repo", repo, []any{since})
	merged, err := s.q().QueryContext(ctx, `SELECT created_at,pr_opened_at,first_review_at,merged_at,COALESCE(human_reviews,0),agent,repo,origin,id,title,COALESCE(pr_number,0),merged_in,deleted_at IS NOT NULL FROM tickets WHERE merged_at>=?`+mergedWhere+` ORDER BY merged_at DESC,id`, mergedArgs...)
	if err != nil {
		return err
	}
	defer merged.Close()
	var toMerge, toPR, toReview, reviewToMerge []int64
	between := func(from, to *time.Time) int64 { return max(to.Sub(*from).Milliseconds(), 0) }
	for merged.Next() {
		var created, prOpened, reviewed, mergedAt sql.NullString
		var reviews int
		var preset, repoName, source string
		var job MergedJob
		if err := merged.Scan(&created, &prOpened, &reviewed, &mergedAt, &reviews, &preset, &repoName, &source, &job.ID, &job.Title, &job.PRNumber, &job.MergedIn, &job.Deleted); err != nil {
			return err
		}
		startedAt, openedAt, reviewedAt, mergedTime := parseTime(created), parseTime(prOpened), parseTime(reviewed), parseTime(mergedAt)
		stats.PRs.Merged++
		stats.Cycle.Merged++
		stats.Touches.Reviews += reviews
		group(presets, preset).MergedPRs++
		group(repos, repoName).MergedPRs++
		group(sources, source).MergedPRs++
		if i, ok := index[mergedTime.Format(time.DateOnly)]; ok {
			stats.Daily[i].Merged++
			stats.Daily[i].Touches += reviews
		}
		toMerge = append(toMerge, between(startedAt, mergedTime))
		job.Repo, job.MergedAt, job.Millis = repoName, *mergedTime, between(startedAt, mergedTime)
		stats.MergedJobs = append(stats.MergedJobs, job)
		if openedAt != nil {
			toPR = append(toPR, between(startedAt, openedAt))
		}
		if reviewedAt != nil {
			stats.Cycle.Reviewed++
			reviewToMerge = append(reviewToMerge, between(reviewedAt, mergedTime))
			if openedAt != nil {
				toReview = append(toReview, between(openedAt, reviewedAt))
			}
		}
	}
	if err := merged.Err(); err != nil {
		return err
	}
	stats.Cycle.ToMerge, stats.Cycle.ToPR = spread(toMerge), spread(toPR)
	stats.Cycle.ToReview, stats.Cycle.ReviewToMerge = spread(toReview), spread(reviewToMerge)
	if err := s.mergedJobSpend(ctx, stats.MergedJobs, since, repo); err != nil {
		return err
	}

	touchesWhere, touchesArgs := repoClause("t.repo", repo, []any{since})
	touches, err := s.q().QueryContext(ctx, `SELECT substr(t.merged_at,1,10),h.kind,COUNT(*) FROM human_touches h JOIN tickets t ON t.id=h.ticket_id
  WHERE t.merged_at>=? AND h.at<=t.merged_at`+touchesWhere+` GROUP BY 1,2`, touchesArgs...)
	if err != nil {
		return err
	}
	defer touches.Close()
	for touches.Next() {
		var day, kind string
		var count int
		if err := touches.Scan(&day, &kind, &count); err != nil {
			return err
		}
		switch kind {
		case TouchReply:
			stats.Touches.Replies += count
			if i, ok := index[day]; ok {
				stats.Daily[i].Touches += count
			}
		case TouchRerun:
			stats.Touches.Reruns += count
			if i, ok := index[day]; ok {
				stats.Daily[i].Touches += count
			}
		}
	}
	if err := touches.Err(); err != nil {
		return err
	}
	if stats.Cycle.Merged > 0 {
		perPR := float64(stats.Touches.Replies+stats.Touches.Reruns+stats.Touches.Reviews) / float64(stats.Cycle.Merged)
		stats.Touches.PerPR = &perPR
	}
	return nil
}

const tripwireReasonPrefix = "Tripwire:"

// mergeGateStats summarises merge-gate verdicts recorded on tickets created in
// the selected range.
func (s *Store) mergeGateStats(ctx context.Context, stats *Stats, first time.Time, repo string) error {
	where, args := repoClause("repo", repo, []any{stamp(first)})
	rows, err := s.q().QueryContext(ctx, `SELECT COALESCE(merge_gate_decision,''),COALESCE(merge_gate_risk,''),COALESCE(merge_gate_reason,''),COALESCE(pr_state,''),merged_at IS NOT NULL,COALESCE(human_reviews,0),first_review_at IS NOT NULL
  FROM tickets WHERE created_at>=? AND COALESCE(merge_gate_decision,'')<>''`+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var rawDecision, rawRisk, rawReason, prState string
		var merged, hasFirstReview bool
		var humanReviews int
		if err := rows.Scan(&rawDecision, &rawRisk, &rawReason, &prState, &merged, &humanReviews, &hasFirstReview); err != nil {
			return err
		}
		decision := strings.ToLower(strings.TrimSpace(rawDecision))
		if decision == "" {
			continue
		}
		risk := strings.ToLower(strings.TrimSpace(rawRisk))
		reason := strings.TrimSpace(rawReason)

		mg := &stats.MergeGate
		mg.Evaluated++
		switch risk {
		case "low":
			mg.LowRisk++
		case "medium":
			mg.MediumRisk++
		case "high":
			mg.HighRisk++
		}
		if decision == "approve" && risk == "low" {
			mg.Approved++
			if (prState == PRMerged || merged) && humanReviews == 0 && !hasFirstReview {
				mg.AutoMerged++
			}
			continue
		}
		if strings.HasPrefix(reason, tripwireReasonPrefix) {
			mg.HeldTripwire++
		} else {
			mg.HeldPolicy++
		}
	}
	return rows.Err()
}

// stepStats counts the agent steps that ran, by the day their run ended. A
// step that ran no agent, such as a shell checkout or a revise that had
// nothing to do, records no agents and is left out.
func (s *Store) stepStats(ctx context.Context, stats *Stats, first time.Time, repo string, index map[string]int) error {
	where, args := repoClause("t.repo", repo, []any{stamp(first), protocol.StageSkipped})
	rows, err := s.q().QueryContext(ctx, `SELECT substr(r.ended_at,1,10),s.name,COUNT(*) FROM run_stages s
  JOIN runs r ON r.id=s.run JOIN tickets t ON t.id=r.ticket_id
  WHERE r.ended_at>=? AND s.state<>? AND s.agents<>''`+where+` GROUP BY 1,2`, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	totals := map[string]int{}
	for rows.Next() {
		var day, name string
		var count int
		if err := rows.Scan(&day, &name, &count); err != nil {
			return err
		}
		totals[name] += count
		if i, ok := index[day]; ok {
			stats.Daily[i].Steps[name] += count
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	stats.Steps = make([]string, 0, len(totals))
	for name := range totals {
		stats.Steps = append(stats.Steps, name)
	}
	sort.Slice(stats.Steps, func(a, b int) bool {
		if totals[stats.Steps[a]] != totals[stats.Steps[b]] {
			return totals[stats.Steps[a]] > totals[stats.Steps[b]]
		}
		return stats.Steps[a] < stats.Steps[b]
	})
	return nil
}

type modelKey struct {
	step    string
	harness string
	model   string
	// command is set only for Oh My Pi, which the omp or pi harness runs.
	command string
}

// ompCommand is the omp script an agent runs through the omp or pi harness, if any.
func ompCommand(agent protocol.Agent) string {
	name := path.Base(agent.Command)
	if (agent.Harness != "pi" && agent.Harness != "omp") || !strings.HasPrefix(name, "omp") {
		return ""
	}
	return name
}

type ticketOutcome struct {
	opened   bool
	merged   bool
	touches  int
	reworked bool
}

type modelAccum struct {
	estimated   float64
	estimates   []float64
	noListPrice int
	key         modelKey
	runs        map[string]struct{}
	tickets     map[string]struct{}
	steps       int
	passed      int
	failed      int
	cancelled   int
	durations   []int64
	costs       []float64
	tokens      int64
	cost        float64
	hasCost     bool
	costUnknown int
}

// modelStats aggregates agent stage performance by (harness, model) and by
// (step, harness, model). When a single stage ran multiple distinct
// (harness, model) pairs, its tokens and cost are split evenly across them so
// totals across models are never double-counted.
func (s *Store) modelStats(ctx context.Context, stats *Stats, first time.Time, repo string) error {
	list, err := s.priceList(ctx)
	if err != nil {
		return err
	}
	versions, err := s.claudeVersions(ctx)
	if err != nil {
		return err
	}
	where, args := repoClause("t.repo", repo, []any{stamp(first), protocol.StageSkipped})
	rows, err := s.q().QueryContext(ctx, `SELECT r.id,t.id,s.name,s.state,s.tokens,s.cost,CASE WHEN `+unpricedStage+` THEN 1 ELSE 0 END,s.duration_millis,s.agents,s.estimated_cost,s.no_list_price,
  t.pr_opened_at IS NOT NULL OR t.merged_at IS NOT NULL,
  t.merged_at IS NOT NULL,
  COALESCE(t.human_reviews,0),
  (SELECT COUNT(*) FROM human_touches h WHERE h.ticket_id=t.id AND h.kind IN (?,?) AND (t.merged_at IS NULL OR h.at<=t.merged_at)),
  s.token_split
  FROM run_stages s JOIN runs r ON r.id=s.run JOIN tickets t ON t.id=r.ticket_id
  WHERE r.ended_at>=? AND s.state<>? AND s.agents<>''`+where,
		append([]any{TouchReply, TouchRerun}, args...)...)
	if err != nil {
		return err
	}
	defer rows.Close()

	overall := map[modelKey]*modelAccum{}
	byStep := map[modelKey]*modelAccum{}
	outcomes := map[string]ticketOutcome{}

	get := func(m map[modelKey]*modelAccum, key modelKey) *modelAccum {
		acc := m[key]
		if acc == nil {
			acc = &modelAccum{
				key:     key,
				runs:    map[string]struct{}{},
				tickets: map[string]struct{}{},
			}
			m[key] = acc
		}
		return acc
	}

	for rows.Next() {
		var runID, ticketID, stepName, state, agentsRaw, splitRaw string
		var tokens sql.NullInt64
		var cost, estimated sql.NullFloat64
		var costUnknownInt, noListPrice int
		var durationMillis int64
		var opened, merged bool
		var humanReviews, replyReruns int
		if err := rows.Scan(&runID, &ticketID, &stepName, &state, &tokens, &cost, &costUnknownInt, &durationMillis, &agentsRaw, &estimated, &noListPrice, &opened, &merged, &humanReviews, &replyReruns, &splitRaw); err != nil {
			return err
		}
		costUnknown := costUnknownInt != 0
		var agents []protocol.Agent
		if err := json.Unmarshal([]byte(agentsRaw), &agents); err != nil || len(agents) == 0 {
			continue
		}
		// Deduplicate (harness, model) pairs within one stage.
		seen := map[modelKey]struct{}{}
		unique := make([]modelKey, 0, len(agents))
		for _, a := range agents {
			if a.Harness == "" {
				continue
			}
			k := modelKey{harness: a.Harness, model: cmp.Or(versions[a.Model], prices.Name(a.Model)), command: ompCommand(a)}
			if _, ok := seen[k]; ok {
				continue
			}
			seen[k] = struct{}{}
			unique = append(unique, k)
		}
		if len(unique) == 0 {
			continue
		}

		outcomes[ticketID] = ticketOutcome{
			opened:   opened,
			merged:   merged,
			touches:  humanReviews + replyReruns,
			reworked: replyReruns > 0,
		}

		var split []protocol.TokenUse
		_ = json.Unmarshal([]byte(splitRaw), &split)
		shares := shareStage(unique, split, tokens.Int64, cost.Float64, estimated.Float64, list)

		record := func(acc *modelAccum, share stageShare) {
			acc.estimated += share.estimated
			if estimated.Valid && share.owns {
				acc.estimates = append(acc.estimates, share.estimated)
			}
			if noListPrice != 0 {
				acc.noListPrice++
			}
			acc.runs[runID] = struct{}{}
			acc.tickets[ticketID] = struct{}{}
			acc.steps++
			switch state {
			case RunSucceeded:
				acc.passed++
			case RunCancelled:
				acc.cancelled++
			case RunWaiting:
				// Gate pause stage is not a failure.
			default:
				acc.failed++
			}
			if durationMillis > 0 {
				acc.durations = append(acc.durations, durationMillis)
			}
			if tokens.Valid {
				acc.tokens += share.tokens
			}
			if cost.Valid && share.reports {
				acc.cost += share.cost
				acc.hasCost = true
				acc.costs = append(acc.costs, share.cost)
			}
			if costUnknown {
				acc.costUnknown++
			}
		}

		for i, pair := range unique {
			record(get(overall, pair), shares[i])
			record(get(byStep, modelKey{step: stepName, harness: pair.harness, model: pair.model, command: pair.command}), shares[i])
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}

	finalize := func(acc *modelAccum) ModelStats {
		ms := ModelStats{
			Step:           acc.key.step,
			Harness:        acc.key.harness,
			Model:          acc.key.model,
			Command:        acc.key.command,
			Runs:           len(acc.runs),
			Steps:          acc.steps,
			Passed:         acc.passed,
			Failed:         acc.failed,
			Cancelled:      acc.cancelled,
			DurationMillis: spread(acc.durations),
			Tokens:         acc.tokens,
			Cost:           acc.cost,
			EstimatedCost:  acc.estimated,
			MedianEstimate: medianFloat(acc.estimates),
			NoListPrice:    acc.noListPrice,
			HasCost:        acc.hasCost,
			MedianCost:     medianFloat(acc.costs),
			CostUnknown:    acc.costUnknown,
		}
		if finished := acc.passed + acc.failed; finished > 0 {
			rate := float64(acc.passed) / float64(finished)
			ms.PassRate = &rate
		}
		var opened, merged, totalTouches, reworked int
		for ticketID := range acc.tickets {
			out := outcomes[ticketID]
			if out.opened {
				opened++
			}
			if out.merged {
				merged++
				totalTouches += out.touches
			}
			if out.reworked {
				reworked++
			}
		}
		ms.OpenedPRs = opened
		ms.MergedPRs = merged
		if opened > 0 {
			rate := float64(merged) / float64(opened)
			ms.MergeRate = &rate
		}
		if merged > 0 {
			perPR := float64(totalTouches) / float64(merged)
			ms.TouchesPerPR = &perPR
		}
		if len(acc.tickets) > 0 {
			rate := float64(reworked) / float64(len(acc.tickets))
			ms.ReworkRate = &rate
		}
		return ms
	}

	stats.Models = make([]ModelStats, 0, len(overall))
	for _, acc := range overall {
		stats.Models = append(stats.Models, finalize(acc))
	}
	sort.Slice(stats.Models, func(a, b int) bool {
		if stats.Models[a].Steps != stats.Models[b].Steps {
			return stats.Models[a].Steps > stats.Models[b].Steps
		}
		if stats.Models[a].Runs != stats.Models[b].Runs {
			return stats.Models[a].Runs > stats.Models[b].Runs
		}
		if stats.Models[a].Harness != stats.Models[b].Harness {
			return stats.Models[a].Harness < stats.Models[b].Harness
		}
		if stats.Models[a].Model != stats.Models[b].Model {
			return stats.Models[a].Model < stats.Models[b].Model
		}
		return stats.Models[a].Command < stats.Models[b].Command
	})

	stats.ModelSteps = make([]ModelStats, 0, len(byStep))
	for _, acc := range byStep {
		stats.ModelSteps = append(stats.ModelSteps, finalize(acc))
	}
	sort.Slice(stats.ModelSteps, func(a, b int) bool {
		oa, ob := stepOrder(stats.ModelSteps[a].Step), stepOrder(stats.ModelSteps[b].Step)
		if oa != ob {
			return oa < ob
		}
		if stats.ModelSteps[a].Step != stats.ModelSteps[b].Step {
			return stats.ModelSteps[a].Step < stats.ModelSteps[b].Step
		}
		if stats.ModelSteps[a].Steps != stats.ModelSteps[b].Steps {
			return stats.ModelSteps[a].Steps > stats.ModelSteps[b].Steps
		}
		if stats.ModelSteps[a].Harness != stats.ModelSteps[b].Harness {
			return stats.ModelSteps[a].Harness < stats.ModelSteps[b].Harness
		}
		if stats.ModelSteps[a].Model != stats.ModelSteps[b].Model {
			return stats.ModelSteps[a].Model < stats.ModelSteps[b].Model
		}
		return stats.ModelSteps[a].Command < stats.ModelSteps[b].Command
	})
	return nil
}

func stepOrder(name string) int {
	switch name {
	case "implement":
		return 0
	case "review":
		return 1
	case "revise":
		return 2
	case "publish":
		return 3
	default:
		return 4
	}
}

func spread(values []int64) Spread {
	if len(values) == 0 {
		return Spread{}
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	median, p90 := percentile(sorted, 50), percentile(sorted, 90)
	return Spread{Median: &median, P90: &p90}
}

func medianFloat(values []float64) *float64 {
	if len(values) == 0 {
		return nil
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	rank := (50*len(sorted) + 99) / 100
	median := sorted[max(rank-1, 0)]
	return &median
}

// percentile uses the nearest rank, so it is always a value that was seen.
func percentile(sorted []int64, p int) int64 {
	rank := (p*len(sorted) + 99) / 100
	return sorted[max(rank-1, 0)]
}

// groups lists the most used first, then by name.
func groups(found map[string]*StatsGroup, lengths map[string][]int64) []StatsGroup {
	list := make([]StatsGroup, 0, len(found))
	for name, group := range found {
		group.RunMillis = spread(lengths[name]).Median
		list = append(list, *group)
	}
	sort.Slice(list, func(a, b int) bool {
		if list[a].Total != list[b].Total {
			return list[a].Total > list[b].Total
		}
		return list[a].Name < list[b].Name
	})
	return list
}

const finishedAtExpr = "COALESCE(t.merged_at,(SELECT MAX(r2.ended_at) FROM runs r2 WHERE r2.ticket_id=t.id),t.updated_at)"

const (
	finishedTicketsBaseQuery = `SELECT t.id,t.state,t.agent,t.repo,t.origin,` + finishedAtExpr + `
FROM tickets t
WHERE t.state IN (?,?,?) AND ` + finishedAtExpr + `>=?`
	finishedRunsBaseQuery = `SELECT r.id,r.ticket_id,r.started_at,r.ended_at,
  COALESCE(r.cost,(SELECT SUM(s.cost) FROM run_stages s WHERE s.run=r.id)),
  COALESCE((SELECT SUM(s.estimated_cost) FROM run_stages s WHERE s.run=r.id),0),
  EXISTS (SELECT 1 FROM run_stages s WHERE s.run=r.id AND ` + unpricedStage + `)
FROM runs r JOIN tickets t ON t.id=r.ticket_id
WHERE t.state IN (?,?,?) AND ` + finishedAtExpr + `>=?`
	finishedStagesBaseQuery = `SELECT r.ticket_id,r.id,s.name,s.position,s.duration_millis
FROM run_stages s JOIN runs r ON r.id=s.run JOIN tickets t ON t.id=r.ticket_id
WHERE t.state IN (?,?,?) AND s.state<>? AND ` + finishedAtExpr + `>=?`
	branchCICostBaseQuery = `SELECT repo,branch,COALESCE(SUM(usd),0)
FROM ci_runs
WHERE usd>0 AND branch LIKE 'machinist/%'`
)

type finishedJobAgg struct {
	id            string
	state         string
	preset        string
	repo          string
	source        string
	dayIndex      int
	runIDs        []string
	runCount      int
	reportedCost  float64
	hasReported   bool
	estimatedCost float64
	ciCost        float64
	unpriced      bool
	stepMillis    map[string]int64
}

type timingSplitAgg struct {
	total      []int64
	successful []int64
	failed     []int64
}

func (a *timingSplitAgg) add(state string, ms int64) {
	a.total = append(a.total, ms)
	switch state {
	case StateDone:
		a.successful = append(a.successful, ms)
	case StateFailed:
		a.failed = append(a.failed, ms)
	}
}

func (a *timingSplitAgg) finalize() TimingSplit {
	return TimingSplit{
		Total:      timingBucket(a.total),
		Successful: timingBucket(a.successful),
		Failed:     timingBucket(a.failed),
	}
}

func timingBucket(values []int64) TimingBucket {
	if len(values) == 0 {
		return TimingBucket{}
	}
	var total int64
	for _, v := range values {
		total += v
	}
	sorted := slices.Clone(values)
	slices.Sort(sorted)
	median := percentile(sorted, 50)
	avg := int64(math.Round(float64(total) / float64(len(values))))
	return TimingBucket{
		Count:        len(values),
		TotalMillis:  total,
		AvgMillis:    &avg,
		MedianMillis: &median,
	}
}

func addJobCost(m *JobCostMetrics, state string, priced bool, spend float64) {
	switch state {
	case StateDone:
		m.SuccessJobs++
		m.FinishedJobs++
		if priced {
			m.PricedSuccessJobs++
			m.PricedJobs++
			m.SuccessSpend += spend
			m.TotalSpend += spend
		} else {
			m.UnknownSuccessJobs++
			m.UnknownJobs++
		}
	case StateFailed:
		m.FailedJobs++
		m.FinishedJobs++
		if priced {
			m.PricedFailedJobs++
			m.PricedJobs++
			m.FailedSpend += spend
			m.TotalSpend += spend
		} else {
			m.UnknownFailedJobs++
			m.UnknownJobs++
		}
	case StateCancelled:
		m.CancelledJobs++
		if priced {
			m.CancelledSpend += spend
		}
	}
}

func finalizeJobCostMetrics(m *JobCostMetrics) {
	if m.PricedSuccessJobs > 0 {
		totalPerSuccess := m.TotalSpend / float64(m.PricedSuccessJobs)
		avgSuccess := m.SuccessSpend / float64(m.PricedSuccessJobs)
		m.TotalSpendPerSuccess = &totalPerSuccess
		m.AvgCostPerSuccess = &avgSuccess
	}
	if m.PricedJobs > 0 {
		avgJob := m.TotalSpend / float64(m.PricedJobs)
		m.AvgCostPerJob = &avgJob
	}
	if m.PricedFailedJobs > 0 {
		avgFailed := m.FailedSpend / float64(m.PricedFailedJobs)
		m.AvgCostPerFailed = &avgFailed
	}
}

func (s *Store) jobCostAndTimingStats(
	ctx context.Context,
	stats *Stats,
	first time.Time,
	repo string,
	index map[string]int,
	presets, repos, sources map[string]*StatsGroup,
) error {
	since := stamp(first)
	group := func(groups map[string]*StatsGroup, name string) *StatsGroup {
		if groups[name] == nil {
			groups[name] = &StatsGroup{Name: name}
		}
		return groups[name]
	}

	// 1. Finished tickets in range (done, failed, cancelled).
	ticketsWhere, ticketsArgs := repoClause("t.repo", repo, []any{StateDone, StateFailed, StateCancelled, since})
	ticketRows, err := s.q().QueryContext(ctx, finishedTicketsBaseQuery+ticketsWhere, ticketsArgs...)
	if err != nil {
		return err
	}

	finished := map[string]*finishedJobAgg{}
	for ticketRows.Next() {
		var id, state, preset, repoName, source string
		var finishedAt sql.NullString
		if err := ticketRows.Scan(&id, &state, &preset, &repoName, &source, &finishedAt); err != nil {
			ticketRows.Close()
			return err
		}
		dayIdx := -1
		if t := parseTime(finishedAt); t != nil {
			if i, ok := index[t.UTC().Format(time.DateOnly)]; ok {
				dayIdx = i
			}
		}
		finished[id] = &finishedJobAgg{
			id:         id,
			state:      state,
			preset:     preset,
			repo:       repoName,
			source:     source,
			dayIndex:   dayIdx,
			stepMillis: map[string]int64{},
		}
	}
	err = ticketRows.Err()
	ticketRows.Close()
	if err != nil {
		return err
	}
	if len(finished) == 0 {
		return nil
	}

	// 2. All runs for those finished tickets.
	runsWhere, runsArgs := repoClause("t.repo", repo, []any{StateDone, StateFailed, StateCancelled, since})
	runRows, err := s.q().QueryContext(ctx, finishedRunsBaseQuery+runsWhere, runsArgs...)
	if err != nil {
		return err
	}

	runWallMs := map[string]int64{}
	runStageSumMs := map[string]int64{}
	for runRows.Next() {
		var runID, ticketID string
		var started, ended sql.NullString
		var cost sql.NullFloat64
		var estimated float64
		var unpriced bool
		if err := runRows.Scan(&runID, &ticketID, &started, &ended, &cost, &estimated, &unpriced); err != nil {
			runRows.Close()
			return err
		}
		job := finished[ticketID]
		if job == nil {
			continue
		}
		job.runIDs = append(job.runIDs, runID)
		job.runCount++
		job.reportedCost += cost.Float64
		job.hasReported = job.hasReported || cost.Valid
		job.estimatedCost += estimated
		job.unpriced = job.unpriced || unpriced
		startedAt, endedAt := parseTime(started), parseTime(ended)
		if startedAt != nil && endedAt != nil {
			runWallMs[runID] = max(endedAt.Sub(*startedAt).Milliseconds(), 0)
		}
	}
	err = runRows.Err()
	runRows.Close()
	if err != nil {
		return err
	}

	// 3. Non-skipped stages for those finished tickets.
	stagesWhere, stagesArgs := repoClause("t.repo", repo, []any{StateDone, StateFailed, StateCancelled, protocol.StageSkipped, since})
	stageRows, err := s.q().QueryContext(ctx, finishedStagesBaseQuery+stagesWhere, stagesArgs...)
	if err != nil {
		return err
	}

	pipelineStepPos := map[string]map[string]int{}
	overallStepPos := map[string]int{}
	recordPos := func(m map[string]int, step string, pos int) {
		if prev, ok := m[step]; !ok || pos < prev {
			m[step] = pos
		}
	}
	for stageRows.Next() {
		var ticketID, runID, stepName string
		var pos int
		var durationMillis int64
		if err := stageRows.Scan(&ticketID, &runID, &stepName, &pos, &durationMillis); err != nil {
			stageRows.Close()
			return err
		}
		job := finished[ticketID]
		if job == nil {
			continue
		}
		if durationMillis > 0 {
			runStageSumMs[runID] += durationMillis
		}
		if (job.state == StateDone || job.state == StateFailed) && durationMillis > 0 {
			job.stepMillis[stepName] += durationMillis
			if pipelineStepPos[job.preset] == nil {
				pipelineStepPos[job.preset] = map[string]int{}
			}
			recordPos(pipelineStepPos[job.preset], stepName, pos)
			recordPos(overallStepPos, stepName, pos)
		}
	}
	err = stageRows.Err()
	stageRows.Close()
	if err != nil {
		return err
	}

	// 4. Branch CI cost across finished tickets in one grouped query.
	ciWhere, ciArgs := repoClause("repo", repo, nil)
	ciRows, err := s.q().QueryContext(ctx, branchCICostBaseQuery+ciWhere+` GROUP BY repo,branch`, ciArgs...)
	if err != nil {
		return err
	}

	ciByBranch := map[[2]string]float64{}
	for ciRows.Next() {
		var repoName, branch string
		var usd float64
		if err := ciRows.Scan(&repoName, &branch, &usd); err != nil {
			ciRows.Close()
			return err
		}
		ciByBranch[[2]string{repoName, branch}] = usd
	}
	err = ciRows.Err()
	ciRows.Close()
	if err != nil {
		return err
	}

	// Aggregate cost and timing across all finished jobs.
	type pipelineTimingAgg struct {
		overall timingSplitAgg
		steps   map[string]*timingSplitAgg
	}
	pTimings := map[string]*pipelineTimingAgg{}
	overallSteps := map[string]*timingSplitAgg{}
	getPipelineTiming := func(name string) *pipelineTimingAgg {
		if pTimings[name] == nil {
			pTimings[name] = &pipelineTimingAgg{steps: map[string]*timingSplitAgg{}}
		}
		return pTimings[name]
	}
	getStepTiming := func(m map[string]*timingSplitAgg, step string) *timingSplitAgg {
		if m[step] == nil {
			m[step] = &timingSplitAgg{}
		}
		return m[step]
	}
	ensurePipelineDaily := func(preset string) []DailyJobCost {
		if stats.PipelineDailyCost[preset] == nil {
			series := make([]DailyJobCost, len(stats.DailyJobCost))
			for i := range stats.DailyJobCost {
				series[i] = DailyJobCost{Day: stats.DailyJobCost[i].Day}
			}
			stats.PipelineDailyCost[preset] = series
		}
		return stats.PipelineDailyCost[preset]
	}

	for _, job := range finished {
		job.ciCost = ciByBranch[[2]string{job.repo, "machinist/" + job.id}]
		jobSpend := job.reportedCost + job.estimatedCost + job.ciCost
		priced := !job.unpriced && (job.hasReported || job.estimatedCost > 0 || (job.runCount == 0 && job.ciCost > 0))

		addJobCost(&stats.JobCost, job.state, priced, jobSpend)
		addJobCost(&group(presets, job.preset).JobCost, job.state, priced, jobSpend)
		addJobCost(&group(repos, job.repo).JobCost, job.state, priced, jobSpend)
		addJobCost(&group(sources, job.source).JobCost, job.state, priced, jobSpend)
		if job.dayIndex >= 0 {
			addJobCost(&stats.DailyJobCost[job.dayIndex].JobCostMetrics, job.state, priced, jobSpend)
			addJobCost(&ensurePipelineDaily(job.preset)[job.dayIndex].JobCostMetrics, job.state, priced, jobSpend)
		}

		// Timing excludes cancelled jobs.
		if job.state != StateDone && job.state != StateFailed {
			continue
		}
		var jobDurationMs int64
		var hasTiming bool
		for _, runID := range job.runIDs {
			if w := runWallMs[runID]; w > 0 {
				jobDurationMs += w
				hasTiming = true
			} else if ss := runStageSumMs[runID]; ss > 0 {
				jobDurationMs += ss
				hasTiming = true
			}
		}
		pt := getPipelineTiming(job.preset)
		if hasTiming {
			pt.overall.add(job.state, jobDurationMs)
		}
		for stepName, ms := range job.stepMillis {
			if ms <= 0 {
				continue
			}
			getStepTiming(pt.steps, stepName).add(job.state, ms)
			getStepTiming(overallSteps, stepName).add(job.state, ms)
		}
	}

	finalizeJobCostMetrics(&stats.JobCost)
	for i := range stats.DailyJobCost {
		finalizeJobCostMetrics(&stats.DailyJobCost[i].JobCostMetrics)
	}
	for _, g := range presets {
		finalizeJobCostMetrics(&g.JobCost)
	}
	for _, g := range repos {
		finalizeJobCostMetrics(&g.JobCost)
	}
	for _, g := range sources {
		finalizeJobCostMetrics(&g.JobCost)
	}
	for _, series := range stats.PipelineDailyCost {
		for i := range series {
			finalizeJobCostMetrics(&series[i].JobCostMetrics)
		}
	}

	sortStepTimings := func(list []StepTiming, pos map[string]int) {
		sort.Slice(list, func(a, b int) bool {
			pa, oka := pos[list[a].Step]
			pb, okb := pos[list[b].Step]
			if oka && okb && pa != pb {
				return pa < pb
			}
			if oka != okb {
				return oka
			}
			oa, ob := stepOrder(list[a].Step), stepOrder(list[b].Step)
			if oa != ob {
				return oa < ob
			}
			return list[a].Step < list[b].Step
		})
	}

	stats.PipelineTimings = make([]PipelineTiming, 0, len(pTimings))
	for name, pt := range pTimings {
		steps := make([]StepTiming, 0, len(pt.steps))
		for stepName, agg := range pt.steps {
			steps = append(steps, StepTiming{Step: stepName, Timing: agg.finalize()})
		}
		sortStepTimings(steps, pipelineStepPos[name])
		stats.PipelineTimings = append(stats.PipelineTimings, PipelineTiming{
			Pipeline: name,
			Overall:  pt.overall.finalize(),
			Steps:    steps,
		})
	}
	sort.Slice(stats.PipelineTimings, func(a, b int) bool {
		if stats.PipelineTimings[a].Overall.Total.Count != stats.PipelineTimings[b].Overall.Total.Count {
			return stats.PipelineTimings[a].Overall.Total.Count > stats.PipelineTimings[b].Overall.Total.Count
		}
		if stats.PipelineTimings[a].Overall.Total.TotalMillis != stats.PipelineTimings[b].Overall.Total.TotalMillis {
			return stats.PipelineTimings[a].Overall.Total.TotalMillis > stats.PipelineTimings[b].Overall.Total.TotalMillis
		}
		return stats.PipelineTimings[a].Pipeline < stats.PipelineTimings[b].Pipeline
	})

	stats.StepTimings = make([]StepTiming, 0, len(overallSteps))
	for stepName, agg := range overallSteps {
		stats.StepTimings = append(stats.StepTimings, StepTiming{Step: stepName, Timing: agg.finalize()})
	}
	sortStepTimings(stats.StepTimings, overallStepPos)
	return nil
}
