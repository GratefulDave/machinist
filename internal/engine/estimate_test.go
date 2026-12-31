package engine

import (
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Estimated money is stored and totalled apart from reported money.
func TestEstimatedSpendStaysApartFromReportedSpend(t *testing.T) {
	e := newEngine(t)
	newTicket(t, e, "api")
	request := assignRun(t, e)
	tokens, reported, estimated := int64(100), 2.0, 1.25
	codex := []protocol.Agent{{Name: "work", Harness: "codex", Model: "gpt-6.2-sol"}}
	completion := protocol.Completion{State: tickets.RunFailed, Error: "boom", Stages: []protocol.StageResult{
		{Name: "checkout", State: "succeeded", Tokens: &tokens, Cost: &reported},
		{Name: "work", State: "failed", Tokens: &tokens, CostUnknown: true, EstimatedCost: &estimated, NoListPrice: true, Agents: codex},
	}}
	if err := e.Complete(t.Context(), request.RunID, completion); err != nil {
		t.Fatal(err)
	}
	run, err := e.Store.Run(t.Context(), request.RunID)
	if err != nil {
		t.Fatal(err)
	}
	runs, err := e.Store.Runs(t.Context(), run.TicketID)
	if err != nil {
		t.Fatal(err)
	}
	stage := runs[0].Stages[1]
	if stage.EstimatedCost == nil || *stage.EstimatedCost != estimated || !stage.NoListPrice || stage.Cost != nil {
		t.Fatalf("stage = %+v", stage)
	}
	stats, err := e.Store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	day := stats.Daily[len(stats.Daily)-1]
	month := stats.MonthSpend
	if stats.EstimatedCost != estimated || day.EstimatedCost != estimated || month.EstimatedCost != estimated || stats.Presets[0].EstimatedCost != estimated {
		t.Fatalf("stats = %+v", stats)
	}
	if len(stats.Models) != 1 {
		t.Fatalf("models = %+v", stats.Models)
	}
	model := stats.Models[0]
	if model.Model != "gpt-6.2-sol" || model.EstimatedCost != estimated || model.MedianEstimate == nil || model.NoListPrice != 1 || model.HasCost {
		t.Fatalf("model = %+v", model)
	}
}
