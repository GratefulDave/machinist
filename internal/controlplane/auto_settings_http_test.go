package controlplane

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/tickets"
)

func loadAutoHTTPFixture(t *testing.T) (*fixture, *bytes.Buffer) {
	t.Helper()
	f := newFixture(t)
	var logBuf bytes.Buffer
	f.server.auditLog = newAuditLogger(&logBuf)

	dir := t.TempDir()
	files := map[string]string{
		"agents/classify.md":                "---\nharness: pi\ncommand: classify-omp.sh\n---\nClassify.\n",
		"agents/test-author-helium.md":      "---\nharness: agy\nmodel: gemini-helium-high\n---\nTests.\n",
		"agents/implement-claude-sonnet.md": "---\nharness: claude\nmodel: sonnet\ncommand: claude-cloud-stage.sh\n---\nBuild.\n",
		"agents/review-omp-sol.md":          "---\nharness: pi\ncommand: omp-sol.sh\n---\nReview.\n",
		"scripts/classify.sh":               "#!/bin/sh\nexec machinist agent classify\n",
		"scripts/claude-cloud-stage.sh":     "#!/bin/sh\nexec \"$MACHINIST_CLOUD_LAUNCHER\" --machinist \"$@\"\n",
		"scripts/omp-sol.sh":                "#!/bin/sh\nexec omp --profile openai-sol \"$@\"\n",
		"presets/default.yaml":              "description: Default\nsteps:\n  - name: work\n    run: echo ok\n",
		"presets/auto.yaml":                 "description: Auto\nroute_targets: [standard]\nruns_on: [omp-luna]\nrequired_labels: [omp-luna]\nsteps:\n  - name: triage\n    run: classify.sh\n",
		"presets/standard.yaml":             "description: Standard\nrequired_labels: [claude-cloud, omp-sol, helium-high]\nlock_agents: true\nsteps:\n  - name: tests-first\n    run: machinist agent test-author-helium\n  - name: implement\n    run: machinist agent implement-claude-sonnet\n  - name: review\n    run: machinist agent review-omp-sol\n",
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
	f.server.factory = loaded
	return f, &logBuf
}

func TestAutoSettingsHTTPReadWriteResetAndRBAC(t *testing.T) {
	f, auditBuf := loadAutoHTTPFixture(t)
	ctx := t.Context()

	readTok, err := f.store.CreateScopedToken(ctx, "reader", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runTok, err := f.store.CreateScopedToken(ctx, "runner-op", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	runnerTok, err := f.store.CreateToken(ctx, "r1", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}

	// Unauthenticated -> 401
	res, _ := f.call(t, http.MethodGet, "/api/v1/settings/auto", "", nil)
	if res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauth GET = %d, want 401", res.StatusCode)
	}
	// Runner token -> 403
	res, _ = f.call(t, http.MethodGet, "/api/v1/settings/auto", runnerTok, nil)
	if res.StatusCode != http.StatusForbidden {
		t.Fatalf("runner GET = %d, want 403", res.StatusCode)
	}
	// Read-scoped token can GET
	res, body := f.call(t, http.MethodGet, "/api/v1/settings/auto", readTok, nil)
	view := decodeAs[AutoSettingsView](t, res.StatusCode, http.StatusOK, body)
	if !view.Enabled || view.Router != "auto" || len(view.Modes) != 2 || len(view.Options.Harnesses) != 6 {
		t.Fatalf("GET view = %+v", view)
	}
	for _, wantModel := range []string{"openai-codex/gpt-6.3-astra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6-luna"} {
		found := false
		for _, m := range view.Options.Models["omp"] {
			if m == wantModel {
				found = true
				break
			}
		}
		if !found {
			t.Fatalf("GET view omp models missing %q: %v", wantModel, view.Options.Models["omp"])
		}
	}
	// Non-admin tokens cannot PUT or DELETE
	for name, tok := range map[string]string{"read": readTok, "run": runTok, "runner": runnerTok} {
		if r, _ := f.call(t, http.MethodPut, "/api/v1/settings/auto", tok, map[string]any{"overrides": []any{}}); r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s PUT = %d, want 403", name, r.StatusCode)
		}
		if r, _ := f.call(t, http.MethodDelete, "/api/v1/settings/auto", tok, nil); r.StatusCode != http.StatusForbidden {
			t.Fatalf("%s DELETE = %d, want 403", name, r.StatusCode)
		}
	}

	// Validation errors -> 400
	for name, payload := range map[string]any{
		"unknown mode":     map[string]any{"overrides": []map[string]string{{"mode": "nope", "stage": "implement", "harness": "claude"}}},
		"unknown stage":    map[string]any{"overrides": []map[string]string{{"mode": "standard", "stage": "nope", "harness": "claude"}}},
		"invalid effort":   map[string]any{"overrides": []map[string]string{{"mode": "standard", "stage": "implement", "harness": "claude", "effort": "ultra"}}},
		"vm on non-claude": map[string]any{"overrides": []map[string]string{{"mode": "standard", "stage": "implement", "harness": "codex", "transport": "vm"}}},
		"flag-like model":  map[string]any{"overrides": []map[string]string{{"mode": "standard", "stage": "implement", "harness": "claude", "model": "--bad"}}},
	} {
		r, b := f.call(t, http.MethodPut, "/api/v1/settings/auto", f.token, payload)
		if r.StatusCode != http.StatusBadRequest {
			t.Fatalf("%s: status = %d, body = %s", name, r.StatusCode, b)
		}
	}

	// Valid PUT with same-provider (builder=claude local opus, reviewer=claude vm haiku) -> 200 with non-blocking warning!
	res, body = f.call(t, http.MethodPut, "/api/v1/settings/auto", f.token, map[string]any{
		"overrides": []map[string]string{
			{"mode": "standard", "stage": "implement", "harness": "claude", "transport": "local", "model": "opus", "effort": "high"},
			{"mode": "standard", "stage": "review", "harness": "claude", "transport": "vm", "model": "haiku", "effort": "low"},
		},
	})
	saved := decodeAs[AutoSettingsView](t, res.StatusCode, http.StatusOK, body)
	if len(saved.Warnings) != 1 || saved.Warnings[0].Provider != "anthropic" {
		t.Fatalf("expected non-blocking anthropic warning, got %+v", saved.Warnings)
	}
	if !strings.Contains(auditBuf.String(), "settings.auto.updated") {
		t.Fatalf("expected audit log entry, got %s", auditBuf.String())
	}
	std := saved.Modes[1]
	if !std.Overridden || std.Stages[1].Transport != "local" || std.Stages[1].Model != "opus" || std.Stages[1].Effort != "high" {
		t.Fatalf("saved standard mode = %+v", std)
	}

	// Reset single mode
	res, body = f.call(t, http.MethodDelete, "/api/v1/settings/auto?mode=standard", f.token, nil)
	resetView := decodeAs[AutoSettingsView](t, res.StatusCode, http.StatusOK, body)
	if resetView.Modes[1].Overridden || len(resetView.Warnings) != 0 {
		t.Fatalf("expected standard reset, got %+v", resetView.Modes[1])
	}
	if !strings.Contains(auditBuf.String(), "settings.auto.reset") {
		t.Fatalf("expected reset audit log, got %s", auditBuf.String())
	}
}

func TestCuratedAutoModelsLatestOnly(t *testing.T) {
	models := curatedAutoModels()
	wantPresent := map[string][]string{
		"claude": {"haiku", "sonnet", "opus", "fable"},
		"agy":    {"gemini-helium-high", "gemini-4-neon-high", "gemini-4-hydrogen-high"},
		"omp":    {"openai-codex/gpt-6-luna", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.3-astra", "xai/grok-4.7", "dsh/dsh-harness"},
		"codex":  {"gpt-6-luna", "gpt-6.1-terra", "gpt-6.2-sol", "gpt-6.3-astra"},
		"pi":     {"openai-codex/gpt-6-luna", "openai-codex/gpt-6.1-terra", "openai-codex/gpt-6.2-sol", "openai-codex/gpt-6.3-astra", "xai/grok-4.7"},
	}
	for harnessName, wants := range wantPresent {
		got := models[harnessName]
		for _, w := range wants {
			if !strings.Contains(strings.Join(got, ","), w) {
				t.Fatalf("curatedAutoModels[%q] missing %q: %v", harnessName, w, got)
			}
		}
	}
	retired := []string{"gpt-5", "gpt-6-sol", "gpt-6-astra", "gpt-6-terra", "claude-sonnet-4-5"}
	for harnessName, list := range models {
		for _, m := range list {
			for _, bad := range retired {
				if strings.Contains(m, bad) {
					t.Fatalf("curatedAutoModels[%q] contains retired model %q (matched %q)", harnessName, m, bad)
				}
			}
		}
	}
}
