package tickets

import (
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

// An agy and an Oh My Pi agent in one step, priced by an earlier release that
// left both unnamed, or imported fresh from the usage file.
func TestAgentsOfAStepAreNamedAndGivenTheirOwnSpend(t *testing.T) {
	for _, earlier := range []bool{true, false} {
		t.Run(fmt.Sprintf("imported before=%v", earlier), func(t *testing.T) {
			store := openStore(t)
			named := createTicket(t, store, "api:named")
			runTo(t, store, named, Transition{State: StateDone}, protocol.StageResult{Name: "review", State: RunSucceeded, Cost: float64Ptr(1),
				Agents: []protocol.Agent{{Name: "review-omp-astra", Harness: "pi", Model: "openai-codex/gpt-6.3-astra", Command: "omp-astra.sh"}}})
			revise := createTicket(t, store, "api:revise")
			runTo(t, store, revise, Transition{State: StateDone}, protocol.StageResult{Name: "revise", State: RunSucceeded,
				Tokens: int64Ptr(1_500_000), Cost: float64Ptr(2), CostUnknown: true,
				Agents: []protocol.Agent{{Name: "revise", Harness: "agy"}, {Name: "review-omp-astra", Harness: "pi"}}})
			runs, err := store.Runs(t.Context(), revise.ID)
			if err != nil {
				t.Fatal(err)
			}
			split := `[{"model":"gemini-4-neon","input":1000000}]`
			path := filepath.Join(t.TempDir(), "step-usage.json")
			if earlier {
				if _, err := store.q().ExecContext(t.Context(), `UPDATE run_stages SET token_split=?,estimated_cost=3 WHERE run=?`, split, runs[0].ID); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(path, fmt.Appendf(nil, `[{"run_id":%q,"position":0,"step_tokens":1500000,"split":%s,"model":"gemini-4-neon"}]`, runs[0].ID, split), 0o600); err != nil {
				t.Fatal(err)
			}
			var first string
			for start := range 2 {
				if err := store.ImportStepUsage(t.Context(), path); err != nil {
					t.Fatal(err)
				}
				if err := store.PriceStages(t.Context()); err != nil {
					t.Fatal(err)
				}
				stage := onlyStage(t, store, revise)
				got, _ := json.Marshal(stage)
				if start == 0 {
					first = string(got)
				} else if string(got) != first {
					t.Fatalf("a second start changed the step: %s, then %s", first, got)
				}
				agy, omp := stage.Agents[0], stage.Agents[1]
				if agy.Model != "gemini-4-neon" || omp.Model != "openai-codex/gpt-6.3-astra" || omp.Command != "omp-astra.sh" || *stage.EstimatedCost != 3 {
					t.Fatalf("stage = %s", got)
				}
			}
			stats, err := store.Stats(t.Context(), 7, "")
			if err != nil {
				t.Fatal(err)
			}
			total, tokens := 0.0, int64(0)
			for _, row := range stats.Models {
				total, tokens = total+row.Cost+row.EstimatedCost, tokens+row.Tokens
				switch row.Harness {
				case "agy":
					if row.Model != "gemini-4-neon" || row.EstimatedCost != 3 || row.Cost != 0 || row.Tokens != 1_000_000 {
						t.Errorf("agy = %+v", row)
					}
				case "pi":
					if row.Command != "omp-astra.sh" || row.EstimatedCost != 0 || row.Cost != 3 || row.Tokens != 500_000 {
						t.Errorf("omp = %+v", row)
					}
				}
			}
			if len(stats.Models) != 2 || math.Abs(total-6) > 1e-9 || tokens != 1_500_000 {
				t.Fatalf("models = %+v", stats.Models)
			}
		})
	}
}

func TestAgyTakesTheCostliestGeminiModelOfItsSplit(t *testing.T) {
	store := openStore(t)
	mixed := createTicket(t, store, "api:mixed")
	runTo(t, store, mixed, Transition{State: StateDone}, protocol.StageResult{Name: "revise", State: RunSucceeded,
		Tokens: int64Ptr(3_000_000), CostUnknown: true,
		Unpriced: []protocol.TokenUse{{Model: "gemini-4-neon", Input: 100_000}, {Model: "gemini-4-hydrogen", Input: 900_000}, {Model: "gpt-6.3-astra", Input: 2_000_000}},
		Agents:   []protocol.Agent{{Name: "revise", Harness: "agy"}, {Name: "review", Harness: "codex"}}})
	if err := store.PriceStages(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := onlyStage(t, store, mixed); got.Agents[0].Model != "gemini-4-hydrogen" || got.Agents[1].Model != "" {
		t.Fatalf("agents = %+v", got.Agents)
	}
	stats, err := store.Stats(t.Context(), 7, "")
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range stats.Models {
		// The gpt tokens are the unnamed Codex agent's, not Antigravity's.
		if want := map[string]int64{"agy": 1_000_000, "codex": 2_000_000}[row.Harness]; row.Tokens != want {
			t.Errorf("%s has %d tokens, want %d", row.Harness, row.Tokens, want)
		}
	}
	if ompName(protocol.Agent{Name: "review-comp-x", Harness: "pi"}) != "" ||
		ompName(protocol.Agent{Name: "omp-astra", Harness: "pi"}) != "omp-astra" ||
		ompName(protocol.Agent{Name: "review-omp-astra", Harness: "omp"}) != "omp-astra" {
		t.Error("omp- is only a script's name at the start of a word")
	}
}
