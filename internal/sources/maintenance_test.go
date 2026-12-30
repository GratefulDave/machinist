package sources

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/maintenance"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestFleetMaintenanceKeepsDueAutomationAndTrackerAssignment(t *testing.T) {
	for _, kind := range []string{"automation", "tracker"} {
		t.Run(kind, func(t *testing.T) {
			var poll func(context.Context) error
			var list func(*testing.T) []tickets.Ticket
			var makeDue func()
			switch kind {
			case "automation":
				s := newSchedule(t, "0 9 * * *")
				poll, list = s.schedule.Poll, s.tickets
				makeDue = func() { s.now = s.now.Add(time.Hour + time.Second) }
			case "tracker":
				p := newGHPolling(t)
				poll, list = p.poller.Poll, p.tickets
				makeDue = func() {
					p.now = p.now.Add(time.Minute)
					p.fake.addIssue("owner/repo", 2, "Fix bug", "Details here", "Machinist", "Alice", p.now)
				}
			}
			marker := filepath.Join(t.TempDir(), "maintenance")
			fence, err := maintenance.New(marker)
			if err != nil {
				t.Fatal(err)
			}
			ctx := maintenance.WithFence(t.Context(), fence)
			if err := poll(ctx); err != nil {
				t.Fatal(err)
			}
			makeDue()
			if err := os.WriteFile(marker, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := poll(ctx); err != nil {
				t.Fatal(err)
			}
			if got := list(t); len(got) != 0 {
				t.Fatalf("work started during maintenance: %+v", got)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				if err := poll(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if got := list(t); len(got) != 1 {
				t.Fatalf("due work did not resume exactly once: %+v", got)
			}
		})
	}
}
