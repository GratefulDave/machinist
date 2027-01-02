package factory

import (
	"slices"
	"strings"
	"testing"
)

func TestLoadReadsMaxTokens(t *testing.T) {
	files := map[string]string{
		"presets/base.yaml": `description: Budgeted.
max_tokens: 1000
steps:
  - name: checkout
    run: "true"
  - name: work
    run: "true"
    max_tokens: 500
  - name: check
    run: "true"
`,
		// A pipeline value replaces the base's default, a step value its own.
		"presets/child.yaml": "extends: base\nmax_tokens: 2000\nsteps:\n  - name: check\n    max_tokens: 300\n  - name: checkout\n    run: \"false\"\n    max_tokens: 100\n",
		"presets/plain.yaml": "description: No budget.\nsteps:\n  - name: only\n    run: \"true\"\n",
	}
	loaded, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]int64{"base": {1000, 500, 1000}, "child": {100, 500, 300}, "plain": {0}} {
		var got []int64
		for _, step := range loaded.Presets[name].Steps {
			got = append(got, step.MaxTokens)
		}
		if !slices.Equal(got, want) {
			t.Errorf("%s: max_tokens = %v, want %v", name, got, want)
		}
	}

	for body, want := range map[string]string{
		"max_tokens: -1\nsteps:\n  - name: only\n    run: \"true\"\n":                                                                                 "max_tokens must be a positive number",
		"steps:\n  - name: only\n    run: \"true\"\n    max_tokens: -1\n":                                                                             "max_tokens must be a positive number",
		"steps:\n  - name: one\n    run: \"true\"\n  - name: ok\n    gate:\n      message: ok\n    max_tokens: 5\n  - name: two\n    run: \"true\"\n": "gate steps cannot set max_tokens",
		"steps:\n  - name: revise\n    run: \"true\"\n    revision_gate: true\n    max_tokens: 5\n":                                                   "max_tokens is not supported on a revision_gate step",
		"max_tokens: 5\nsteps:\n  - name: revise\n    run: \"true\"\n    revision_gate: true\n":                                                       "max_tokens is not supported on a revision_gate step",
		"steps:\n  - name: go\n    trigger:\n      pipeline: other\n    max_tokens: 5\n":                                                              "trigger steps cannot set max_tokens",
	} {
		_, err := Load(writeFiles(t, map[string]string{"presets/bad.yaml": "description: Bad.\n" + body}))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("error = %v, want %q for %q", err, want, body)
		}
	}
}

// A cloud agent under a budget is refused before any step of its job can run.
func TestLoadRejectsMaxTokensOnACloudAgent(t *testing.T) {
	load := func(step string) error {
		_, err := Load(writeFiles(t, map[string]string{
			"agents/cloud.md":   "---\nharness: claude\ncommand: claude-cloud-stage.sh\n---\nWork.\n",
			"agents/local.md":   "---\nharness: claude\n---\nWork.\n",
			"scripts/wrap.sh":   "#!/bin/sh\nmachinist agent cloud\n",
			"presets/base.yaml": "description: Budgeted.\nsteps:\n  - name: plan\n    run: machinist agent cloud\n  - name: work\n" + step,
		}))
		return err
	}
	for _, step := range []string{
		"    agent: cloud\n    max_tokens: 5\n",
		"    run: guard.sh machinist agent local machinist agent cloud\n    max_tokens: 5\n",
		// A script of the factory names the agent.
		"    run: wrap.sh\n    max_tokens: 5\n",
	} {
		if err := load(step); err == nil || !strings.Contains(err.Error(), "base: step work: agent cloud: max_tokens is not supported on Claude Cloud") {
			t.Errorf("error = %v for %q", err, step)
		}
	}
	for _, step := range []string{
		"    agent: local\n    max_tokens: 5\n",
		"    agent: cloud\n",
		// Another harness drops the agent's command.
		"    agent: cloud\n    harness: codex\n    max_tokens: 5\n",
	} {
		if err := load(step); err != nil {
			t.Errorf("error = %v for %q", err, step)
		}
	}
}
