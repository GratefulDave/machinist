package controlplane

import (
	"net/http"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestCancelledRerunCommentReachesTheNextPrompt(t *testing.T) {
	f := newFixture(t)
	ticket := f.assign(t, "cancelled-send-back")
	path := "/api/v1/tickets/" + ticket.ID

	if resp, body := f.call(t, http.MethodPost, path+"/cancel", f.token, nil); resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateCancelled {
		t.Fatalf("cancel = %d: %s", resp.StatusCode, body)
	}

	comment := "Keep the existing behavior.\n\nAdd the missing coverage."
	if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, map[string]string{"comment": comment}); resp.StatusCode != http.StatusOK {
		t.Fatalf("rerun = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	next, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || next == nil {
		t.Fatalf("next = %+v, err = %v", next, err)
	}
	if next.TicketID != ticket.ID {
		t.Fatalf("next ticket = %q, want %q", next.TicketID, ticket.ID)
	}
	if !strings.Contains(next.Prompt, comment) {
		t.Fatalf("prompt lacks the multiline comment:\n%s", next.Prompt)
	}
}

func TestCancelledRerunRejectsStaleObservation(t *testing.T) {
	for _, comment := range []string{"", "Do this instead."} {
		t.Run("comment="+comment, func(t *testing.T) {
			f := newFixture(t)
			ticket := f.assign(t, "stale-cancelled-rerun")
			path := "/api/v1/tickets/" + ticket.ID
			if resp, body := f.call(t, http.MethodPost, path+"/cancel", f.token, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("cancel = %d: %s", resp.StatusCode, body)
			}
			request := map[string]string{"observed_cancelled_run_id": "", "comment": comment}
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, request); resp.StatusCode != http.StatusOK {
				t.Fatalf("observed rerun = %d: %s", resp.StatusCode, body)
			}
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
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, request); resp.StatusCode != http.StatusConflict {
				t.Fatalf("stale rerun = %d: %s", resp.StatusCode, body)
			}
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("normal rerun = %d: %s", resp.StatusCode, body)
			}
			if resp, body := f.call(t, http.MethodPost, path+"/cancel", f.token, nil); resp.StatusCode != http.StatusOK {
				t.Fatalf("second cancel = %d: %s", resp.StatusCode, body)
			}
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, request); resp.StatusCode != http.StatusConflict {
				t.Fatalf("stale cancelled attempt = %d: %s", resp.StatusCode, body)
			}
		})
	}
}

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
	if resp, body := f.call(t, http.MethodGet, path+"/pr-text", f.token, nil); resp.StatusCode != http.StatusNotFound {
		t.Fatalf("pr-text = %d: %s", resp.StatusCode, body)
	}
}
