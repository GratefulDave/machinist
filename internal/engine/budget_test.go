package engine

import (
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

// A runner from before max_tokens would ignore it, so only one that says it
// enforces the budget gets the job, whether or not it probed its harnesses.
func TestAssignKeepsABudgetedJobFromARunnerThatCannotEnforceIt(t *testing.T) {
	e := newEngine(t)
	preset := testPreset()
	preset.Steps[1].MaxTokens = 100
	e.Factory.Presets["default"] = preset
	newTicket(t, e, "manual")
	if err := e.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, probed := range []bool{false, true} {
		if request, err := e.Assign(t.Context(), "old", []string{protocol.StepsHarness}, nil, probed); err != nil || request != nil {
			t.Fatalf("probed %v: an old runner got %v, %v", probed, request, err)
		}
	}
	request, err := e.Assign(t.Context(), "new", []string{protocol.StepsHarness, protocol.MaxTokensCapability}, nil, false)
	if err != nil || request == nil || request.Steps[1].MaxTokens != 100 {
		t.Fatalf("request = %+v, %v", request, err)
	}
}
