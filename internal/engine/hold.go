package engine

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// ErrGitHub means GitHub did not do what a person asked for.
var ErrGitHub = errors.New("GitHub")

// PullRequest is one pull request of a job, with what holds it.
type PullRequest interface {
	ship.GitHub
	Body(ctx context.Context) (string, error)
	SetBody(ctx context.Context, body string) error
	// RemoveHold lifts what CheckHold reports.
	RemoveHold(ctx context.Context) error
	// MarkReady marks a draft pull request ready for review on GitHub.
	MarkReady(ctx context.Context) error
}

func isTransient(ctx context.Context, err error) bool {
	var transient *ship.TransientError
	return ctx.Err() != nil || errors.As(err, &transient) || ghclient.IsTransient(err)
}

// holdAfterRun is the hold of pull request number after a run, whose merge step
// made request if it got that far. The first reason stays, whatever later runs
// find, also when the run replaced an open pull request by another one.
func holdAfterRun(ticket tickets.Ticket, number int, request *protocol.Ship) tickets.MergeHold {
	hold := ticket.MergeHold
	if hold.PR != number {
		hold = tickets.MergeHold{PR: number}
		switch {
		case ticket.PRNumber != 0 && ticket.PRNumber == ticket.MergeHold.PR:
			hold.Reason = ticket.MergeHold.Reason
		case ticket.PRNumber != 0:
			// One was open before this run, and the run may have hidden a hold.
			hold.Reason = tickets.UnknownHold
		}
		if request == nil && hold.Reason == "" {
			// recordHold reads the pull request's text for what the run found.
			return tickets.MergeHold{}
		}
	}
	if request != nil {
		hold.Head, hold.LeftOpen = request.Head, ""
		if hold.Reason == "" {
			hold.Reason = ship.FoundHold(*request)
		}
	}
	return hold
}

// recordHold records the hold of a pull request from before Machinist kept
// holds, out of the pull request's text.
func (e *Engine) recordHold(ctx context.Context, ticket tickets.Ticket, number int, pull PullRequest) (tickets.Ticket, error) {
	if ticket.MergeHold.PR == number {
		return ticket, nil
	}
	// The job's earlier pull request was replaced while it was open.
	earlier := ticket.MergeHold.Reason
	body, err := pull.Body(ctx)
	if err != nil && isTransient(ctx, err) {
		return ticket, err
	}
	reason := ship.HeldReason(body)
	switch {
	case earlier != "":
		reason = earlier
	case err != nil || reason == "" && ticket.Shipping == "" && !ship.HasOverall(body):
		reason = tickets.UnknownHold
	}
	return e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
		if hold.PR != number {
			hold = tickets.MergeHold{PR: number, Reason: reason}
		}
		return hold, ""
	})
}

// settleHold brings the hold of a job's open pull request up to date: an
// approval ends when the pull request's own change is no longer what the person
// saw, and the pull request's text says what is stored. head is the pull
// request's head when known. It returns the head an approval covers, or "".
func (e *Engine) settleHold(ctx context.Context, ticket tickets.Ticket, number int, head string, pull PullRequest) (tickets.Ticket, string, error) {
	ticket, err := e.recordHold(ctx, ticket, number, pull)
	if err != nil {
		return ticket, "", err
	}
	covered := ""
	if approval := ticket.MergeHold.Approval; approval != nil {
		pr, err := pull.PullRequest(ctx)
		if err != nil {
			return ticket, "", err
		}
		changed := ""
		if pr.HeadRefOid != approval.Head {
			if changed, err = pull.NotBaseUpdate(ctx, pr, approval.Head); err != nil {
				if isTransient(ctx, err) {
					return ticket, "", err
				}
				changed = "GitHub could not show what changed"
			}
		}
		if covered = pr.HeadRefOid; changed != "" {
			covered = ""
			ticket, err = e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
				if hold.Approval == nil || *hold.Approval != *approval {
					return hold, ""
				}
				hold.Approval = nil
				return hold, fmt.Sprintf("%s's approval to merge no longer counts: %s.", approval.By, changed)
			})
			if err != nil {
				return ticket, "", err
			}
		}
	}
	if head != "" && head != ticket.MergeHold.Head {
		ticket, err = e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
			hold.Head = head
			return hold, ""
		})
		if err != nil {
			return ticket, "", err
		}
	}
	if ticket.MergeHold.OnHold != "" && pull.CheckHold(ctx) == nil {
		ticket, err = e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
			hold.OnHold = ""
			return hold, ""
		})
		if err != nil {
			return ticket, "", err
		}
	}
	if err := writeHold(ctx, ticket.MergeHold, pull); err != nil {
		e.logf("machinist: job %s: pull request #%d: write its hold: %v\n", ticket.ID, number, err)
	}
	return ticket, covered, nil
}

// writeHold makes the pull request's text say what hold says, because the merge
// queue reads it there and a later run may have written its own finding.
func writeHold(ctx context.Context, hold tickets.MergeHold, pull PullRequest) error {
	if hold.Reason == "" && hold.Approval == nil {
		return nil
	}
	body, err := pull.Body(ctx)
	if err != nil {
		return err
	}
	want := body
	switch {
	case hold.Approval != nil:
		want = ship.ApprovedBody(body, hold.Approval.By, hold.Approval.Head)
	case ship.HeldInBody(body) == "" && (hold.Reason != tickets.UnknownHold || ship.HasOverall(body)):
		want = ship.HeldBody(body, hold.Reason)
	}
	if want == body {
		return nil
	}
	return pull.SetBody(ctx, want)
}

// ApproveMerge records that a person approved merging the job's pull request at
// head, lifts what holds it and waits for its checks. The pull request then
// merges like any other. seen is the merge state the person was shown: a hold
// that it does not name is not lifted.
func (e *Engine) ApproveMerge(ctx context.Context, ticketID, by, head, seen string) (tickets.Ticket, error) {
	ticket, err := e.Store.Ticket(ctx, ticketID)
	if err != nil {
		return tickets.Ticket{}, err
	}
	number := ticket.PRNumber
	switch {
	case number == 0 || e.PullRequests == nil:
		return tickets.Ticket{}, fmt.Errorf("%w: the job has no pull request", tickets.ErrCannotMerge)
	case ticket.State == tickets.StateWorking || ticket.State == tickets.StateWaiting:
		return tickets.Ticket{}, fmt.Errorf("%w: the job is still running", tickets.ErrCannotMerge)
	}
	pull := e.PullRequests(ticket, number)
	pr, err := pull.PullRequest(ctx)
	if err != nil {
		return tickets.Ticket{}, fmt.Errorf("%w: read the pull request: %w", ErrGitHub, err)
	}
	if pr.State != "OPEN" {
		return tickets.Ticket{}, fmt.Errorf("%w: the pull request is already %s", tickets.ErrCannotMerge, strings.ToLower(pr.State))
	}
	if ticket, err = e.recordHold(ctx, ticket, number, pull); err != nil {
		return tickets.Ticket{}, fmt.Errorf("%w: read the pull request: %w", ErrGitHub, err)
	}
	if pr.HeadRefOid != head {
		if _, err := e.Store.UpdateMergeHold(ctx, ticketID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
			hold.Head = pr.HeadRefOid
			return hold, ""
		}); err != nil {
			return tickets.Ticket{}, err
		}
		return tickets.Ticket{}, fmt.Errorf("%w: the pull request changed after this page was loaded and is now at %s; look at the new change first", tickets.ErrCannotMerge, ship.ShortSHA(pr.HeadRefOid))
	}
	// When a draft has no merge queue that will mark it ready, ApproveMerge
	// marks it ready automatically after all safety checks and saving approval.
	markReady := false
	if pr.IsDraft {
		checks, err := pull.Checks(ctx, head)
		if err != nil {
			return tickets.Ticket{}, fmt.Errorf("%w: read the checks: %w", ErrGitHub, err)
		}
		markReady = !pr.Queued(checks)
	}
	label := ""
	if err := pull.CheckHold(ctx); err != nil {
		hold := (*ship.OnHoldError)(nil)
		if !errors.As(err, &hold) {
			return tickets.Ticket{}, fmt.Errorf("%w: read the hold labels: %w", ErrGitHub, err)
		}
		if label = hold.Reason; !strings.Contains(seen, label) {
			if _, err := e.Store.UpdateMergeHold(ctx, ticketID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
				hold.OnHold = label
				return hold, ""
			}); err != nil {
				return tickets.Ticket{}, err
			}
			return tickets.Ticket{}, tickets.HoldNotSeen(label)
		}
	}
	now := e.now()
	watch := encodeWatch(ship.Watch{Since: now, Head: head, Base: pr.BaseRefName, BaseBranch: ticket.BaseBranch, Green: ticket.MergeHold.Green})
	approval := tickets.MergeApproval{By: by, At: now.UTC(), Head: head}
	message := fmt.Sprintf("%s approved merging %s. It merges once its checks pass.", by, ship.ShortSHA(head))
	if ticket, err = e.Store.ApproveMerge(ctx, ticketID, number, approval, seen, watch, message); err != nil {
		return tickets.Ticket{}, err
	}
	if markReady {
		if err := pull.MarkReady(ctx); err != nil {
			return tickets.Ticket{}, fmt.Errorf("%w: the approval is saved, but the pull request could not be marked ready: %w", ErrGitHub, err)
		}
	}
	if label == "" {
		// A label set from here on is a new hold.
		return ticket, nil
	}
	if err := pull.RemoveHold(ctx); err != nil {
		return tickets.Ticket{}, fmt.Errorf("%w: the approval is saved, but the hold label could not be removed: %w", ErrGitHub, err)
	}
	return ticket, nil
}
