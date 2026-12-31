package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A running step names the agent it runs, its command and the model the agent
// reported, before the step ends.
func TestARunningStepNamesItsAgentAndModel(t *testing.T) {
	release := filepath.Join(t.TempDir(), "release")
	s := startWith(t, options{factory: func(t *testing.T, directory string) {
		program := filepath.Join(directory, "omp-astra.sh")
		writeFile(t, program, fmt.Sprintf(`#!/bin/sh
echo '{"type":"message_start","message":{"role":"assistant","content":[],"provider":"openai-codex","model":"gpt-test"}}'
while [ ! -f %q ]; do sleep 0.05; done
`, release), 0o700)
		writeFile(t, filepath.Join(directory, "agents", "review-astra.md"), fmt.Sprintf("---\nharness: pi\ncommand: %q\n---\nReview.\n", program), 0o600)
		writeFile(t, filepath.Join(directory, "scripts", "review-with.sh"), "#!/bin/sh\nmachinist agent \"$1\"\n", 0o700)
		setPipeline(t, directory, "ship", "description: Test.\nsteps:\n  - name: review\n    run: review-with.sh review-astra\n")
	}})
	ticket, created, err := s.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Add a thing", Body: "THE REQUEST", Agent: "ship", CreatedBy: "alice", SourceKey: "api:1"})
	if err != nil || !created {
		t.Fatalf("created = %v, err = %v", created, err)
	}
	eventually(t, "the running step to name its model", func() bool {
		runs, err := s.store.Runs(t.Context(), ticket.ID)
		if err != nil || len(runs) != 1 {
			return false
		}
		page, err := s.store.RunEvents(t.Context(), runs[0].ID, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, event := range page.Events {
			text := string(event)
			if strings.Contains(text, protocol.EventStepAgents) && strings.Contains(text, "openai-codex/gpt-test") {
				return true
			}
		}
		return false
	})
	if err := os.WriteFile(release, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	s.waitForState(t, ticket.ID, tickets.StateDone)
	runs, err := s.store.Runs(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	agents := runs[0].Stages[0].Agents
	if len(agents) != 1 || agents[0].Model != "openai-codex/gpt-test" || agents[0].ModelSource != protocol.ModelReported || !strings.HasSuffix(agents[0].Command, "omp-astra.sh") {
		t.Fatalf("agents = %+v", agents)
	}
}
