package tickets

import (
	"math"
	"testing"

	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

func TestStepsArePricedFromTheirTokensByKind(t *testing.T) {
	store := openStore(t)
	agents := []protocol.Agent{{Name: "implement", Harness: "pi", Model: "openai-codex/gpt-6.2-sol"}}
	split := []protocol.TokenUse{{Model: "openai-codex/gpt-6.2-sol", Input: 400_000, CacheRead: 400_000, CacheWrite: 200_000, Output: 100_000}}
	id := createTicket(t, store, "api:split")
	// The runner's own estimate is replaced by the control plane's.
	runTo(t, store, id, Transition{State: StateDone}, protocol.StageResult{Name: "implement", State: RunSucceeded,
		Tokens: int64Ptr(1_100_000), CostUnknown: true, EstimatedCost: float64Ptr(99), Unpriced: split, Agents: agents})
	stage := onlyStage(t, store, id)
	if stage.EstimatedCost == nil || math.Abs(*stage.EstimatedCost-2.34) > 1e-9 || stage.EstimatedCostHigh != nil || stage.NoListPrice || stage.Unpriced != nil {
		t.Fatalf("stage = %+v", stage)
	}
}

func TestStepsWithOnlyATokenTotalGetARange(t *testing.T) {
	store := openStore(t)
	stage := func(model string) protocol.StageResult {
		return protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(1_000_000), CostUnknown: true,
			Agents: []protocol.Agent{{Name: "implement", Harness: "pi", Model: model}}}
	}
	old, unknown := createTicket(t, store, "api:old"), createTicket(t, store, "api:unknown")
	runTo(t, store, old, Transition{State: StateDone}, stage("openai-codex/gpt-6.2-sol"))
	runTo(t, store, unknown, Transition{State: StateDone}, stage("openai-codex/gpt-7-nova"))
	got := onlyStage(t, store, old)
	if got.EstimatedCost == nil || got.EstimatedCostHigh == nil || math.Abs(*got.EstimatedCost-0.1) > 1e-9 || math.Abs(*got.EstimatedCostHigh-10) > 1e-9 {
		t.Fatalf("old = %+v", got)
	}
	if missing := onlyStage(t, store, unknown); missing.EstimatedCost != nil || !missing.NoListPrice {
		t.Fatalf("unknown = %+v", missing)
	}
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	if math.Abs(stats.EstimatedCost-0.1) > 1e-9 || math.Abs(stats.EstimatedCostHigh-10) > 1e-9 || math.Abs(stats.MonthSpend.EstimatedCostHigh-10) > 1e-9 || stats.CostUnknown != 1 {
		t.Fatalf("stats = %v %v %v %d", stats.EstimatedCost, stats.EstimatedCostHigh, stats.MonthSpend.EstimatedCostHigh, stats.CostUnknown)
	}
	// A newer list prices what had none and leaves earlier estimates alone.
	list := prices.Builtin()
	list["openai/gpt-7-nova"] = prices.Price{Input: 1, CacheRead: 1, CacheWrite: 1, Output: 2}
	list["openai/gpt-6.2-sol"] = prices.Price{Input: 100, CacheRead: 100, CacheWrite: 100, Output: 100}
	if err := store.SetPrices(t.Context(), list); err != nil {
		t.Fatal(err)
	}
	if now := onlyStage(t, store, unknown); now.NoListPrice || now.EstimatedCostHigh == nil || math.Abs(*now.EstimatedCostHigh-2) > 1e-9 {
		t.Fatalf("after the new list = %+v", now)
	}
	if kept := onlyStage(t, store, old); math.Abs(*kept.EstimatedCostHigh-10) > 1e-9 {
		t.Fatalf("earlier estimate changed: %+v", kept)
	}
	if at, err := store.PricesFetchedAt(t.Context()); err != nil || at.IsZero() {
		t.Fatalf("fetched at %v %v", at, err)
	}
}

func TestARangeLeavesOutWhatWasReported(t *testing.T) {
	store := openStore(t)
	id := createTicket(t, store, "api:mixed")
	runTo(t, store, id, Transition{State: StateDone}, protocol.StageResult{Name: "implement", State: RunSucceeded,
		Tokens: int64Ptr(1_000_000), Cost: float64Ptr(4), CostUnknown: true,
		Agents: []protocol.Agent{{Name: "implement", Harness: "pi", Model: "openai-codex/gpt-6.2-sol"}}})
	got := onlyStage(t, store, id)
	if got.EstimatedCost == nil || got.EstimatedCostHigh == nil || *got.EstimatedCost != 0 || math.Abs(*got.EstimatedCostHigh-6) > 1e-9 {
		t.Fatalf("stage = %+v", got)
	}
}

func TestNegativeTokenCountsAreRejected(t *testing.T) {
	store := openStore(t)
	id := createTicket(t, store, "api:negative")
	runTo(t, store, id, Transition{State: StateDone}, protocol.StageResult{Name: "implement", State: RunSucceeded,
		Tokens: int64Ptr(1_000_000), CostUnknown: true, EstimatedCost: float64Ptr(-3),
		Unpriced: []protocol.TokenUse{{Model: "gpt-6.2-sol", Input: 10}, {Model: "gpt-6.2-sol", Output: -5_000_000}},
		Agents:   []protocol.Agent{{Name: "implement", Harness: "pi", Model: "openai-codex/gpt-6.2-sol"}}})
	got := onlyStage(t, store, id)
	if got.EstimatedCost == nil || math.Abs(*got.EstimatedCost-0.1) > 1e-9 || got.EstimatedCostHigh == nil {
		t.Fatalf("stage = %+v", got)
	}
}

func onlyStage(t *testing.T, store *Store, ticket Ticket) protocol.StageResult {
	t.Helper()
	runs, err := store.Runs(t.Context(), ticket.ID)
	if err != nil || len(runs) != 1 || len(runs[0].Stages) != 1 {
		t.Fatalf("runs = %+v %v", runs, err)
	}
	return runs[0].Stages[0]
}
