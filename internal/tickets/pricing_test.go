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

// In dollars: (42,527*1.50 + 155,621*0.075 + 3,565*7.50) / 1,000,000.
// Rates: https://aistudio.google.com/docs/whats-new-gemini-helium
const heliumCanaryEstimate = 0.102199575

func heliumCanaryStage() protocol.StageResult {
	return protocol.StageResult{
		Name: "tests-first", State: RunSucceeded, Tokens: int64Ptr(201_713), CostUnknown: true,
		Agents:   []protocol.Agent{{Name: "test-author", Harness: "agy", Model: "gemini-helium-high"}},
		Unpriced: []protocol.TokenUse{{Model: "gemini-4-helium", Input: 42_527, CacheRead: 155_621, Output: 3_565}},
	}
}

func TestCompletedHeliumStageIsPricedWithoutCatalogEntry(t *testing.T) {
	const codexCost, claudeCost = 0.00913431, 0.02134438
	for _, tc := range []struct {
		name    string
		catalog prices.List
	}{
		{"no catalog", nil},
		{"cached catalog omits Helium", prices.List{"google/gemini-4-neon": {Input: 3, CacheRead: 0.15, Output: 15}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := openStore(t)
			if tc.catalog != nil {
				if err := store.SetPrices(t.Context(), tc.catalog); err != nil {
					t.Fatal(err)
				}
			}
			id := createTicket(t, store, "api:helium")
			runTo(t, store, id, Transition{State: StateDone}, heliumCanaryStage(),
				protocol.StageResult{Name: "implement", State: RunSucceeded, Cost: float64Ptr(codexCost),
					Agents: []protocol.Agent{{Name: "builder", Harness: "pi", Model: "openai-codex/gpt-6-luna"}}},
				protocol.StageResult{Name: "review", State: RunSucceeded, Cost: float64Ptr(claudeCost),
					Agents: []protocol.Agent{{Name: "reviewer", Harness: "claude", Model: "claude-haiku"}}})
			runs, err := store.Runs(t.Context(), id.ID)
			if err != nil || len(runs) != 1 || len(runs[0].Stages) != 3 {
				t.Fatalf("runs = %+v, error = %v", runs, err)
			}
			assertHeliumCanaryPrice(t, runs[0].Stages[0])
			for i, want := range []float64{codexCost, claudeCost} {
				got := runs[0].Stages[i+1]
				if got.Cost == nil || *got.Cost != want || got.EstimatedCost != nil || got.CostUnknown {
					t.Errorf("%s stage = %+v; want exact reported cost %v", got.Name, got, want)
				}
			}
			unlisted := createTicket(t, store, "api:unlisted")
			runTo(t, store, unlisted, Transition{State: StateDone},
				protocol.StageResult{Name: "tests-first", State: RunSucceeded, Tokens: int64Ptr(100), CostUnknown: true,
					Agents:   []protocol.Agent{{Name: "test-author", Harness: "agy", Model: "gemini-unlisted-high"}},
					Unpriced: []protocol.TokenUse{{Model: "gemini-unlisted-high", Input: 100}}})
			unknown := onlyStage(t, store, unlisted)
			if unknown.Cost != nil || unknown.EstimatedCost != nil || !unknown.CostUnknown || !unknown.NoListPrice {
				t.Errorf("unlisted stage = %+v; want unknown cost, not zero", unknown)
			}
			stats, err := store.Stats(t.Context(), 7, "")
			if err != nil {
				t.Fatal(err)
			}
			if !approx(stats.Cost, codexCost+claudeCost) || !approx(stats.EstimatedCost, heliumCanaryEstimate) || stats.CostUnknown != 1 {
				t.Errorf("totals: reported=%v estimated=%v unknown=%d; want %v, %v, 1",
					stats.Cost, stats.EstimatedCost, stats.CostUnknown, codexCost+claudeCost, heliumCanaryEstimate)
			}
		})
	}
}

func TestRepricingBlankHeliumStageDoesNotCountItTwice(t *testing.T) {
	store := openStore(t)
	id := createTicket(t, store, "api:old-helium")
	runTo(t, store, id, Transition{State: StateDone}, heliumCanaryStage())
	// Recreate the older stored row: the token breakdown survived, but the
	// model had no list price when the run completed.
	if _, err := store.q().ExecContext(t.Context(), `UPDATE run_stages SET estimated_cost=NULL, no_list_price=1`); err != nil {
		t.Fatal(err)
	}
	for attempt := 1; attempt <= 2; attempt++ {
		if err := store.PriceStages(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertHeliumCanaryPrice(t, onlyStage(t, store, id))
		stats, err := store.Stats(t.Context(), 7, "")
		if err != nil {
			t.Fatal(err)
		}
		if !approx(stats.EstimatedCost, heliumCanaryEstimate) || stats.CostUnknown != 0 {
			t.Errorf("repricing %d: estimated=%v unknown=%d; want %v, 0",
				attempt, stats.EstimatedCost, stats.CostUnknown, heliumCanaryEstimate)
		}
	}
}

func assertHeliumCanaryPrice(t *testing.T, stage protocol.StageResult) {
	t.Helper()
	if stage.EstimatedCost == nil {
		t.Errorf("%s stage has no estimate; want %.9f USD", stage.Name, heliumCanaryEstimate)
	} else if math.Abs(*stage.EstimatedCost-heliumCanaryEstimate) > 1e-12 {
		t.Errorf("%s stage estimate = %.12f; want %.9f USD", stage.Name, *stage.EstimatedCost, heliumCanaryEstimate)
	}
	if stage.Cost != nil || stage.NoListPrice {
		t.Errorf("%s stage: reported cost=%v no list price=%v; want list estimate only", stage.Name, stage.Cost, stage.NoListPrice)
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
