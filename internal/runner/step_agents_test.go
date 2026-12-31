package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestWatchAgentsRecordsTheRunningStepsAgents(t *testing.T) {
	control := t.TempDir()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log, err := newEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(control, "usage.json"), []byte(`{"agents":[{"name":"review","harness":"pi","model":"m"}]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// The first read happens before the watch can be stopped.
	watchAgents(control, log)()
	if err := log.close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(body), protocol.EventStepAgents) || !strings.Contains(string(body), "review") {
		t.Fatalf("events = %s", body)
	}
}
