package controlplane

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/engine"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

type pull = engine.PullRequest

type textPull struct {
	pull
	body string
}

func (p textPull) Body(context.Context) (string, error) { return p.body, nil }

// Send back must put the person's words in front of the agent that runs next.
func TestRerunCommentReachesTheNextPrompt(t *testing.T) {
	f := newFixture(t)
	ticket := f.assign(t, "send-back")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run == nil {
		t.Fatalf("run = %+v, err = %v", run, err)
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/complete", f.token, protocol.Completion{State: tickets.RunFailed, Error: "no"}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", resp.StatusCode, body)
	}
	path := "/api/v1/tickets/" + ticket.ID
	if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, map[string]string{"comment": "Staff mark the end, in admin."}); resp.StatusCode != http.StatusOK {
		t.Fatalf("rerun = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || next == nil {
		t.Fatalf("next = %+v, err = %v", next, err)
	}
	if !strings.Contains(next.Prompt, "Staff mark the end, in admin.") {
		t.Fatalf("prompt lacks the comment:\n%s", next.Prompt)
	}
	// A job with no pull request has no text to read.
	f.server.engine.PullRequests = func(tickets.Ticket, int) engine.PullRequest { return textPull{body: "## Summary"} }
	if resp, body := f.call(t, http.MethodGet, path+"/pr-text", f.token, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("pr-text = %d: %s", resp.StatusCode, body)
	}
}
