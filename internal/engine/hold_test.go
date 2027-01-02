package engine

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// NoHold is a pull request nobody holds.
type NoHold struct{}

func (NoHold) CheckHold(context.Context) error       { return nil }
func (NoHold) RemoveHold(context.Context) error      { return nil }
func (NoHold) MarkReady(context.Context) error       { return nil }
func (NoHold) Body(context.Context) (string, error)  { return "", nil }
func (NoHold) SetBody(context.Context, string) error { return nil }

func (NoHold) DefaultBranch(context.Context) (string, error) { return "main", nil }

func (NoHold) NotConflictFix(context.Context, ship.PullRequest, string) (string, error) {
	return "the branch has commits pushed after the review", nil
}
func (NoHold) BrokenBase(context.Context, ship.PullRequest, string) (string, error) { return "", nil }

type recordingHoldPull struct {
	fakePull
	order       []string
	holdErr     error
	removeErr   error
	markReady   int
	markReadyErr error
	removed     int
}

func (p *recordingHoldPull) CheckHold(context.Context) error { return p.holdErr }
func (p *recordingHoldPull) MarkReady(context.Context) error {
	p.markReady++
	p.order = append(p.order, "mark_ready")
	if p.markReadyErr != nil {
		return p.markReadyErr
	}
	p.pr.IsDraft = false
	return nil
}
func (p *recordingHoldPull) RemoveHold(context.Context) error {
	p.removed++
	p.order = append(p.order, "remove_hold")
	return p.removeErr
}

func TestApproveMergeDraftBehavior(t *testing.T) {
	heldShip := &protocol.Ship{Verdict: "human_decision_needed", Hold: "critical risk", Head: "sha1", Base: "main"}
	setup := func(t *testing.T, draft bool, checks []ship.Check, holdErr error) (*Engine, *recordingHoldPull, tickets.Ticket) {
		t.Helper()
		e, _, ticket := handedOver(t, true, heldShip)
		pull := &recordingHoldPull{
			fakePull: fakePull{
				pr:     ship.PullRequest{Number: 7, State: "OPEN", HeadRefOid: "sha1", BaseRefName: "main", IsDraft: draft},
				checks: checks,
			},
			holdErr: holdErr,
		}
		e.PullRequests = func(tickets.Ticket, int) PullRequest { return pull }
		return e, pull, ticket
	}
	unqueued := []ship.Check{{Name: "classify", Bucket: "pass"}, {Name: "test", Bucket: "pass"}}
	queued := []ship.Check{{Name: "test", Bucket: "pass"}}

	t.Run("unqueued draft calls MarkReady then RemoveHold", func(t *testing.T) {
		e, pull, ticket := setup(t, true, unqueued, &ship.OnHoldError{Reason: `the pull request has the label "hold"`})
		got, err := e.ApproveMerge(t.Context(), ticket.ID, "alice", "sha1", `held: critical risk; the pull request has the label "hold"`)
		if err != nil {
			t.Fatal(err)
		}
		if pull.markReady != 1 || pull.removed != 1 || strings.Join(pull.order, ",") != "mark_ready,remove_hold" {
			t.Fatalf("order=%v markReady=%d removed=%d", pull.order, pull.markReady, pull.removed)
		}
		if got.MergeHold.Approval == nil || got.MergeHold.Approval.By != "alice" || got.Shipping == "" {
			t.Fatalf("ticket = %+v", got)
		}
	})

	t.Run("queued draft skips MarkReady", func(t *testing.T) {
		e, pull, ticket := setup(t, true, queued, nil)
		if _, err := e.ApproveMerge(t.Context(), ticket.ID, "alice", "sha1", "held: critical risk"); err != nil {
			t.Fatal(err)
		}
		if pull.markReady != 0 {
			t.Fatalf("markReady = %d, want 0 for queued draft", pull.markReady)
		}
	})

	t.Run("head mismatch rejects before MarkReady", func(t *testing.T) {
		e, pull, ticket := setup(t, true, unqueued, nil)
		if _, err := e.ApproveMerge(t.Context(), ticket.ID, "alice", "stale-sha", "held: critical risk"); !errors.Is(err, tickets.ErrCannotMerge) {
			t.Fatalf("err = %v, want ErrCannotMerge", err)
		}
		if pull.markReady != 0 {
			t.Fatalf("markReady = %d, want 0 on head mismatch", pull.markReady)
		}
	})

	t.Run("unseen hold label rejects before MarkReady", func(t *testing.T) {
		e, pull, ticket := setup(t, true, unqueued, &ship.OnHoldError{Reason: `the pull request has the label "hold"`})
		if _, err := e.ApproveMerge(t.Context(), ticket.ID, "alice", "sha1", "held: critical risk"); !errors.Is(err, tickets.ErrCannotMerge) {
			t.Fatalf("err = %v, want ErrCannotMerge", err)
		}
		if pull.markReady != 0 {
			t.Fatalf("markReady = %d, want 0 on unseen hold", pull.markReady)
		}
	})

	t.Run("MarkReady error returns ErrGitHub after saving approval and skips RemoveHold", func(t *testing.T) {
		e, pull, ticket := setup(t, true, unqueued, &ship.OnHoldError{Reason: `the pull request has the label "hold"`})
		pull.markReadyErr = errors.New("GraphQL: denied")
		_, err := e.ApproveMerge(t.Context(), ticket.ID, "alice", "sha1", `held: critical risk; the pull request has the label "hold"`)
		if !errors.Is(err, ErrGitHub) || !strings.Contains(err.Error(), "approval is saved") || !strings.Contains(err.Error(), "marked ready") {
			t.Fatalf("err = %v, want ErrGitHub noting saved approval", err)
		}
		if pull.removed != 0 {
			t.Fatalf("removed = %d, want 0 when MarkReady failed", pull.removed)
		}
		got := ticketOf(t, e, ticket.ID)
		if got.MergeHold.Approval == nil || got.MergeHold.Approval.By != "alice" {
			t.Fatalf("approval not saved: %+v", got.MergeHold)
		}
	})
}
