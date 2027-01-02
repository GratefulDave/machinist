package factory

import (
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/harness"
)

func autoTestFactory(t *testing.T) *Factory {
	t.Helper()
	files := map[string]string{
		"agents/classify.md":                "---\nharness: pi\ncommand: classify-omp.sh\n---\nClassify the request.\n",
		"agents/test-author-helium.md":      "---\nharness: agy\nmodel: gemini-helium-high\n---\nWrite failing tests.\n",
		"agents/implement-luna.md":          "---\nharness: pi\ncommand: omp-luna.sh\n---\nImplement.\n",
		"agents/implement-claude-sonnet.md": "---\nharness: claude\nmodel: sonnet\ncommand: claude-cloud-stage.sh\n---\nImplement.\n",
		"agents/review-claude-haiku.md":     "---\nharness: claude\nmodel: haiku\ncommand: claude-cloud-stage.sh\n---\nReview.\n",
		"agents/review-omp-sol.md":          "---\nharness: pi\ncommand: omp-sol.sh\n---\nReview.\n",
		"agents/revise-simple.md":           "---\nharness: pi\ncommand: omp-luna.sh\n---\nRevise.\n",
		"agents/revise-standard.md":         "---\nharness: pi\ncommand: omp-sol.sh\n---\nRevise.\n",
		"scripts/classify.sh":               "#!/bin/sh\nunset MACHINIST_MODEL MACHINIST_HARNESS\nexec machinist agent classify\n",
		"scripts/claude-cloud-stage.sh":     "#!/bin/sh\nexec \"$MACHINIST_CLOUD_LAUNCHER\" --machinist \"$@\"\n",
		"scripts/omp-luna.sh":               "#!/bin/sh\nexec omp --profile openai-luna \"$@\"\n",
		"scripts/omp-sol.sh":                "#!/bin/sh\nexec omp --profile openai-sol \"$@\"\n",
		"scripts/checkout.sh":               "#!/bin/sh\nexit 0\n",
		"scripts/tests-first.sh":            "#!/bin/sh\nexec \"$@\"\n",
		"scripts/tests-first-guard.sh":      "#!/bin/sh\nexec \"$@\"\n",
		"scripts/tests-first.py":            "#!/usr/bin/env python3\n",
		"presets/auto.yaml":                 "description: Auto triage\nroute_targets: [simple, standard]\nruns_on: [omp-luna]\nrequired_labels: [omp-luna]\nsteps:\n  - name: triage\n    run: classify.sh\n",
		"presets/simple.yaml":               "description: Auto simple\nrequired_labels: [omp-luna, helium-high, claude-cloud]\nlock_agents: true\nsteps:\n  - name: checkout\n    run: checkout.sh\n  - name: tests-first\n    run: tests-first.sh machinist agent test-author-helium\n  - name: implement\n    run: tests-first-guard.sh machinist agent implement-luna\n  - name: review\n    run: tests-first.py auto-review machinist agent review-claude-haiku\n  - name: revise\n    revision_gate: true\n    run: tests-first.py auto-revise machinist agent revise-simple machinist agent review-claude-haiku\n",
		"presets/standard.yaml":             "description: Auto standard\nrequired_labels: [claude-cloud, omp-sol, helium-high]\nlock_agents: true\nsteps:\n  - name: checkout\n    run: checkout.sh\n  - name: tests-first\n    run: tests-first.sh machinist agent test-author-helium\n  - name: implement\n    run: tests-first-guard.sh machinist agent implement-claude-sonnet\n  - name: review\n    run: tests-first.py auto-review machinist agent review-omp-sol\n  - name: revise\n    revision_gate: true\n    run: tests-first.py auto-revise machinist agent revise-standard machinist agent review-omp-sol\n",
	}
	f, err := Load(writeFiles(t, files))
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestAutoModesDiscoveryAndWarnings(t *testing.T) {
	f := autoTestFactory(t)
	router, modes := f.AutoModes()
	if router != "auto" || len(modes) != 3 {
		t.Fatalf("router=%q modes=%+v", router, modes)
	}
	if modes[0].Mode != "auto" || modes[0].Kind != "triage" || len(modes[0].Stages) != 1 || modes[0].Stages[0].DefaultHarness != "omp" || modes[0].Stages[0].DefaultModel != "openai-codex/gpt-6-luna" {
		t.Fatalf("triage mode = %+v", modes[0])
	}
	if modes[1].Mode != "simple" || modes[2].Mode != "standard" {
		t.Fatalf("mode order = %q, %q", modes[1].Mode, modes[2].Mode)
	}
	if warnings := AutoProviderWarnings(modes, nil); len(warnings) != 0 {
		t.Fatalf("expected no warnings for distinct providers, got %+v", warnings)
	}

	// Overriding standard/review to claude creates a non-blocking same-provider warning.
	overrides := map[string]AutoStageOverride{
		"standard\x00review": {Mode: "standard", Stage: "review", Harness: "claude", Transport: "vm", Model: "opus"},
	}
	warnings := AutoProviderWarnings(modes, overrides)
	if len(warnings) != 1 || warnings[0].Mode != "standard" || warnings[0].Provider != "anthropic" || !strings.Contains(warnings[0].Message, "Anthropic") {
		t.Fatalf("warnings = %+v", warnings)
	}
}

func TestApplyAutoOverridesIsolationAndLabels(t *testing.T) {
	f := autoTestFactory(t)
	origSimple := f.Presets["simple"]
	origStandard := f.Presets["standard"]

	// No overrides: exact identity.
	eff, files, needs := f.ApplyAutoOverrides(origStandard, nil)
	if !slices.Equal(eff.RequiredLabels, origStandard.RequiredLabels) || len(files) != len(f.Files) || len(needs) != 1 || needs[0] != "agy" {
		t.Fatalf("noop: labels=%v needs=%v", eff.RequiredLabels, needs)
	}

	// Switch standard/implement from Claude VM to Claude Local and simple/tests-first to codex.
	overrides := []AutoStageOverride{
		{Mode: "standard", Stage: "implement", Harness: "claude", Transport: "local", Model: "opus", Effort: "high"},
		{Mode: "simple", Stage: "tests-first", Harness: "codex", Model: "gpt-5-codex", Effort: "medium"},
	}
	stdEff, stdFiles, stdNeeds := f.ApplyAutoOverrides(origStandard, overrides)
	if slices.Contains(stdEff.RequiredLabels, "claude-cloud") {
		t.Fatalf("expected claude-cloud removed when standard switched to local, got %v", stdEff.RequiredLabels)
	}
	if !slices.Contains(stdNeeds, "claude") {
		t.Fatalf("expected claude in needs for local Claude, got %v", stdNeeds)
	}
	// Shared test-author-helium in standard must remain agy (not affected by simple override).
	stdTestAuthor, err := harness.ParseAgent("test-author-helium", stdFiles["agents/test-author-helium.md"])
	if err != nil || stdTestAuthor.Harness != "agy" {
		t.Fatalf("simple override leaked into standard: %+v err=%v", stdTestAuthor, err)
	}
	// standard implement agent markdown updated with transport: local, opus, high.
	stdImpl, err := harness.ParseAgent("implement-claude-sonnet", stdFiles["agents/implement-claude-sonnet.md"])
	if err != nil || stdImpl.Harness != "claude" || stdImpl.Transport != "local" || stdImpl.Model != "opus" || stdImpl.Effort != "high" || stdImpl.Program != "" {
		t.Fatalf("standard implement agent = %+v err=%v", stdImpl, err)
	}
	// Factory itself is untouched.
	if f.Agents["implement-claude-sonnet"].Program != "claude-cloud-stage.sh" {
		t.Fatalf("ApplyAutoOverrides mutated factory agent: %+v", f.Agents["implement-claude-sonnet"])
	}

	// Switch simple/implement (omp-luna) to Claude VM: drops omp-luna, adds claude-cloud.
	vmEff, vmFiles, vmNeeds := f.ApplyAutoOverrides(origSimple, []AutoStageOverride{
		{Mode: "simple", Stage: "implement", Harness: "claude", Transport: "vm", Model: "sonnet", Effort: "max"},
	})
	if !slices.Contains(vmEff.RequiredLabels, "claude-cloud") {
		t.Fatalf("expected claude-cloud in labels, got %v", vmEff.RequiredLabels)
	}
	if slices.Contains(vmNeeds, "claude") {
		t.Fatalf("Claude VM must not require local claude binary in needs: %v", vmNeeds)
	}
	vmImpl, err := harness.ParseAgent("implement-luna", vmFiles["agents/implement-luna.md"])
	if err != nil || !vmImpl.IsClaudeCloud() || vmImpl.Model != "sonnet" || vmImpl.Effort != "max" {
		t.Fatalf("vm impl agent = %+v err=%v", vmImpl, err)
	}
	_ = origSimple
}

func TestApplyAutoOverridesMultiAgentReviseDoesNotLeak(t *testing.T) {
	f := autoTestFactory(t)
	origSimple := f.Presets["simple"]
	eff, files, _ := f.ApplyAutoOverrides(origSimple, []AutoStageOverride{
		{Mode: "simple", Stage: "revise", Harness: "codex", Model: "gpt-5-codex", Effort: "high"},
	})
	var reviseStepIdx int
	for i, s := range eff.Steps {
		if s.Name == "revise" {
			reviseStepIdx = i
			break
		}
	}
	if eff.Steps[reviseStepIdx].Harness != "" {
		t.Fatalf("multi-agent revise step should not set step-level harness override: %+v", eff.Steps[reviseStepIdx])
	}
	reviser, err := harness.ParseAgent("revise-simple", files["agents/revise-simple.md"])
	if err != nil || reviser.Harness != "codex" || reviser.Model != "gpt-5-codex" || reviser.Effort != "high" {
		t.Fatalf("reviser = %+v err=%v", reviser, err)
	}
	reviewer, err := harness.ParseAgent("review-claude-haiku", files["agents/review-claude-haiku.md"])
	if err != nil || reviewer.Harness != "claude" {
		t.Fatalf("reviewer mutated by revise override: %+v err=%v", reviewer, err)
	}
}

func TestApplyAutoOverridesSharedReviewerIsolationAndClearModelWarning(t *testing.T) {
	f := autoTestFactory(t)
	origSimple := f.Presets["simple"]
	eff, files, _ := f.ApplyAutoOverrides(origSimple, []AutoStageOverride{
		{Mode: "simple", Stage: "review", Harness: "codex", Model: "gpt-5-codex", Effort: "high"},
	})
	var reviewStepIdx int
	for i, s := range eff.Steps {
		if s.Name == "review" {
			reviewStepIdx = i
			break
		}
	}
	// review step uses a per-stage alias so revise's shared review-claude-haiku stays untouched.
	if !strings.Contains(eff.Steps[reviewStepIdx].Run, "review-claude-haiku--review") {
		t.Fatalf("expected isolated review alias, got run=%q", eff.Steps[reviewStepIdx].Run)
	}
	aliasAgent, err := harness.ParseAgent("review-claude-haiku--review", files["agents/review-claude-haiku--review.md"])
	if err != nil || aliasAgent.Harness != "codex" || aliasAgent.Model != "gpt-5-codex" {
		t.Fatalf("alias agent = %+v err=%v", aliasAgent, err)
	}
	sharedReviewer, err := harness.ParseAgent("review-claude-haiku", files["agents/review-claude-haiku.md"])
	if err != nil || sharedReviewer.Harness != "claude" {
		t.Fatalf("shared review-claude-haiku mutated: %+v err=%v", sharedReviewer, err)
	}

	// Clearing model to "" on same harness (omp) must not retain default model in AutoProviderWarnings.
	_, modes := f.AutoModes()
	warnings := AutoProviderWarnings(modes, map[string]AutoStageOverride{
		"simple\x00implement": {Mode: "simple", Stage: "implement", Harness: "omp", Model: ""},
	})
	if len(warnings) != 0 {
		t.Fatalf("expected no stale default-model warning, got %+v", warnings)
	}
}
