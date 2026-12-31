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
