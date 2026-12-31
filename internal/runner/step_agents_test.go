package runner

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/harness"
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

// A step.agents event carries the whole list, which an older control plane
// needs, and is recorded only when the list changes.
func TestStepAgentEventsCarryTheWholeListWhenItChanges(t *testing.T) {
	control := t.TempDir()
	path := filepath.Join(t.TempDir(), "events.jsonl")
	log, err := newEventLog(path)
	if err != nil {
		t.Fatal(err)
	}
	usagePath := filepath.Join(control, harness.UsageFile)
	harness.RecordAgent(usagePath, protocol.Agent{Name: "first", Harness: "claude"})
	stop := watchAgents(control, log)
	time.Sleep(2 * agentsPoll)
	harness.RecordAgent(usagePath, protocol.Agent{Name: "second", Harness: "claude"})
	time.Sleep(2 * agentsPoll)
	stop()
	if err := log.close(); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(body), protocol.EventStepAgents) != 2 || strings.Count(string(body), "first") != 2 || strings.Count(string(body), "second") != 1 {
		t.Fatalf("events = %s", body)
	}
}
