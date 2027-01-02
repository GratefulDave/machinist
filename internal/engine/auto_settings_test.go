package engine

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func loadAutoSettingsFactory(t *testing.T) *factory.Factory {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"agents/classify.md":                "---\nharness: pi\ncommand: classify-omp.sh\n---\nClassify.\n",
		"agents/implement-claude-sonnet.md": "---\nharness: claude\nmodel: sonnet\ncommand: claude-cloud-stage.sh\n---\nImplement.\n",
		"scripts/classify.sh":               "#!/bin/sh\nunset MACHINIST_MODEL MACHINIST_HARNESS\nexec machinist agent classify\n",
		"scripts/claude-cloud-stage.sh":     "#!/bin/sh\nexec \"$MACHINIST_CLOUD_LAUNCHER\" --machinist \"$@\"\n",
		"presets/auto.yaml":                 "description: Auto\nroute_targets: [standard]\nruns_on: [omp-luna]\nrequired_labels: [omp-luna]\nsteps:\n  - name: triage\n    run: classify.sh\n",
		"presets/standard.yaml":             "description: Standard\nrequired_labels: [claude-cloud]\nlock_agents: true\nsteps:\n  - name: implement\n    run: machinist agent implement-claude-sonnet\n",
	}
	for rel, body := range files {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	loaded, err := factory.Load(dir)
	if err != nil {
		t.Fatal(err)
	}
	return loaded
}

func TestEngineAssignAppliesAutoOverridesAndSurvivesReload(t *testing.T) {
	ctx := t.Context()
	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()

	fac := loadAutoSettingsFactory(t)
	eng := New(Options{Store: store, Factory: fac, RunTimeout: 5 * time.Minute, Handle: "bot"})

	// Save DB overrides: switch standard/implement from Claude VM to Local opus high,
	// and override auto/triage to codex gpt-5-codex medium.
	if err := store.ReplaceAutoStageOverrides(ctx, []tickets.AutoStageOverride{
		{Mode: "auto", Stage: "triage", Harness: "codex", Model: "gpt-5-codex", Effort: "medium"},
		{Mode: "standard", Stage: "implement", Harness: "claude", Transport: "local", Model: "opus", Effort: "high"},
	}, "admin"); err != nil {
		t.Fatal(err)
	}

	// Queue a standard job. A local-only runner (no claude-cloud label, has claude harness) must claim it.
	tk, _, err := store.CreateTicket(ctx, tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "std", Body: "do it", Agent: "standard", CreatedBy: "admin", SourceKey: "std-1"})
	if err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	req, err := eng.Assign(ctx, "local-r", []string{protocol.StepsHarness, "claude"}, nil, true)
	if err != nil {
		t.Fatal(err)
	}
	if req == nil {
		t.Fatal("expected local runner to claim standard job after VM->Local override")
	}
	if req.TicketID != tk.ID {
		t.Fatalf("claimed %s, want %s", req.TicketID, tk.ID)
	}
	if len(req.Steps) != 1 || req.Steps[0].Harness != "claude" || req.Steps[0].Transport != "local" || req.Steps[0].Model != "opus" || req.Steps[0].Effort != "high" {
		t.Fatalf("step = %+v", req.Steps)
	}
	implAgent, err := harness.ParseAgent("implement-claude-sonnet", req.Files["agents/implement-claude-sonnet.md"])
	if err != nil || implAgent.Transport != "local" || implAgent.Model != "opus" || implAgent.Effort != "high" || implAgent.Program != "" {
		t.Fatalf("rendered impl agent = %+v err=%v", implAgent, err)
	}

	// Reload factory: DB overrides must survive reload.
	fac2 := loadAutoSettingsFactory(t)
	eng.Reload(nil, fac2, 5*time.Minute, "bot", false, 0, nil, nil)

	// Queue an auto triage job: classify.md in req.Files must carry codex/gpt-5-codex/medium.
	if _, _, err := store.CreateTicket(ctx, tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "triage", Body: "classify", Agent: "auto", CreatedBy: "admin", SourceKey: "auto-1"}); err != nil {
		t.Fatal(err)
	}
	if err := eng.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	// Runner with omp-luna label alone (no codex) should NOT claim.
	if got, err := eng.Assign(ctx, "wrong-r", []string{protocol.StepsHarness, "omp"}, []string{"omp-luna"}, true); err != nil || got != nil {
		t.Fatalf("expected runner without codex not to claim, got %+v err=%v", got, err)
	}
	req2, err := eng.Assign(ctx, "codex-r", []string{protocol.StepsHarness, "codex"}, nil, true)
	if err != nil || req2 == nil {
		t.Fatalf("expected codex runner to claim overridden auto job, got %+v err=%v", req2, err)
	}
	clsAgent, err := harness.ParseAgent("classify", req2.Files["agents/classify.md"])
	if err != nil || clsAgent.Harness != "codex" || clsAgent.Model != "gpt-5-codex" || clsAgent.Effort != "medium" {
		t.Fatalf("rendered classify agent = %+v err=%v", clsAgent, err)
	}
	// Ensure factory file on disk was not mutated.
	if orig := fac2.Agents["classify"]; orig.Harness != "pi" {
		t.Fatalf("factory agent mutated: %+v", orig)
	}
	if !slices.Contains(fac2.Presets["standard"].RequiredLabels, "claude-cloud") {
		t.Fatalf("factory preset mutated: %v", fac2.Presets["standard"].RequiredLabels)
	}
}
