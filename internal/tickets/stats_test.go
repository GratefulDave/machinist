package tickets

import (
	"fmt"
	"math"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// timedRun queues a run at start, starts it waitMinutes later and ends it
// runMinutes after that, moving the ticket to state.
func timedRun(t *testing.T, store *Store, at *time.Time, ticket Ticket, status, state string, waitMinutes, runMinutes int) {
	t.Helper()
	if _, err := store.QueueRun(t.Context(), ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(time.Duration(waitMinutes) * time.Minute)
	claim, err := store.ClaimRun(t.Context(), "runner", []string{"claude"}, at.Add(time.Hour), nil)
	if err != nil || claim == nil {
		t.Fatalf("claim = %v, err = %v", claim, err)
	}
	*at = at.Add(time.Duration(runMinutes) * time.Minute)
	tokens := int64(10)
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{RunID: claim.Run.ID, Status: status, Tokens: &tokens}, func(Ticket, string) Transition {
		return Transition{State: state}
	}); err != nil {
		t.Fatal(err)
	}
}

func TestStatsSummarisesJobsAndRuns(t *testing.T) {
	store := openStore(t)
	at := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	createTicket(t, store, "api:too-old")

	at = time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC)
	coding := request("api:coding")
	coding.Agent, coding.Repo = "coding", "owner/app"
	coding.Source, coding.Origin = "linear", "linear"
	first, _, err := store.CreateTicket(t.Context(), coding)
	if err != nil {
		t.Fatal(err)
	}
	timedRun(t, store, &at, first, RunSucceeded, StatePRReady, 1, 10)

	at = time.Date(2026, 5, 10, 9, 0, 0, 0, time.UTC)
	second := createTicket(t, store, "api:second")
	timedRun(t, store, &at, second, RunFailed, StateFailed, 3, 2)
	createTicket(t, store, "api:waiting")

	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.Jobs != (JobCounts{Total: 3, Active: 1, Done: 1, Failed: 1}) {
		t.Fatalf("jobs = %+v", stats.Jobs)
	}
	if stats.Runs != (RunCounts{Total: 2, Succeeded: 1, Failed: 1}) || stats.SuccessRate == nil || *stats.SuccessRate != 0.5 || stats.Tokens != 20 {
		t.Fatalf("runs = %+v, rate = %v, tokens = %d", stats.Runs, stats.SuccessRate, stats.Tokens)
	}
	if *stats.RunMillis.Median != 2*60_000 || *stats.RunMillis.P90 != 10*60_000 || *stats.WaitMillis.Median != 60_000 {
		t.Fatalf("run = %v/%v, wait = %v", *stats.RunMillis.Median, *stats.RunMillis.P90, *stats.WaitMillis.Median)
	}
	if len(stats.Daily) != 7 || stats.Daily[6].Day != "2026-05-10" || stats.Daily[6].Jobs != 2 || stats.Daily[6].Failed != 1 || stats.Daily[5].Succeeded != 1 {
		t.Fatalf("daily = %+v", stats.Daily)
	}
	if len(stats.Presets) != 2 || stats.Presets[0].Name != "default" || stats.Presets[0].Total != 2 || stats.Presets[1].Name != "coding" || *stats.Presets[1].RunMillis != 10*60_000 {
		t.Fatalf("presets = %+v", stats.Presets)
	}
	if len(stats.Repos) != 2 || stats.Repos[0].Name != "owner/repo" {
		t.Fatalf("repos = %+v", stats.Repos)
	}
	if len(stats.Sources) != 2 || stats.Sources[0].Name != OriginAPI || stats.Sources[0].Total != 2 || stats.Sources[1].Name != "linear" || stats.Sources[1].Done != 1 || *stats.Sources[1].RunMillis != 10*60_000 {
		t.Fatalf("sources = %+v", stats.Sources)
	}
}

func TestStatsWithNothingHasNoRates(t *testing.T) {
	stats, err := openStore(t).Stats(t.Context(), 14, "")
	if err != nil || stats.SuccessRate != nil || stats.RunMillis.Median != nil || len(stats.Daily) != 14 || stats.Presets == nil || stats.Sources == nil || stats.Models == nil || stats.ModelSteps == nil || stats.Repositories == nil || stats.CostPerMergedPR != nil || stats.MonthSpend.CostPerMergedPR != nil || stats.Steward != (StewardStats{}) || stats.MergeGate != (StatsMergeGate{}) {
		t.Fatalf("stats = %+v, err = %v", stats, err)
	}
}

// runTo claims the ticket's next run and ends it with transition and stages.
func runTo(t *testing.T, store *Store, ticket Ticket, transition Transition, stages ...protocol.StageResult) {
	t.Helper()
	runWithStatus(t, store, ticket, RunSucceeded, transition, stages...)
}

func runWithStatus(t *testing.T, store *Store, ticket Ticket, status string, transition Transition, stages ...protocol.StageResult) {
	t.Helper()
	if _, err := store.QueueRun(t.Context(), ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	claim, err := store.ClaimRun(t.Context(), "runner", []string{"claude"}, time.Now().Add(time.Hour), nil)
	if err != nil || claim == nil {
		t.Fatalf("claim = %v, err = %v", claim, err)
	}
	tokens, cost := protocol.Totals(stages)
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{RunID: claim.Run.ID, Status: status, Tokens: tokens, Cost: cost, Stages: stages}, func(Ticket, string) Transition {
		return transition
	}); err != nil {
		t.Fatal(err)
	}
}

func int64Ptr(v int64) *int64       { return &v }
func float64Ptr(v float64) *float64 { return &v }

func approx(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestStatsMeasureTheWayToMergeAndThePeopleItNeeded(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	at := time.Date(2026, 5, 9, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	clock := func(hour, minute int) time.Time { return time.Date(2026, 5, 9, hour, minute, 0, 0, time.UTC) }

	// The merged job: started at 9:00, its pull request opened at 9:30, a
	// person asked for a change, someone reviewed it at 11:00 and it merged
	// at 12:00.
	// Steps that ran an agent record it; shell steps such as checkout and
	// merge, and a revise with nothing to revise, record none.
	agent := []protocol.Agent{{Name: "coder", Harness: "claude"}}
	merged := createTicket(t, store, "api:merged")
	opened := clock(9, 30)
	at = clock(9, 40)
	runTo(t, store, merged, Transition{State: StatePRReady, PRNumber: 7, PROpenedAt: &opened},
		protocol.StageResult{Name: "checkout", State: RunSucceeded},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Agents: agent},
		protocol.StageResult{Name: "review", State: RunSucceeded, Agents: agent},
		protocol.StageResult{Name: "revise", State: RunSucceeded},
		protocol.StageResult{Name: "publish", State: protocol.StageSkipped, Agents: agent})
	at = clock(10, 0)
	if _, err := store.Reply(ctx, merged.ID, "linear", []Comment{{Body: "Use the other name."}}); err != nil {
		t.Fatal(err)
	}
	at = clock(10, 20)
	runTo(t, store, merged, Transition{State: StatePRReady, PRNumber: 7}, protocol.StageResult{Name: "revise", State: RunSucceeded, Agents: agent})
	listed, err := store.TicketsWithOpenPRs(ctx)
	if err != nil || len(listed) != 1 {
		t.Fatalf("listed = %+v, err = %v", listed, err)
	}
	reviewed := clock(11, 0)
	at = clock(12, 1)
	if _, _, err := store.SetPRState(ctx, listed[0], PRUpdate{Number: 7, State: PRMerged, At: clock(12, 0), OpenedAt: opened, Reviews: &Reviews{Count: 2, First: &reviewed}}); err != nil {
		t.Fatal(err)
	}

	// A job whose pull request is still open, after one rerun, and a job that
	// never opened one.
	at = clock(13, 0)
	open := createTicket(t, store, "api:open")
	runTo(t, store, open, Transition{State: StateFailed})
	if _, err := store.Rerun(ctx, open.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	at = clock(14, 0)
	runTo(t, store, open, Transition{State: StatePRReady, PRNumber: 8},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Agents: agent},
		protocol.StageResult{Name: "merge", State: RunSucceeded})
	createTicket(t, store, "api:no-pr")

	stats, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	cycle := stats.Cycle
	if cycle.Merged != 1 || cycle.Reviewed != 1 || *cycle.ToMerge.Median != 3*hour || *cycle.ToPR.Median != hour/2 || *cycle.ToReview.Median != 3*hour/2 || *cycle.ReviewToMerge.Median != hour {
		t.Fatalf("cycle = %+v", cycle)
	}
	if stats.Touches.Replies != 1 || stats.Touches.Reruns != 0 || stats.Touches.Reviews != 2 || *stats.Touches.PerPR != 3 {
		t.Fatalf("touches = %+v, the open job's rerun does not count until it merges", stats.Touches)
	}
	if stats.PRs.Opened != 2 || stats.PRs.Merged != 1 || *stats.PRs.MergeRate != 0.5 {
		t.Fatalf("prs = %+v", stats.PRs)
	}
	day := stats.Daily[6]
	if day.Day != "2026-05-09" || day.Opened != 2 || day.Merged != 1 || day.Touches != 3 {
		t.Fatalf("day = %+v", day)
	}
	if day.Steps["implement"] != 2 || day.Steps["review"] != 1 || day.Steps["revise"] != 1 || day.Steps["publish"] != 0 ||
		day.Steps["checkout"] != 0 || day.Steps["merge"] != 0 {
		t.Fatalf("steps = %+v, only agent steps that ran count", day.Steps)
	}
	if want := []string{"implement", "review", "revise"}; !slices.Equal(stats.Steps, want) {
		t.Fatalf("steps = %v, want %v", stats.Steps, want)
	}

	// Running the merged job again starts a new pull request, so the old one's
	// times and touches no longer count.
	at = clock(15, 0)
	if _, err := store.Rerun(ctx, merged.ID, "alice"); err != nil {
		t.Fatal(err)
	}
	if stats, err = store.Stats(ctx, 7, ""); err != nil || stats.PRs.Opened != 1 || stats.Cycle.Merged != 0 || stats.Touches.PerPR != nil || stats.Cycle.ToMerge.Median != nil {
		t.Fatalf("stats = %+v, err = %v", stats, err)
	}
	// When the rerun's new pull request merges, only the new generation's
	// touches count — the previous PR's reply is not inherited.
	opened2 := clock(15, 10)
	at = clock(15, 15)
	runTo(t, store, merged, Transition{State: StatePRReady, PRNumber: 9, PROpenedAt: &opened2})
	listed, err = store.TicketsWithOpenPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var rerunTicket Ticket
	for _, item := range listed {
		if item.ID == merged.ID {
			rerunTicket = item
		}
	}
	at = clock(16, 0)
	if _, _, err := store.SetPRState(ctx, rerunTicket, PRUpdate{Number: 9, State: PRMerged, At: clock(16, 0), OpenedAt: opened2, Reviews: &Reviews{}}); err != nil {
		t.Fatal(err)
	}
	if stats, err = store.Stats(ctx, 7, ""); err != nil || stats.Touches.Replies != 0 || stats.Touches.Reruns != 1 || stats.Touches.Reviews != 0 || stats.Touches.PerPR == nil || *stats.Touches.PerPR != 1 {
		t.Fatalf("touches after rerun merge = %+v, err = %v", stats.Touches, err)
	}
}

// An estimate stands in for a missing cost, so only spend with neither, or
// with part of its tokens unpriced, keeps a total incomplete.
// Oh My Pi rows carry their omp script, which names them until a model is reported.
func TestStatsModelRowsCarryTheOmpCommand(t *testing.T) {
	store := openStore(t)
	for i, agent := range []protocol.Agent{
		{Name: "implement-astra", Harness: "pi", Command: "omp-astra.sh"},
		{Name: "implement-sol", Harness: "pi", Command: "omp-sol.sh"},
		{Name: "review-omp-astra", Harness: "omp", Command: "omp-astra.sh"},
		{Name: "review-omp", Harness: "omp"},
		{Name: "review-pi", Harness: "pi"},
		{Name: "implement-agy-orch-neon-hydrogen", Harness: "agy", Command: "agy-orch-neon-hydrogen.sh"},
	} {
		runTo(t, store, createTicket(t, store, fmt.Sprintf("api:omp-%d", i)), Transition{State: StateDone},
			protocol.StageResult{Name: "implement", State: RunSucceeded, Agents: []protocol.Agent{agent}})
	}
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, row := range stats.Models {
		got = append(got, row.Harness+" "+row.Command)
	}
	slices.Sort(got)
	if want := []string{"agy ", "omp ", "omp omp-astra.sh", "pi ", "pi omp-astra.sh", "pi omp-sol.sh"}; !slices.Equal(got, want) {
		t.Fatalf("model rows = %q, want %q", got, want)
	}
	// Rows equal in all else keep one order between refreshes.
	for range 20 {
		stats, err := store.Stats(t.Context(), 7, "")
		if err != nil {
			t.Fatal(err)
		}
		for _, rows := range [][]ModelStats{stats.Models, stats.ModelSteps} {
			var pi []string
			for _, row := range rows {
				if row.Harness == "pi" {
					pi = append(pi, row.Command)
				}
			}
			if want := []string{"", "omp-astra.sh", "omp-sol.sh"}; !slices.Equal(pi, want) {
				t.Fatalf("pi rows = %q, want %q", pi, want)
			}
		}
	}
}

func TestStatsCostUnknownCountsOnlySpendWithNoCostOrEstimate(t *testing.T) {
	store := openStore(t)
	agy := []protocol.Agent{{Name: "coder", Harness: "agy", Model: "gemini-7-nova"}}
	stage := protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(1000), CostUnknown: true, Agents: agy}
	estimated, partial := stage, stage
	estimated.EstimatedCost = float64Ptr(0.02)
	partial.EstimatedCost, partial.NoListPrice = float64Ptr(0.02), true
	for i, s := range []protocol.StageResult{stage, estimated, partial} {
		runTo(t, store, createTicket(t, store, fmt.Sprintf("api:estimate-%d", i)), Transition{State: StateDone}, s)
	}
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	today := stats.Daily[len(stats.Daily)-1]
	if stats.CostUnknown != 2 || stats.MonthSpend.CostUnknown != 2 || today.CostUnknown != 2 || len(stats.Models) != 1 || stats.Models[0].CostUnknown != 2 {
		t.Fatalf("cost_unknown = %d, month %d, day %d, models %+v; want 2", stats.CostUnknown, stats.MonthSpend.CostUnknown, today.CostUnknown, stats.Models)
	}
}

func TestStatsMonthToDateSpendCostPerMergedPRAndCostUnknown(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	// Previous month run: inside 30-day rolling window, outside May MTD.
	at := time.Date(2026, 4, 28, 10, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	april := createTicket(t, store, "api:april")
	runTo(t, store, april, Transition{State: StateDone},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(5000), Cost: float64Ptr(1.00), Agents: []protocol.Agent{{Name: "coder", Harness: "claude", Model: "claude-opus-5-5"}}})

	// Early May run: inside May MTD, outside a 7-day rolling window on May 20.
	at = time.Date(2026, 5, 2, 10, 0, 0, 0, time.UTC)
	earlyMay := createTicket(t, store, "api:early-may")
	earlyMerged := at.Add(30 * time.Minute)
	runTo(t, store, earlyMay, Transition{State: StateDone, PRNumber: 1, PROpenedAt: &at, MergedAt: &earlyMerged},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(10_000), Cost: float64Ptr(2.50), Agents: []protocol.Agent{{Name: "coder", Harness: "claude", Model: "claude-opus-5-5"}}})

	// Recent May run: metered Claude + unmetered Antigravity in the same run.
	at = time.Date(2026, 5, 19, 10, 0, 0, 0, time.UTC)
	recent := createTicket(t, store, "api:recent")
	recentMerged := at.Add(time.Hour)
	runTo(t, store, recent, Transition{State: StateDone, PRNumber: 2, PROpenedAt: &at, MergedAt: &recentMerged},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(20_000), Cost: float64Ptr(1.50), Agents: []protocol.Agent{{Name: "coder", Harness: "claude", Model: "claude-opus-5-5"}}},
		protocol.StageResult{Name: "review", State: RunSucceeded, Tokens: int64Ptr(30_000), CostUnknown: true, Agents: []protocol.Agent{{Name: "review", Harness: "agy", Model: "gemini-7-nova"}}})

	// Purely unmetered run on May 20.
	at = time.Date(2026, 5, 20, 10, 0, 0, 0, time.UTC)
	agyOnly := request("api:agy-only")
	agyOnly.Repo = "owner/unmetered"
	unmeteredTicket, _, err := store.CreateTicket(ctx, agyOnly)
	if err != nil {
		t.Fatal(err)
	}
	unmeteredMerged := at.Add(20 * time.Minute)
	runTo(t, store, unmeteredTicket, Transition{State: StateDone, PRNumber: 3, PROpenedAt: &at, MergedAt: &unmeteredMerged},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(40_000), CostUnknown: true, Agents: []protocol.Agent{{Name: "coder", Harness: "agy", Model: "gemini-7-nova"}}})

	// 7-day stats on May 20: rolling window is May 14..20, MTD is May 1..20.
	stats, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	// Rolling 7d: recent ($1.50, 50k tokens, unknown) + agyOnly ($0/unreported, 40k tokens, unknown).
	// Merged PRs in 7d: 2 (recent + agyOnly). Reported cost per merged PR: 1.50 / 2 = 0.75.
	if !stats.HasCost || !approx(stats.Cost, 1.50) || stats.Tokens != 90_000 || stats.CostUnknown != 2 {
		t.Fatalf("7d spend = cost:%v hasCost:%v tokens:%d unknown:%d", stats.Cost, stats.HasCost, stats.Tokens, stats.CostUnknown)
	}
	if stats.CostPerMergedPR == nil || !approx(*stats.CostPerMergedPR, 0.75) {
		t.Fatalf("7d cost_per_merged_pr = %v, want 0.75", stats.CostPerMergedPR)
	}
	// MTD (2026-05): earlyMay ($2.50, 10k) + recent ($1.50, 50k, unknown) + agyOnly (40k, unknown); excludes April!
	mtd := stats.MonthSpend
	if mtd.Month != "2026-05" || !mtd.HasCost || !approx(mtd.Cost, 4.00) || mtd.Tokens != 100_000 || mtd.Runs != 3 || mtd.CostUnknown != 2 || mtd.MergedPRs != 3 {
		t.Fatalf("month_spend = %+v", mtd)
	}
	if mtd.CostPerMergedPR == nil || !approx(*mtd.CostPerMergedPR, 4.00/3.0) {
		t.Fatalf("mtd cost_per_merged_pr = %v", mtd.CostPerMergedPR)
	}
	// Daily spend on May 19 (index 5) and May 20 (index 6).
	if !stats.Daily[5].HasCost || !approx(stats.Daily[5].Cost, 1.50) || stats.Daily[5].CostUnknown != 1 || stats.Daily[5].Tokens != 50_000 {
		t.Fatalf("May 19 daily = %+v", stats.Daily[5])
	}
	if stats.Daily[6].HasCost || stats.Daily[6].Cost != 0 || stats.Daily[6].CostUnknown != 1 || stats.Daily[6].Tokens != 40_000 {
		t.Fatalf("May 20 daily = %+v", stats.Daily[6])
	}

	// Filtering to the purely unmetered repo must NEVER report $0.00 as CostPerMergedPR.
	unmeteredStats, err := store.Stats(ctx, 7, "owner/unmetered")
	if err != nil {
		t.Fatal(err)
	}
	if unmeteredStats.HasCost || unmeteredStats.Cost != 0 || unmeteredStats.CostUnknown != 1 || unmeteredStats.CostPerMergedPR != nil || unmeteredStats.MonthSpend.HasCost || unmeteredStats.MonthSpend.CostPerMergedPR != nil {
		t.Fatalf("unmetered stats must not treat unknown cost as $0: %+v", unmeteredStats)
	}
	if len(unmeteredStats.Models) != 1 || unmeteredStats.Models[0].HasCost || unmeteredStats.Models[0].MedianCost != nil || unmeteredStats.Models[0].CostUnknown != 1 || unmeteredStats.Models[0].Tokens != 40_000 {
		t.Fatalf("unmetered model stats = %+v", unmeteredStats.Models)
	}
}

func TestStatsComparesModelsAndStepsAndFiltersByRepo(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	at := time.Date(2026, 6, 10, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })

	claude := []protocol.Agent{{Name: "coder", Harness: "claude", Model: "claude-opus-5-5"}}
	gemini := []protocol.Agent{{Name: "coder", Harness: "agy", Model: "gemini-7-nova"}}

	// Repo A, Job 1: Claude implement (succeeded, 60s, $0.40) + Gemini review (succeeded, 30s, cost_unknown).
	// Needed 1 reply and 1 human review before merging.
	reqA1 := request("api:a1")
	reqA1.Repo, reqA1.Agent = "owner/app", "coding"
	tA1, _, err := store.CreateTicket(ctx, reqA1)
	if err != nil {
		t.Fatal(err)
	}
	openedA1 := at.Add(10 * time.Minute)
	runTo(t, store, tA1, Transition{State: StatePRReady, PRNumber: 10, PROpenedAt: &openedA1},
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 60_000, Tokens: int64Ptr(15_000), Cost: float64Ptr(0.40), Agents: claude},
		protocol.StageResult{Name: "review", State: RunSucceeded, DurationMillis: 30_000, Tokens: int64Ptr(12_000), CostUnknown: true, Agents: gemini},
		protocol.StageResult{Name: "publish", State: protocol.StageSkipped, Agents: claude})
	at = at.Add(20 * time.Minute)
	if _, err := store.Reply(ctx, tA1.ID, "alice", []Comment{{Body: "Rename helper"}}); err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)
	runTo(t, store, tA1, Transition{State: StatePRReady, PRNumber: 10},
		protocol.StageResult{Name: "revise", State: RunSucceeded, DurationMillis: 20_000, Tokens: int64Ptr(5_000), Cost: float64Ptr(0.10), Agents: claude})
	listed, err := store.TicketsWithOpenPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	at = at.Add(30 * time.Minute)
	reviewedAt := at.Add(-10 * time.Minute)
	if _, _, err := store.SetPRState(ctx, listed[0], PRUpdate{Number: 10, State: PRMerged, At: at, OpenedAt: openedA1, Reviews: &Reviews{Count: 1, First: &reviewedAt}}); err != nil {
		t.Fatal(err)
	}

	// Repo A, Job 2: Claude implement failed, then Gemini implement succeeded and opened PR (still open).
	reqA2 := request("api:a2")
	reqA2.Repo, reqA2.Agent = "owner/app", "coding"
	tA2, _, err := store.CreateTicket(ctx, reqA2)
	if err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)
	runWithStatus(t, store, tA2, RunFailed, Transition{State: StateFailed},
		protocol.StageResult{Name: "implement", State: RunFailed, DurationMillis: 90_000, Tokens: int64Ptr(10_000), Cost: float64Ptr(0.20), Agents: claude})
	if _, err := store.Rerun(ctx, tA2.ID, "bob"); err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)
	openedA2 := at
	runTo(t, store, tA2, Transition{State: StatePRReady, PRNumber: 11, PROpenedAt: &openedA2},
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 45_000, Tokens: int64Ptr(25_000), CostUnknown: true, Agents: gemini})

	// Repo B, Job 1: separate repo & preset to verify repo filtering and preset/repo spend.
	reqB1 := request("api:b1")
	reqB1.Repo, reqB1.Agent = "owner/api", "fast"
	tB1, _, err := store.CreateTicket(ctx, reqB1)
	if err != nil {
		t.Fatal(err)
	}
	at = at.Add(10 * time.Minute)
	mergedB1 := at.Add(5 * time.Minute)
	runTo(t, store, tB1, Transition{State: StateDone, PRNumber: 1, PROpenedAt: &at, MergedAt: &mergedB1},
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 15_000, Tokens: int64Ptr(8_000), Cost: float64Ptr(0.80), Agents: claude})

	// Unfiltered stats: sees both repos.
	all, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(all.Repositories, []string{"owner/api", "owner/app"}) {
		t.Fatalf("repositories = %v", all.Repositories)
	}
	if len(all.Models) != 2 {
		t.Fatalf("models = %+v", all.Models)
	}
	// Claude ran 4 steps (implement x3, revise x1) across 4 runs; Gemini ran 2 steps across 2 runs.
	gotClaude := all.Models[0]
	gotGemini := all.Models[1]
	if gotClaude.Harness != "claude" || gotClaude.Model != "claude-opus-5-5" || gotClaude.Steps != 4 || gotClaude.Runs != 4 || gotClaude.Passed != 3 || gotClaude.Failed != 1 {
		t.Fatalf("claude = %+v", gotClaude)
	}
	if gotClaude.PassRate == nil || !approx(*gotClaude.PassRate, 0.75) {
		t.Fatalf("claude pass_rate = %v", gotClaude.PassRate)
	}
	// Tickets touching Claude: tA1 (opened+merged, 2 touches, reworked), tA2 (opened, not merged, reworked), tB1 (opened+merged, 0 touches, not reworked).
	if gotClaude.OpenedPRs != 3 || gotClaude.MergedPRs != 2 || gotClaude.MergeRate == nil || !approx(*gotClaude.MergeRate, 2.0/3.0) {
		t.Fatalf("claude prs = %+v", gotClaude)
	}
	if gotClaude.TouchesPerPR == nil || !approx(*gotClaude.TouchesPerPR, 1.0) || gotClaude.ReworkRate == nil || !approx(*gotClaude.ReworkRate, 2.0/3.0) {
		t.Fatalf("claude touches/rework = %v / %v", gotClaude.TouchesPerPR, gotClaude.ReworkRate)
	}
	// Claude costs: [0.10, 0.20, 0.40, 0.80] -> total 1.50, nearest-rank median = 0.20.
	if !gotClaude.HasCost || !approx(gotClaude.Cost, 1.50) || gotClaude.MedianCost == nil || !approx(*gotClaude.MedianCost, 0.20) || gotClaude.Tokens != 38_000 || gotClaude.CostUnknown != 0 {
		t.Fatalf("claude spend = %+v", gotClaude)
	}

	if gotGemini.Harness != "agy" || gotGemini.Model != "gemini-7-nova" || gotGemini.Steps != 2 || gotGemini.Runs != 2 || gotGemini.Passed != 2 || gotGemini.Failed != 0 {
		t.Fatalf("gemini = %+v", gotGemini)
	}
	if gotGemini.HasCost || gotGemini.Cost != 0 || gotGemini.MedianCost != nil || gotGemini.CostUnknown != 2 || gotGemini.Tokens != 37_000 {
		t.Fatalf("gemini spend = %+v", gotGemini)
	}
	// Gemini durations: [30000, 45000] -> nearest-rank median = 30000.
	if gotGemini.DurationMillis.Median == nil || *gotGemini.DurationMillis.Median != 30_000 {
		t.Fatalf("gemini duration = %+v", gotGemini.DurationMillis)
	}

	// ModelSteps ordered by pipeline order: implement (claude, gemini), review (gemini), revise (claude).
	if len(all.ModelSteps) != 4 ||
		all.ModelSteps[0].Step != "implement" || all.ModelSteps[0].Harness != "claude" || all.ModelSteps[0].Steps != 3 ||
		all.ModelSteps[1].Step != "implement" || all.ModelSteps[1].Harness != "agy" || all.ModelSteps[1].Steps != 1 ||
		all.ModelSteps[2].Step != "review" || all.ModelSteps[2].Harness != "agy" ||
		all.ModelSteps[3].Step != "revise" || all.ModelSteps[3].Harness != "claude" {
		t.Fatalf("model_steps = %+v", all.ModelSteps)
	}

	// Preset & repo spend breakdowns.
	var appRepo, apiRepo StatsGroup
	for _, r := range all.Repos {
		switch r.Name {
		case "owner/app":
			appRepo = r
		case "owner/api":
			apiRepo = r
		}
	}
	if !approx(appRepo.Cost, 0.70) || appRepo.CostUnknown != 2 || appRepo.Tokens != 67_000 || appRepo.MergedPRs != 1 || appRepo.Runs != 4 {
		t.Fatalf("app repo = %+v", appRepo)
	}
	if !approx(apiRepo.Cost, 0.80) || apiRepo.CostUnknown != 0 || apiRepo.Tokens != 8_000 || apiRepo.MergedPRs != 1 || apiRepo.Runs != 1 {
		t.Fatalf("api repo = %+v", apiRepo)
	}

	// Filtered to owner/app: excludes owner/api everywhere, while keeping Repositories unfiltered.
	filtered, err := store.Stats(ctx, 7, "owner/app")
	if err != nil {
		t.Fatal(err)
	}
	if filtered.Repo != "owner/app" || !slices.Equal(filtered.Repositories, []string{"owner/api", "owner/app"}) {
		t.Fatalf("filtered header = repo:%q repos:%v", filtered.Repo, filtered.Repositories)
	}
	if filtered.Jobs.Total != 2 || filtered.Runs.Total != 4 || !approx(filtered.Cost, 0.70) || filtered.CostUnknown != 2 || filtered.PRs.Merged != 1 || filtered.CostPerMergedPR == nil || !approx(*filtered.CostPerMergedPR, 0.70) {
		t.Fatalf("filtered stats = %+v", filtered)
	}
	if len(filtered.Repos) != 1 || filtered.Repos[0].Name != "owner/app" || len(filtered.Presets) != 1 || filtered.Presets[0].Name != "coding" {
		t.Fatalf("filtered groups = repos:%+v presets:%+v", filtered.Repos, filtered.Presets)
	}
	if len(filtered.Models) != 2 || filtered.Models[0].Steps != 3 || !approx(filtered.Models[0].Cost, 0.70) {
		t.Fatalf("filtered models = %+v", filtered.Models)
	}
}

func TestStatsStewardRetriesAndRescued(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	stewardRetry := func(ticket Ticket, pr int, attempt int, at *time.Time) Ticket {
		t.Helper()
		*at = at.Add(time.Minute)
		if _, _, err := store.Apply(ctx, ticket.ID, StateWorking, Transition{
			State:    StatePRReady,
			PRNumber: pr,
			Shipping: `{"head":"sha"}`,
		}); err != nil {
			t.Fatal(err)
		}
		listed, err := store.Ticket(ctx, ticket.ID)
		if err != nil {
			t.Fatal(err)
		}
		*at = at.Add(time.Minute)
		updated, requeued, err := store.StewardRequeue(ctx, listed, StewardRequeueRequest{
			MaxRetries: 5,
			Prompt:     "PR Steward fix",
		})
		if err != nil || !requeued || updated.StewardRetries != attempt {
			t.Fatalf("steward retry %d: updated=%+v requeued=%v err=%v", attempt, updated, requeued, err)
		}
		return updated
	}

	// Ticket outside the 7-day window (created, retried, and merged on May 1): must be excluded.
	at := time.Date(2026, 5, 1, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	oldReq := request("api:old-steward")
	oldReq.Repo = "owner/app"
	oldTicket, _, err := store.CreateTicket(ctx, oldReq)
	if err != nil {
		t.Fatal(err)
	}
	stewardRetry(oldTicket, 1, 1, &at)
	oldMerged := at.Add(5 * time.Minute)
	at = oldMerged
	if _, _, err := store.Apply(ctx, oldTicket.ID, StateWorking, Transition{State: StateDone, PRNumber: 1, PROpenedAt: &oldMerged, MergedAt: &oldMerged}); err != nil {
		t.Fatal(err)
	}

	// Ticket in owner/app: 2 steward retries and merged in range -> 2 retries, 1 rescued.
	at = time.Date(2026, 5, 18, 9, 0, 0, 0, time.UTC)
	reqRescuedApp := request("api:rescued-app")
	reqRescuedApp.Repo = "owner/app"
	rescuedApp, _, err := store.CreateTicket(ctx, reqRescuedApp)
	if err != nil {
		t.Fatal(err)
	}
	stewardRetry(rescuedApp, 10, 1, &at)
	stewardRetry(rescuedApp, 10, 2, &at)
	mergedAppAt := at.Add(10 * time.Minute)
	at = mergedAppAt
	if _, _, err := store.Apply(ctx, rescuedApp.ID, StateWorking, Transition{State: StateDone, PRNumber: 10, PROpenedAt: &mergedAppAt, MergedAt: &mergedAppAt}); err != nil {
		t.Fatal(err)
	}

	// Ticket in owner/app: 1 steward retry, still open (not merged) -> 1 retry, 0 rescued.
	at = time.Date(2026, 5, 19, 9, 0, 0, 0, time.UTC)
	reqUnmergedApp := request("api:unmerged-app")
	reqUnmergedApp.Repo = "owner/app"
	unmergedApp, _, err := store.CreateTicket(ctx, reqUnmergedApp)
	if err != nil {
		t.Fatal(err)
	}
	stewardRetry(unmergedApp, 11, 1, &at)

	// Ticket in owner/app: merged cleanly without steward retries -> 0 retries, 0 rescued.
	at = time.Date(2026, 5, 19, 12, 0, 0, 0, time.UTC)
	reqCleanApp := request("api:clean-app")
	reqCleanApp.Repo = "owner/app"
	cleanApp, _, err := store.CreateTicket(ctx, reqCleanApp)
	if err != nil {
		t.Fatal(err)
	}
	cleanMergedAt := at.Add(5 * time.Minute)
	at = cleanMergedAt
	if _, _, err := store.Apply(ctx, cleanApp.ID, StateWorking, Transition{State: StateDone, PRNumber: 12, PROpenedAt: &cleanMergedAt, MergedAt: &cleanMergedAt}); err != nil {
		t.Fatal(err)
	}

	// Ticket in owner/api: 1 steward retry and merged in range -> 1 retry, 1 rescued.
	at = time.Date(2026, 5, 20, 9, 0, 0, 0, time.UTC)
	reqRescuedAPI := request("api:rescued-api")
	reqRescuedAPI.Repo = "owner/api"
	rescuedAPI, _, err := store.CreateTicket(ctx, reqRescuedAPI)
	if err != nil {
		t.Fatal(err)
	}
	stewardRetry(rescuedAPI, 20, 1, &at)
	mergedAPIAt := at.Add(5 * time.Minute)
	at = mergedAPIAt
	if _, _, err := store.Apply(ctx, rescuedAPI.ID, StateWorking, Transition{State: StateDone, PRNumber: 20, PROpenedAt: &mergedAPIAt, MergedAt: &mergedAPIAt}); err != nil {
		t.Fatal(err)
	}

	all, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	if all.Steward != (StewardStats{Retries: 4, Rescued: 2}) {
		t.Fatalf("all steward = %+v, want {Retries:4 Rescued:2}", all.Steward)
	}

	app, err := store.Stats(ctx, 7, "owner/app")
	if err != nil {
		t.Fatal(err)
	}
	if app.Steward != (StewardStats{Retries: 3, Rescued: 1}) {
		t.Fatalf("app steward = %+v, want {Retries:3 Rescued:1}", app.Steward)
	}

	apiStats, err := store.Stats(ctx, 7, "owner/api")
	if err != nil {
		t.Fatal(err)
	}
	if apiStats.Steward != (StewardStats{Retries: 1, Rescued: 1}) {
		t.Fatalf("api steward = %+v, want {Retries:1 Rescued:1}", apiStats.Steward)
	}
}

func TestStatsMergeGateBreakdown(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	createInRepo := func(key, repo string) Ticket {
		t.Helper()
		req := request(key)
		req.Repo = repo
		tk, _, err := store.CreateTicket(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}

	// Old ticket outside 7-day window, inside 30-day window.
	at := time.Date(2026, 6, 1, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	oldMerged := at.Add(15 * time.Minute)
	oldTicket := createInRepo("api:mg-old", "owner/app")
	runTo(t, store, oldTicket, Transition{
		State:      StateDone,
		PRNumber:   1,
		PROpenedAt: &at,
		MergedAt:   &oldMerged,
		MergeGate:  &MergeGate{Decision: "approve", Risk: "low", Reason: "Small doc typo."},
	})

	// Tickets inside the 7-day window on June 15.
	at = time.Date(2026, 6, 15, 9, 0, 0, 0, time.UTC)

	// No merge-gate verdict recorded: excluded from evaluated count.
	noGate := createInRepo("api:mg-none", "owner/app")
	noGateMerged := at.Add(10 * time.Minute)
	runTo(t, store, noGate, Transition{State: StateDone, PRNumber: 2, PROpenedAt: &at, MergedAt: &noGateMerged})

	// 1. Approved + low risk + merged with zero human reviews -> auto_merged.
	autoMerged := createInRepo("api:mg-auto", "owner/app")
	t1Merged := at.Add(20 * time.Minute)
	runTo(t, store, autoMerged, Transition{
		State:      StateDone,
		PRNumber:   3,
		PROpenedAt: &at,
		MergedAt:   &t1Merged,
		MergeGate:  &MergeGate{Decision: "approve", Risk: "low", Reason: "Covered by unit tests."},
	})

	// 2. Approved + low risk + merged with a human review (e.g. observe mode) -> approved, not auto_merged.
	reviewedApproved := createInRepo("api:mg-observed", "owner/app")
	t2Reviewed := at.Add(25 * time.Minute)
	t2Merged := at.Add(30 * time.Minute)
	runTo(t, store, reviewedApproved, Transition{
		State:      StateDone,
		PRNumber:   4,
		PROpenedAt: &at,
		MergedAt:   &t2Merged,
		Reviews:    &Reviews{Count: 1, First: &t2Reviewed},
		MergeGate:  &MergeGate{Decision: "approve", Risk: "low", Reason: "Low-risk refactor."},
	})

	// 3. Approved + low risk + still open -> approved, not auto_merged.
	openApproved := createInRepo("api:mg-open", "owner/app")
	runTo(t, store, openApproved, Transition{
		State:      StatePRReady,
		PRNumber:   5,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "approve", Risk: "low", Reason: "Waiting on CI."},
	})

	// 4. Approved decision but medium risk -> held_policy, not approved.
	mediumApproved := createInRepo("api:mg-med-approve", "owner/app")
	runTo(t, store, mediumApproved, Transition{
		State:      StatePRReady,
		PRNumber:   6,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "approve", Risk: "medium", Reason: "Changes API response schema."},
	})

	// 5. Human review + high risk (policy) -> held_policy.
	highPolicy := createInRepo("api:mg-high-policy", "owner/app")
	runTo(t, store, highPolicy, Transition{
		State:      StatePRReady,
		PRNumber:   7,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "human_review", Risk: "high", Reason: "Alters authentication flow."},
	})

	// 6. Human review + medium risk + Tripwire prefix -> held_tripwire.
	medTripwire := createInRepo("api:mg-med-tripwire", "owner/app")
	runTo(t, store, medTripwire, Transition{
		State:      StatePRReady,
		PRNumber:   8,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "human_review", Risk: "medium", Reason: "Tripwire: modified .github/workflows/ci.yml"},
	})

	// 7. Separate repo: human review + low risk + Tripwire prefix -> held_tripwire + low_risk.
	apiTripwire := createInRepo("api:mg-api-tripwire", "owner/api")
	runTo(t, store, apiTripwire, Transition{
		State:      StatePRReady,
		PRNumber:   9,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "human_review", Risk: "low", Reason: "Tripwire: touched deploy manifest"},
	})

	// 8. Separate repo: approved + low risk + merged via SetPRState with 0 reviews -> auto_merged.
	apiAuto := createInRepo("api:mg-api-auto", "owner/api")
	runTo(t, store, apiAuto, Transition{
		State:      StatePRReady,
		PRNumber:   10,
		PROpenedAt: &at,
		MergeGate:  &MergeGate{Decision: "approve", Risk: "low", Reason: "Safe formatting change."},
	})
	listed, err := store.TicketsWithOpenPRs(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, tk := range listed {
		if tk.ID == apiAuto.ID {
			if _, _, err := store.SetPRState(ctx, tk, PRUpdate{Number: 10, State: PRMerged, At: at.Add(40 * time.Minute), OpenedAt: at, Reviews: &Reviews{}}); err != nil {
				t.Fatal(err)
			}
		}
	}

	// Unfiltered 7-day window.
	all7, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}
	wantAll7 := StatsMergeGate{
		Evaluated:    8,
		Approved:     4,
		AutoMerged:   2,
		HeldPolicy:   2,
		HeldTripwire: 2,
		LowRisk:      5,
		MediumRisk:   2,
		HighRisk:     1,
	}
	if all7.MergeGate != wantAll7 {
		t.Fatalf("all 7d merge_gate = %+v, want %+v", all7.MergeGate, wantAll7)
	}

	// Filtered to owner/app (7d).
	app7, err := store.Stats(ctx, 7, "owner/app")
	if err != nil {
		t.Fatal(err)
	}
	wantApp7 := StatsMergeGate{
		Evaluated:    6,
		Approved:     3,
		AutoMerged:   1,
		HeldPolicy:   2,
		HeldTripwire: 1,
		LowRisk:      3,
		MediumRisk:   2,
		HighRisk:     1,
	}
	if app7.MergeGate != wantApp7 {
		t.Fatalf("owner/app 7d merge_gate = %+v, want %+v", app7.MergeGate, wantApp7)
	}

	// Filtered to owner/api (7d).
	api7, err := store.Stats(ctx, 7, "owner/api")
	if err != nil {
		t.Fatal(err)
	}
	wantAPI7 := StatsMergeGate{
		Evaluated:    2,
		Approved:     1,
		AutoMerged:   1,
		HeldPolicy:   0,
		HeldTripwire: 1,
		LowRisk:      2,
		MediumRisk:   0,
		HighRisk:     0,
	}
	if api7.MergeGate != wantAPI7 {
		t.Fatalf("owner/api 7d merge_gate = %+v, want %+v", api7.MergeGate, wantAPI7)
	}

	// Unfiltered 30-day window includes the June 1 ticket.
	all30, err := store.Stats(ctx, 30, "")
	if err != nil {
		t.Fatal(err)
	}
	wantAll30 := wantAll7
	wantAll30.Evaluated++
	wantAll30.Approved++
	wantAll30.AutoMerged++
	wantAll30.LowRisk++
	if all30.MergeGate != wantAll30 {
		t.Fatalf("all 30d merge_gate = %+v, want %+v", all30.MergeGate, wantAll30)
	}
}

const hour = int64(time.Hour / time.Millisecond)

func timedRunWithStages(t *testing.T, store *Store, at *time.Time, ticket Ticket, status string, transition Transition, waitMinutes, runMinutes int, stages ...protocol.StageResult) {
	t.Helper()
	if _, err := store.QueueRun(t.Context(), ticket.ID, "claude"); err != nil {
		t.Fatal(err)
	}
	*at = at.Add(time.Duration(waitMinutes) * time.Minute)
	claim, err := store.ClaimRun(t.Context(), "runner", []string{"claude"}, at.Add(time.Hour), nil)
	if err != nil || claim == nil {
		t.Fatalf("claim = %v, err = %v", claim, err)
	}
	*at = at.Add(time.Duration(runMinutes) * time.Minute)
	tokens, cost := protocol.Totals(stages)
	if _, _, err := store.CompleteRun(t.Context(), RunCompletion{
		RunID:  claim.Run.ID,
		Status: status,
		Tokens: tokens,
		Cost:   cost,
		Stages: stages,
	}, func(Ticket, string) Transition {
		return transition
	}); err != nil {
		t.Fatal(err)
	}
}

func assertStatsJobCostAndTiming(t *testing.T, store *Store) {
	t.Helper()
	ctx := t.Context()

	createWith := func(key, repo, preset string) Ticket {
		t.Helper()
		req := request(key)
		req.Repo = repo
		req.Agent = preset
		tk, _, err := store.CreateTicket(ctx, req)
		if err != nil {
			t.Fatal(err)
		}
		return tk
	}

	// Job 1 (2026-07-08): coding, owner/app, done merged PR, 2 runs + CI.
	// Spend = 0.40 + 0.10 + 0.20 + 0.30 + 0.50 = 1.50. Duration = 120s + 60s = 180s.
	at := time.Date(2026, 7, 8, 9, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })
	j1 := createWith("api:jct-1", "owner/app", "coding")
	timedRunWithStages(t, store, &at, j1, RunSucceeded, Transition{State: StatePRReady, PRNumber: 101}, 1, 2,
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 60_000, Cost: float64Ptr(0.40), EstimatedCost: float64Ptr(0.10)},
		protocol.StageResult{Name: "review", State: RunSucceeded, DurationMillis: 30_000, Cost: float64Ptr(0.20)},
		protocol.StageResult{Name: "publish", State: protocol.StageSkipped, DurationMillis: 99_000})
	if _, err := store.Reply(ctx, j1.ID, "alice", []Comment{{Body: "Please revise"}}); err != nil {
		t.Fatal(err)
	}
	j1Merged := at.Add(5 * time.Minute)
	timedRunWithStages(t, store, &at, j1, RunSucceeded, Transition{State: StateDone, PRNumber: 101, MergedAt: &j1Merged}, 1, 1,
		protocol.StageResult{Name: "revise", State: RunSucceeded, DurationMillis: 40_000, Cost: float64Ptr(0.30)})
	if err := store.SaveCIRun(ctx, CIRun{Repo: j1.Repo, ID: 1001, Attempt: 1, Branch: j1.Branch(), Created: at, Minutes: 5, USD: 0.50}); err != nil {
		t.Fatal(err)
	}

	// Job 6 (2026-07-09): fast, owner/api, done no-PR.
	// Spend = 2.00. Duration = 120s.
	at = time.Date(2026, 7, 9, 9, 0, 0, 0, time.UTC)
	j6 := createWith("api:jct-6", "owner/api", "fast")
	timedRunWithStages(t, store, &at, j6, RunSucceeded, Transition{State: StateDone}, 1, 2,
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 100_000, Cost: float64Ptr(2.00)})

	// Job 2 (2026-07-10): coding, owner/app, done no-PR (reported + estimated).
	// Spend = 0.50 + 0.25 = 0.75. Duration = 60s.
	at = time.Date(2026, 7, 10, 9, 0, 0, 0, time.UTC)
	j2 := createWith("api:jct-2", "owner/app", "coding")
	timedRunWithStages(t, store, &at, j2, RunSucceeded, Transition{State: StateDone}, 1, 1,
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 40_000, Cost: float64Ptr(0.50)},
		protocol.StageResult{Name: "review", State: RunSucceeded, DurationMillis: 20_000, EstimatedCost: float64Ptr(0.25), CostUnknown: true})

	// Job 3 (2026-07-10): coding, owner/app, failed + CI.
	// Spend = 0.90 + 0.35 = 1.25. Duration = 180s.
	j3 := createWith("api:jct-3", "owner/app", "coding")
	timedRunWithStages(t, store, &at, j3, RunFailed, Transition{State: StateFailed}, 1, 3,
		protocol.StageResult{Name: "implement", State: RunFailed, DurationMillis: 120_000, Cost: float64Ptr(0.90)})
	if err := store.SaveCIRun(ctx, CIRun{Repo: j3.Repo, ID: 1002, Attempt: 1, Branch: j3.Branch(), Created: at, Minutes: 3, USD: 0.35}); err != nil {
		t.Fatal(err)
	}

	// Job 4 (2026-07-10): coding, owner/app, done unpriced (must NOT deflate averages).
	j4 := createWith("api:jct-4", "owner/app", "coding")
	timedRunWithStages(t, store, &at, j4, RunSucceeded, Transition{State: StateDone}, 1, 1,
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 50_000, CostUnknown: true})

	// Job 5 (2026-07-10): coding, owner/app, cancelled with spend (excluded from failed, averages, timing).
	j5 := createWith("api:jct-5", "owner/app", "coding")
	timedRunWithStages(t, store, &at, j5, RunCancelled, Transition{State: StateCancelled}, 1, 5,
		protocol.StageResult{Name: "implement", State: RunCancelled, DurationMillis: 250_000, Cost: float64Ptr(5.00)})

	// Job 7 (2026-07-10): fast, owner/api, failed partially unpriced (no_list_price).
	j7 := createWith("api:jct-7", "owner/api", "fast")
	timedRunWithStages(t, store, &at, j7, RunFailed, Transition{State: StateFailed}, 1, 1,
		protocol.StageResult{Name: "implement", State: RunFailed, DurationMillis: 30_000, EstimatedCost: float64Ptr(0.10), CostUnknown: true, NoListPrice: true})

	stats, err := store.Stats(ctx, 7, "")
	if err != nil {
		t.Fatal(err)
	}

	// Overall JobCost checks.
	jc := stats.JobCost
	if jc.FinishedJobs != 6 || jc.SuccessJobs != 4 || jc.FailedJobs != 2 || jc.CancelledJobs != 1 {
		t.Fatalf("job counts = %+v", jc)
	}
	if jc.PricedJobs != 4 || jc.PricedSuccessJobs != 3 || jc.PricedFailedJobs != 1 || jc.UnknownJobs != 2 || jc.UnknownSuccessJobs != 1 || jc.UnknownFailedJobs != 1 {
		t.Fatalf("priced/unknown counts = %+v", jc)
	}
	if !approx(jc.TotalSpend, 5.50) || !approx(jc.SuccessSpend, 4.25) || !approx(jc.FailedSpend, 1.25) || !approx(jc.CancelledSpend, 5.00) {
		t.Fatalf("spend totals = %+v", jc)
	}
	if jc.TotalSpendPerSuccess == nil || !approx(*jc.TotalSpendPerSuccess, 5.50/3.0) {
		t.Fatalf("total_spend_per_success = %v, want %v", jc.TotalSpendPerSuccess, 5.50/3.0)
	}
	if jc.AvgCostPerJob == nil || !approx(*jc.AvgCostPerJob, 5.50/4.0) {
		t.Fatalf("avg_cost_per_job = %v, want %v", jc.AvgCostPerJob, 5.50/4.0)
	}
	if jc.AvgCostPerSuccess == nil || !approx(*jc.AvgCostPerSuccess, 4.25/3.0) {
		t.Fatalf("avg_cost_per_success = %v, want %v", jc.AvgCostPerSuccess, 4.25/3.0)
	}
	if jc.AvgCostPerFailed == nil || !approx(*jc.AvgCostPerFailed, 1.25) {
		t.Fatalf("avg_cost_per_failed = %v, want 1.25", jc.AvgCostPerFailed)
	}

	// DailyJobCost checks: gap day 2026-07-07 has nil averages (not $0).
	if len(stats.DailyJobCost) != 7 {
		t.Fatalf("len(daily_job_cost) = %d, want 7", len(stats.DailyJobCost))
	}
	gap := stats.DailyJobCost[3]
	if gap.Day != "2026-07-07" || gap.FinishedJobs != 0 || gap.TotalSpendPerSuccess != nil || gap.AvgCostPerJob != nil || gap.AvgCostPerSuccess != nil || gap.AvgCostPerFailed != nil {
		t.Fatalf("gap day = %+v", gap)
	}
	day8 := stats.DailyJobCost[4]
	if day8.Day != "2026-07-08" || day8.SuccessJobs != 1 || day8.AvgCostPerSuccess == nil || !approx(*day8.AvgCostPerSuccess, 1.50) || day8.AvgCostPerFailed != nil {
		t.Fatalf("2026-07-08 = %+v", day8)
	}
	day10 := stats.DailyJobCost[6]
	if day10.Day != "2026-07-10" || day10.PricedJobs != 2 || day10.UnknownJobs != 2 || day10.CancelledJobs != 1 ||
		day10.TotalSpendPerSuccess == nil || !approx(*day10.TotalSpendPerSuccess, 2.00) ||
		day10.AvgCostPerJob == nil || !approx(*day10.AvgCostPerJob, 1.00) ||
		day10.AvgCostPerSuccess == nil || !approx(*day10.AvgCostPerSuccess, 0.75) ||
		day10.AvgCostPerFailed == nil || !approx(*day10.AvgCostPerFailed, 1.25) {
		t.Fatalf("2026-07-10 = %+v", day10)
	}

	// Per-pipeline StatsGroup.JobCost and PipelineDailyCost.
	presetByName := map[string]StatsGroup{}
	for _, g := range stats.Presets {
		presetByName[g.Name] = g
	}
	codingJC := presetByName["coding"].JobCost
	if codingJC.FinishedJobs != 4 || codingJC.PricedSuccessJobs != 2 || codingJC.PricedFailedJobs != 1 || codingJC.UnknownSuccessJobs != 1 || codingJC.CancelledJobs != 1 || !approx(codingJC.TotalSpend, 3.50) {
		t.Fatalf("coding job_cost = %+v", codingJC)
	}
	fastJC := presetByName["fast"].JobCost
	if fastJC.FinishedJobs != 2 || fastJC.PricedSuccessJobs != 1 || fastJC.UnknownFailedJobs != 1 || !approx(fastJC.TotalSpend, 2.00) || fastJC.AvgCostPerFailed != nil {
		t.Fatalf("fast job_cost = %+v", fastJC)
	}
	if len(stats.PipelineDailyCost["coding"]) != 7 || len(stats.PipelineDailyCost["fast"]) != 7 {
		t.Fatalf("pipeline_daily_cost keys = %v", stats.PipelineDailyCost)
	}

	// Repo filter restricts job cost and timing cleanly.
	appOnly, err := store.Stats(ctx, 7, "owner/app")
	if err != nil {
		t.Fatal(err)
	}
	if appOnly.JobCost.FinishedJobs != 4 || !approx(appOnly.JobCost.TotalSpend, 3.50) || len(appOnly.PipelineTimings) != 1 || appOnly.PipelineTimings[0].Pipeline != "coding" {
		t.Fatalf("owner/app filtered = job_cost:%+v timings:%+v", appOnly.JobCost, appOnly.PipelineTimings)
	}

	// PipelineTimings: coding first (4 finished jobs), fast second (2 finished jobs).
	if len(stats.PipelineTimings) != 2 || stats.PipelineTimings[0].Pipeline != "coding" || stats.PipelineTimings[1].Pipeline != "fast" {
		t.Fatalf("pipeline_timings = %+v", stats.PipelineTimings)
	}
	codingTiming := stats.PipelineTimings[0]
	// Coding durations: success=[60s, 60s, 180s] (sum=300s, avg=100s, med=60s), failed=[180s], total=[60s, 60s, 180s, 180s] (sum=480s, avg=120s, med=60s).
	if codingTiming.Overall.Total.Count != 4 || codingTiming.Overall.Total.TotalMillis != 480_000 || *codingTiming.Overall.Total.AvgMillis != 120_000 || *codingTiming.Overall.Total.MedianMillis != 60_000 {
		t.Fatalf("coding overall total = %+v", codingTiming.Overall.Total)
	}
	if codingTiming.Overall.Successful.Count != 3 || codingTiming.Overall.Successful.TotalMillis != 300_000 || *codingTiming.Overall.Successful.AvgMillis != 100_000 || *codingTiming.Overall.Successful.MedianMillis != 60_000 {
		t.Fatalf("coding overall success = %+v", codingTiming.Overall.Successful)
	}
	if codingTiming.Overall.Failed.Count != 1 || codingTiming.Overall.Failed.TotalMillis != 180_000 || *codingTiming.Overall.Failed.AvgMillis != 180_000 || *codingTiming.Overall.Failed.MedianMillis != 180_000 {
		t.Fatalf("coding overall failed = %+v", codingTiming.Overall.Failed)
	}
	// Cancelled job 5 (250s implement) and skipped publish must NOT appear in steps.
	stepByName := map[string]StepTiming{}
	for _, st := range codingTiming.Steps {
		stepByName[st.Step] = st
	}
	if _, skippedPresent := stepByName["publish"]; skippedPresent {
		t.Fatalf("skipped publish step leaked into timing: %+v", codingTiming.Steps)
	}
	// coding implement: success=[40s, 50s, 60s], failed=[120s], total=[40s, 50s, 60s, 120s] (sum=270s, avg=67500, med=50s).
	implTiming := stepByName["implement"].Timing
	if implTiming.Total.Count != 4 || implTiming.Total.TotalMillis != 270_000 || *implTiming.Total.AvgMillis != 67_500 || *implTiming.Total.MedianMillis != 50_000 {
		t.Fatalf("coding implement total = %+v", implTiming.Total)
	}
	if implTiming.Failed.Count != 1 || implTiming.Failed.TotalMillis != 120_000 {
		t.Fatalf("coding implement failed = %+v", implTiming.Failed)
	}
	// Overall StepTimings includes both coding and fast (implement total count = 6, sum = 270s + 130s = 400s).
	overallStepByName := map[string]StepTiming{}
	for _, st := range stats.StepTimings {
		overallStepByName[st.Step] = st
	}
	if overallStepByName["implement"].Timing.Total.Count != 6 || overallStepByName["implement"].Timing.Total.TotalMillis != 400_000 {
		t.Fatalf("overall implement = %+v", overallStepByName["implement"])
	}
}

func TestStatsJobCostAndTiming(t *testing.T) {
	assertStatsJobCostAndTiming(t, openStore(t))
}

func TestStatsJobCostAndTimingPostgresDialect(t *testing.T) {
	queries := []string{
		finishedTicketsBaseQuery,
		finishedRunsBaseQuery,
		finishedStagesBaseQuery,
		branchCICostBaseQuery,
	}
	sqliteOnly := []string{"strftime", "julianday", "IFNULL", "datetime("}
	for _, q := range queries {
		rebound := dialectPostgres.rebind(q)
		if strings.Contains(rebound, "?") {
			t.Fatalf("postgres rebind left '?' in query:\n%s", rebound)
		}
		for _, bad := range sqliteOnly {
			if strings.Contains(strings.ToLower(q), strings.ToLower(bad)) {
				t.Fatalf("query uses SQLite-only syntax %q:\n%s", bad, q)
			}
		}
	}
	if pgURL := strings.TrimSpace(os.Getenv("TEST_POSTGRES_URL")); pgURL != "" {
		assertStatsJobCostAndTiming(t, openPostgresTestStore(t, pgURL))
	}
}

func TestStatsPreservesSoftDeletedFailedJobCostAndTiming(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	at := time.Date(2026, 7, 10, 10, 0, 0, 0, time.UTC)
	store.SetClock(func() time.Time { return at })

	doneReq := request("api:sd-done")
	doneReq.Repo = "owner/app"
	doneReq.Agent = "coding"
	doneTk, _, err := store.CreateTicket(ctx, doneReq)
	if err != nil {
		t.Fatal(err)
	}
	timedRunWithStages(t, store, &at, doneTk, RunSucceeded, Transition{State: StateDone}, 1, 1,
		protocol.StageResult{Name: "implement", State: RunSucceeded, DurationMillis: 60_000, Cost: float64Ptr(1.00)})

	failReq := request("api:sd-fail")
	failReq.Repo = "owner/app"
	failReq.Agent = "coding"
	failTk, _, err := store.CreateTicket(ctx, failReq)
	if err != nil {
		t.Fatal(err)
	}
	timedRunWithStages(t, store, &at, failTk, RunFailed, Transition{State: StateFailed}, 1, 2,
		protocol.StageResult{Name: "implement", State: RunFailed, DurationMillis: 120_000, Cost: float64Ptr(2.50)})

	if err := store.DeleteTicket(ctx, failTk.ID); err != nil {
		t.Fatal(err)
	}
	stats, err := store.Stats(ctx, 14, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.JobCost.FinishedJobs != 2 || stats.JobCost.SuccessJobs != 1 || stats.JobCost.FailedJobs != 1 {
		t.Fatalf("JobCost counts after soft-delete = %+v", stats.JobCost)
	}
	if !approx(stats.JobCost.TotalSpend, 3.50) || !approx(stats.JobCost.FailedSpend, 2.50) {
		t.Fatalf("JobCost spend after soft-delete = %+v", stats.JobCost)
	}
	if len(stats.DailyJobCost) == 0 || !approx(stats.DailyJobCost[len(stats.DailyJobCost)-1].TotalSpend, 3.50) {
		t.Fatalf("DailyJobCost after soft-delete = %+v", stats.DailyJobCost)
	}
	if len(stats.PipelineTimings) != 1 || stats.PipelineTimings[0].Overall.Failed.Count != 1 || stats.PipelineTimings[0].Overall.Failed.TotalMillis != 120_000 {
		t.Fatalf("PipelineTimings after soft-delete = %+v", stats.PipelineTimings)
	}
	if len(stats.StepTimings) != 1 || stats.StepTimings[0].Timing.Failed.Count != 1 || stats.StepTimings[0].Timing.Failed.TotalMillis != 120_000 {
		t.Fatalf("StepTimings after soft-delete = %+v", stats.StepTimings)
	}
}
