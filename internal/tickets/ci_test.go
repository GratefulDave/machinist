package tickets

import (
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestCICostJoinsTheJobOfItsBranch(t *testing.T) {
	store := openStore(t)
	ticket := createTicket(t, store, "api:ci")
	runTo(t, store, ticket, Transition{State: StateDone}, protocol.StageResult{Name: "implement", State: RunSucceeded, Cost: float64Ptr(2)})
	save := func(id int64, attempt int, branch string, usd float64) {
		t.Helper()
		if err := store.SaveCIRun(t.Context(), CIRun{Repo: ticket.Repo, ID: id, Attempt: attempt, Branch: branch, Created: time.Now(), Minutes: 1, USD: usd}); err != nil {
			t.Fatal(err)
		}
	}
	save(1, 1, ticket.Branch(), 0.10)
	// A later attempt replaces the run's figures.
	save(1, 2, ticket.Branch(), 0.25)
	save(2, 1, "main", 0.50)
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	total := func(cost, estimated float64) float64 { return cost + estimated }
	if got := total(stats.Cost, stats.EstimatedCost); got != 2.25 || stats.CICost != 0.25 || stats.CIOutside != 0.50 {
		t.Fatalf("total=%v ci=%v outside=%v", got, stats.CICost, stats.CIOutside)
	}
	if got := total(stats.Repos[0].Cost, stats.Repos[0].EstimatedCost); got != 2.25 || stats.MonthSpend.CICost != 0.25 {
		t.Fatalf("repo=%v month=%+v", got, stats.MonthSpend)
	}
	if usd, err := store.TicketCI(t.Context(), ticket); err != nil || usd != 0.25 {
		t.Fatalf("job CI=%v err=%v", usd, err)
	}
}

func TestTicketSpendAndFormatSpendSummary(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	empty := createTicket(t, store, "api:spend-empty")
	spend, err := store.TicketSpend(ctx, empty)
	if err != nil {
		t.Fatal(err)
	}
	if got := FormatSpendSummary(spend); got != "" {
		t.Fatalf("empty spend summary = %q, want empty", got)
	}

	ticket := createTicket(t, store, "api:spend-full")
	runTo(t, store, ticket, Transition{State: StateDone},
		protocol.StageResult{Name: "implement", State: RunSucceeded, Cost: float64Ptr(40), Tokens: int64Ptr(1000)},
		protocol.StageResult{Name: "review", State: RunSucceeded, CostUnknown: true, EstimatedCost: float64Ptr(5.92), Tokens: int64Ptr(500)},
	)
	if err := store.SaveCIRun(ctx, CIRun{Repo: ticket.Repo, ID: 99, Attempt: 1, Branch: ticket.Branch(), Created: time.Now(), Minutes: 2, USD: 0.25}); err != nil {
		t.Fatal(err)
	}
	spend, err = store.TicketSpend(ctx, ticket)
	if err != nil {
		t.Fatal(err)
	}
	if spend.Tokens != 1500 || spend.AgentCost != 45.92 || spend.CICost != 0.25 || spend.Total != 46.17 || !spend.HasAgentPrice || spend.UnknownStages {
		t.Fatalf("unexpected spend: %+v", spend)
	}
	if got := FormatSpendSummary(spend); got != "$46.17 (Agents $45.92 · CI $0.25)" {
		t.Fatalf("FormatSpendSummary = %q", got)
	}

	cases := []struct {
		name  string
		spend Spend
		want  string
	}{
		{"agent only", Spend{AgentCost: 12.5, Total: 12.5, HasAgentPrice: true}, "$12.50"},
		{"thousands", Spend{AgentCost: 1234.5, Total: 1234.5, HasAgentPrice: true}, "$1,234.50"},
		{"tiny CI only", Spend{CICost: 0.002, Total: 0.002}, "under $0.01 (Agents $0.00 · CI under $0.01)"},
		{"tiny CI with agent", Spend{AgentCost: 1.00, CICost: 0.002, Total: 1.002, HasAgentPrice: true}, "$1.00 (Agents $1.00 · CI under $0.01)"},
		{"unknown only", Spend{UnknownStages: true}, "price not known"},
		{"partial with CI", Spend{AgentCost: 2.0, CICost: 0.5, Total: 2.5, HasAgentPrice: true, UnknownStages: true}, "$2.50 (CI $0.50; some agent steps had no list price)"},
		{"partial no CI", Spend{AgentCost: 2.0, Total: 2.0, HasAgentPrice: true, UnknownStages: true}, "$2.00 (some steps had no list price)"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := FormatSpendSummary(tc.spend); got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if has, err := store.HasReported(ctx, ticket.ID, ReportPRCost); err != nil || has {
		t.Fatalf("HasReported before mark = (%v, %v), want false", has, err)
	}
	if err := store.MarkReported(ctx, ticket.ID, ReportPRCost); err != nil {
		t.Fatal(err)
	}
	if has, err := store.HasReported(ctx, ticket.ID, ReportPRCost); err != nil || !has {
		t.Fatalf("HasReported after mark = (%v, %v), want true", has, err)
	}
}
