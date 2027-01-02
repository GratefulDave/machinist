package controlplane

import (
	"slices"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestABudgetedJobSaysItWaitsForARunnerThatEnforcesMaxTokens(t *testing.T) {
	loaded := &factory.Factory{Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "true", MaxTokens: 100}}}}}
	old := tickets.Runner{Harnesses: []string{protocol.StepsHarness}}
	current := tickets.Runner{Harnesses: []string{protocol.StepsHarness, protocol.MaxTokensCapability}}
	if missing, _ := waitingForFrom(loaded, []tickets.Runner{old}, "default", "", "", nil, protocol.StepsHarness); !slices.Equal(missing, []string{protocol.MaxTokensCapability}) {
		t.Fatalf("missing = %v", missing)
	}
	for name, online := range map[string][]tickets.Runner{"capable": {old, current}, "none online": nil} {
		if missing, labels := waitingForFrom(loaded, online, "default", "", "", nil, protocol.StepsHarness); missing != nil || labels != nil {
			t.Fatalf("%s: missing = %v %v", name, missing, labels)
		}
	}
}
