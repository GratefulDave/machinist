package tickets

import (
	"os"
	"strings"
	"testing"
)

func TestAutoStageOverridesCRUD(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()

	got, err := store.AutoStageOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 0 {
		t.Fatalf("expected empty overrides, got %+v", got)
	}

	initial := []AutoStageOverride{
		{Mode: "auto", Stage: "triage", Harness: "claude", Transport: "local", Model: "haiku", Effort: "low"},
		{Mode: "standard", Stage: "implement", Harness: "claude", Transport: "local", Model: "sonnet", Effort: "high"},
		{Mode: "simple", Stage: "review", Harness: "omp", Model: "openai-codex/gpt-6-luna", Effort: "medium"},
	}
	if err := store.ReplaceAutoStageOverrides(ctx, initial, "alice"); err != nil {
		t.Fatal(err)
	}
	got, err = store.AutoStageOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("got %d overrides, want 3: %+v", len(got), got)
	}
	if got[0].Mode != "auto" || got[0].Stage != "triage" || got[0].UpdatedBy != "alice" || got[0].UpdatedAt.IsZero() {
		t.Fatalf("unexpected row[0]: %+v", got[0])
	}

	modeRows, err := store.AutoModeOverrides(ctx, "standard")
	if err != nil {
		t.Fatal(err)
	}
	if len(modeRows) != 1 || modeRows[0].Model != "sonnet" || modeRows[0].Effort != "high" || modeRows[0].Transport != "local" {
		t.Fatalf("standard rows = %+v", modeRows)
	}

	// Replace a single mode without affecting other modes.
	if err := store.ReplaceAutoModeOverrides(ctx, "standard", []AutoStageOverride{
		{Mode: "standard", Stage: "implement", Harness: "claude", Transport: "vm", Model: "opus", Effort: "max"},
	}, "bob"); err != nil {
		t.Fatal(err)
	}
	got, err = store.AutoStageOverrides(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 3 {
		t.Fatalf("after ReplaceAutoModeOverrides got %d rows: %+v", len(got), got)
	}
	std, err := store.AutoModeOverrides(ctx, "standard")
	if err != nil || len(std) != 1 || std[0].Transport != "vm" || std[0].Model != "opus" || std[0].Effort != "max" || std[0].UpdatedBy != "bob" {
		t.Fatalf("updated standard = %+v, err=%v", std, err)
	}

	// Reset one mode.
	if err := store.ResetAutoStageOverrides(ctx, "standard"); err != nil {
		t.Fatal(err)
	}
	std, err = store.AutoModeOverrides(ctx, "standard")
	if err != nil || len(std) != 0 {
		t.Fatalf("expected standard empty after reset, got %+v, err=%v", std, err)
	}
	got, err = store.AutoStageOverrides(ctx)
	if err != nil || len(got) != 2 {
		t.Fatalf("expected 2 remaining rows, got %+v, err=%v", got, err)
	}

	// Reset all modes.
	if err := store.ResetAutoStageOverrides(ctx, ""); err != nil {
		t.Fatal(err)
	}
	got, err = store.AutoStageOverrides(ctx)
	if err != nil || len(got) != 0 {
		t.Fatalf("expected empty after reset all, got %+v, err=%v", got, err)
	}
}

func TestAutoStageOverridesSchemaParity(t *testing.T) {
	if !strings.Contains(schema, "CREATE TABLE IF NOT EXISTS auto_mode_overrides") {
		t.Fatal("SQLite schema missing auto_mode_overrides table")
	}
	var foundPG bool
	for _, m := range postgresMigrations {
		if m.version == 24 && len(m.statements) > 0 && strings.Contains(m.statements[0], "CREATE TABLE IF NOT EXISTS auto_mode_overrides") {
			foundPG = true
			for _, col := range []string{"mode TEXT NOT NULL", "stage TEXT NOT NULL", "harness TEXT NOT NULL", "transport TEXT NOT NULL", "model TEXT NOT NULL", "effort TEXT NOT NULL", "updated_by TEXT NOT NULL", "updated_at TEXT NOT NULL", "PRIMARY KEY(mode, stage)"} {
				if !strings.Contains(m.statements[0], col) {
					t.Errorf("postgres migration v24 missing %q", col)
				}
			}
		}
	}
	if !foundPG {
		t.Fatal("postgres migrations missing v24 auto_mode_overrides")
	}
}

func TestPostgresAutoStageOverridesCRUD(t *testing.T) {
	pgURL := strings.TrimSpace(os.Getenv("TEST_POSTGRES_URL"))
	if pgURL == "" {
		t.Skip("TEST_POSTGRES_URL not set")
	}
	store := openPostgresTestStore(t, pgURL)
	ctx := t.Context()

	if err := store.ReplaceAutoStageOverrides(ctx, []AutoStageOverride{
		{Mode: "standard", Stage: "implement", Harness: "claude", Transport: "vm", Model: "sonnet", Effort: "high"},
	}, "admin"); err != nil {
		t.Fatal(err)
	}
	rows, err := store.AutoStageOverrides(ctx)
	if err != nil || len(rows) != 1 || rows[0].Effort != "high" || rows[0].Transport != "vm" {
		t.Fatalf("postgres rows = %+v, err=%v", rows, err)
	}
	if err := store.ResetAutoStageOverrides(ctx, "standard"); err != nil {
		t.Fatal(err)
	}
	rows, err = store.AutoStageOverrides(ctx)
	if err != nil || len(rows) != 0 {
		t.Fatalf("expected empty after reset, got %+v, err=%v", rows, err)
	}
}
