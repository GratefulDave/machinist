package engine

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

type ciRuns struct {
	runs []ghclient.WorkflowRun
	read []int64
}

func (c *ciRuns) CompletedRuns(_ context.Context, _ string, day time.Time) ([]ghclient.WorkflowRun, error) {
	var found []ghclient.WorkflowRun
	for _, run := range c.runs {
		if run.Created.Format(time.DateOnly) == day.Format(time.DateOnly) {
			found = append(found, run)
		}
	}
	return found, nil
}

func (c *ciRuns) RunCost(_ context.Context, _ string, run int64) (int, float64, error) {
	c.read = append(c.read, run)
	return 1, 0.002, nil
}

func TestCheckCIReadsEachAttemptOnce(t *testing.T) {
	store, err := tickets.Open(filepath.Join(t.TempDir(), "tickets.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ticket, _, err := store.CreateTicket(t.Context(), tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "T", Body: "B", Agent: "default", CreatedBy: "alice", SourceKey: "api:ci"})
	if err != nil {
		t.Fatal(err)
	}
	reader := &ciRuns{runs: []ghclient.WorkflowRun{{ID: 1, Attempt: 1, Branch: ticket.Branch(), Created: time.Now().UTC()}}}
	e := &Engine{Options: Options{Store: store, CI: reader}}
	for _, attempt := range []int{1, 1, 2} {
		reader.runs[0].Attempt = attempt
		if err := e.checkCI(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	usd, err := store.TicketCI(t.Context(), ticket)
	if err != nil || len(reader.read) != 2 || usd != 0.002 {
		t.Fatalf("read=%v usd=%v err=%v", reader.read, usd, err)
	}
}
