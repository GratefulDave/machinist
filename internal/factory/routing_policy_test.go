package factory

import (
	"slices"
	"strings"
	"testing"
)

func TestRequiredLabelsAndAgentChoicesInherit(t *testing.T) {
	files := validFactory()
	files["agents/implement-local.md"] = "---\nharness: codex\n---\nImplement the change.\n"
	files["agents/implement-cloud.md"] = "---\nharness: claude\n---\nImplement the change.\n"
	files["presets/roles.yaml"] = `description: Choose a trusted implementation agent.
required_labels: [" CLOUD ", mac]
lock_agents: true
inputs:
  builder:
    agents: [implement-local, implement-cloud]
    default: implement-local
steps:
  - name: implement
    run: machinist agent "$MACHINIST_INPUT_BUILDER"
`
	files["presets/child.yaml"] = `extends: roles
required_labels: [mac, " GUI "]
lock_agents: false
runs_on: []
inputs:
  builder:
    description: Select a builder.
`
	f, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}
	p := f.Presets["child"]
	if !slices.Equal(p.RequiredLabels, []string{"cloud", "gui", "mac"}) {
		t.Fatalf("inherited labels = %v", p.RequiredLabels)
	}
	if err := p.ValidateOverride("pi", ""); err == nil {
		t.Fatal("descendant disabled its parent's agent lock")
	}
	defaults, err := p.ResolveVars(nil)
	if err != nil || defaults["builder"] != "implement-local" {
		t.Fatalf("default builder = %v, %v", defaults, err)
	}
	selected, err := p.ResolveVars(map[string]string{"builder": "implement-cloud"})
	if err != nil || selected["builder"] != "implement-cloud" {
		t.Fatalf("selected builder = %v, %v", selected, err)
	}
	for _, choice := range []string{"", "--model", "/bin/sh", "implement-other", "implement-local; echo bypass"} {
		if _, err := p.ResolveVars(map[string]string{"builder": choice}); err == nil {
			t.Fatalf("accepted invalid builder %q", choice)
		}
	}
	files["presets/child.yaml"] = "extends: roles\ninputs:\n  builder:\n    agents: [implement-cloud]\n"
	if _, err := Load(writeFiles(t, files)); err == nil || !strings.Contains(err.Error(), "builder default") {
		t.Fatalf("narrowing agent choices must not invalidate the inherited default silently: %v", err)
	}
}

func TestRouteTargetsAllowOnlyCommandTriageAndRunnableTargets(t *testing.T) {
	const description = "description: Classify before execution.\n"
	const router = description + "route_targets: [standard]\n"
	const triage = "steps:\n  - name: triage\n    run: classify.sh\n"
	const target = "description: Execute the request.\nsteps:\n  - name: run\n    run: execute.sh\n"
	for _, tc := range []struct{ name, auto, standard, want string }{
		{"valid", router + triage, target + "inputs:\n  dry_run:\n    default: 'true'\n", ""},
		{"existing pipeline with unsupported tier name", description + "route_targets: [small]\n" + triage, target, `triage: route_targets: unsupported tier "small"; use simple, standard, complex, or critical`},
		{"required inputs", router + triage, target + "inputs:\n  task: {}\n", "requires inputs: task"},
		{"input on router", router + triage + "inputs:\n  task: {}\n", target, "without extends, inputs"},
		{"trigger on router", router + "steps:\n  - name: triage\n    trigger: standard\n", target, "single command step"},
		{"override on step", router + triage + "    model: another-model\n", target, "single command step"},
		{"merge trigger on router", router + triage + "on_merge: standard\n", target, "on_merge"},
		{"reserved source input", router + triage, target + "inputs:\n  source_url: {}\n", "source_url\" is reserved"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			files := validFactory()
			files["presets/triage.yaml"], files["presets/standard.yaml"] = tc.auto, tc.standard
			files["presets/small.yaml"] = target
			f, err := Load(writeFiles(t, files))
			if tc.want != "" {
				if err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("Load error = %v, want %q", err, tc.want)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := f.Presets["triage"].RouteTargets; !slices.Equal(got, []string{"standard"}) {
				t.Fatalf("RouteTargets = %v", got)
			}
		})
	}
}
