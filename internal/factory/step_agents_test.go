package factory

import (
	"slices"
	"testing"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

func TestStepAgentsResolvesNamesPassedToScripts(t *testing.T) {
	factory := &Factory{
		Agents: map[string]harness.Agent{
			"build":        {Name: "build", Harness: "claude"},
			"other":        {Name: "other", Harness: "codex"},
			"revise":       {Name: "revise", Harness: "agy"},
			"review-astra": {Name: "review-astra", Harness: "pi", Program: "omp-astra.sh"},
		},
		Files: map[string]string{
			"scripts/hc-wrap.sh":     "step=\"$1\"; shift\nexec \"$@\"\n",
			"scripts/review-with.sh": "agent=\"$1\"\nmachinist agent \"$agent\"\n",
			"scripts/revise-with.sh": "revise_agent=\"$1\"\nreview_agent=\"$2\"\nmachinist agent \"$revise_agent\"\nmachinist agent \"$review_agent\"\n",
			"scripts/checkout.sh":    "git clone\n",
		},
	}
	for _, test := range []struct {
		run    string
		inputs map[string]string
		agents []string
		shell  string
	}{
		{run: "hc-wrap.sh review review-with.sh review-astra", agents: []string{"review-astra"}, shell: "review-with.sh"},
		{run: "hc-wrap.sh revise revise-with.sh revise review-astra", agents: []string{"revise", "review-astra"}, shell: "revise-with.sh"},
		{run: `hc-wrap.sh implement sh -ec 'machinist agent "${MACHINIST_INPUT_BUILDER:-build}"'`, agents: []string{"build"}, shell: "hc-wrap.sh"},
		{run: `hc-wrap.sh implement sh -ec 'machinist agent "${MACHINIST_INPUT_BUILDER:-build}"'`, inputs: map[string]string{"builder": "other"}, agents: []string{"other"}, shell: "hc-wrap.sh"},
		{run: `sh -ec 'review-with.sh "${MACHINIST_REVIEWER:-review-astra}"'`, agents: []string{"review-astra"}, shell: "review-with.sh"},
		{run: `hc-wrap.sh revise sh -ec 'revise-with.sh "${REVISER:-revise}" "${REVIEWER:-review-astra}"'`, agents: []string{"revise", "review-astra"}, shell: "revise-with.sh"},
		{run: "checkout.sh", shell: "checkout.sh"},
		{run: "set -e\nmachinist merge --without-review --require-gate", shell: "machinist merge"},
	} {
		step := runner.Step{Run: test.run}
		var names []string
		for _, agent := range factory.StepAgents(step, test.inputs) {
			names = append(names, agent.Name)
		}
		if !slices.Equal(names, test.agents) {
			t.Errorf("%q agents = %q, want %q", test.run, names, test.agents)
		}
		if got := factory.StepShell(step); got != test.shell {
			t.Errorf("%q shell = %q, want %q", test.run, got, test.shell)
		}
	}
	want := protocol.Agent{Name: "review-astra", Harness: "pi", Command: "omp-astra.sh"}
	if got := factory.StepAgents(runner.Step{Run: "review-with.sh review-astra"}); len(got) != 1 || got[0] != want {
		t.Fatalf("agents = %+v", got)
	}
}
