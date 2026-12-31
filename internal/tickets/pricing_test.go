package tickets

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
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
	if stage.EstimatedCost == nil || math.Abs(*stage.EstimatedCost-2.34) > 1e-9 || stage.NoListPrice || stage.Unpriced != nil {
		t.Fatalf("stage = %+v", stage)
	}
}

func TestStepsWithOnlyATokenTotalAreNotGuessed(t *testing.T) {
	store := openStore(t)
	stage := func(model string) protocol.StageResult {
		return protocol.StageResult{Name: "implement", State: RunSucceeded, Tokens: int64Ptr(1_000_000), CostUnknown: true,
			Agents: []protocol.Agent{{Name: "implement", Harness: "pi", Model: model}}}
	}
	old := createTicket(t, store, "api:old")
	runTo(t, store, old, Transition{State: StateDone}, stage("openai-codex/gpt-6.2-sol"))
	if got := onlyStage(t, store, old); got.EstimatedCost != nil || got.NoListPrice {
		t.Fatalf("old = %+v", got)
	}
	// A range that an earlier release stored is cleared, also by a new list.
	if _, err := store.q().ExecContext(t.Context(), `UPDATE run_stages SET estimated_cost=0.1,estimated_cost_high=10`); err != nil {
		t.Fatal(err)
	}
	if err := store.SetPrices(t.Context(), prices.Builtin()); err != nil {
		t.Fatal(err)
	}
	if got := onlyStage(t, store, old); got.EstimatedCost != nil {
		t.Fatalf("range kept: %+v", got)
	}
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	if stats.EstimatedCost != 0 || stats.CostUnknown != 1 {
		t.Fatalf("stats = %v %d", stats.EstimatedCost, stats.CostUnknown)
	}
	if at, err := store.PricesFetchedAt(t.Context()); err != nil || at.IsZero() {
		t.Fatalf("fetched at %v %v", at, err)
	}
}

func TestStepUsageOfAnEarlierReleaseIsPricedOnce(t *testing.T) {
	store := openStore(t)
	old := createTicket(t, store, "api:usage")
	runTo(t, store, old, Transition{State: StateDone}, protocol.StageResult{Name: "implement", State: RunSucceeded,
		Tokens: int64Ptr(1_000_000), CostUnknown: true, Agents: []protocol.Agent{{Name: "implement", Harness: "agy"}}})
	runs, err := store.Runs(t.Context(), old.ID)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "step-usage.json")
	if err := store.ImportStepUsage(t.Context(), path); err != nil {
		t.Fatal("no file:", err)
	}
	price := func(tokens, input int64) protocol.StageResult {
		t.Helper()
		body := fmt.Sprintf(`[{"run_id":%q,"position":%%d,"step_tokens":%d,"split":[{"model":"gemini-4-neon","input":%d}],"model":"gemini-4-neon"}]`, runs[0].ID, tokens, input)
		var position int
		if err := store.q().QueryRowContext(t.Context(), `SELECT position FROM run_stages WHERE run=?`, runs[0].ID).Scan(&position); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, fmt.Appendf(nil, body, position), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := store.ImportStepUsage(t.Context(), path); err != nil {
			t.Fatal(err)
		}
		if err := store.PriceStages(t.Context()); err != nil {
			t.Fatal(err)
		}
		return onlyStage(t, store, old)
	}
	if got := price(999, 1_000_000); got.EstimatedCost != nil {
		t.Fatalf("another step's figures were taken: %+v", got)
	}
	got := price(1_000_000, 1_000_000)
	if got.EstimatedCost == nil || *got.EstimatedCost != 3 || got.Agents[0].Model != "gemini-4-neon" {
		t.Fatalf("stage = %+v", got)
	}
	if again := price(1_000_000, 2_000_000); *again.EstimatedCost != 3 {
		t.Fatalf("read twice: %+v", again)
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
	if got.EstimatedCost != nil {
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
