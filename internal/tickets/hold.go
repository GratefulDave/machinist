package tickets

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// ErrCannotMerge says why a person cannot approve merging a pull request now.
var ErrCannotMerge = errors.New("cannot merge")

// UnknownHold is the hold of a pull request from before Machinist kept holds,
// when nothing says whether it was held.
const UnknownHold = "nothing shows whether this pull request was held before Machinist was updated"

// MergeHold is why a job's pull request waits for a person, and their approval.
// It belongs to one pull request and outlives every run that works on it.
type MergeHold struct {
	// PR is the pull request it is about. Zero means nothing is recorded.
	PR int `json:"pr"`
	// Reason is the first reason the review or the merge gate gave to hold it.
	Reason string `json:"reason,omitempty"`
	// Approval lifts the hold for the code the person saw.
	Approval *MergeApproval `json:"approval,omitempty"`
	// Head is the newest head commit seen.
	Head string `json:"head,omitempty"`
	// LeftOpen is why the last wait for its checks ended without a merge.
	LeftOpen string `json:"left_open,omitempty"`
	// OnHold is a hold label that was found when nothing watched the pull
	// request.
	OnHold string `json:"on_hold,omitempty"`
	// Green is the head on which CI passed before an agent resolved a conflict.
	Green string `json:"green,omitempty"`
}

// MergeApproval is a person's approval to merge.
type MergeApproval struct {
	By   string    `json:"by"`
	At   time.Time `json:"at"`
	Head string    `json:"head"`
}

// Held reports whether the pull request must stay open for a person.
func (h MergeHold) Held() bool { return h.Reason != "" && h.Approval == nil }

// MergeView is what a person sees about merging a job's pull request.
type MergeView struct {
	CanMerge   bool   `json:"can_merge"`
	MergeState string `json:"merge_state"`
	HeadSHA    string `json:"head_sha,omitempty"`
	ApprovedBy string `json:"approved_by,omitempty"`
}

// AsksOwner reports whether the job waits for a person: at a gate, or with a
// pull request that neither CI nor GitHub is finishing by itself. The web app's
// asksOwner is the same rule.
func (t Ticket) AsksOwner() bool {
	if t.State != StatePRReady {
		return t.State == StateWaiting
	}
	state := t.mergeView().MergeState
	return t.PRState != PRClosed && state != "merged" && state != "waiting for CI" && !strings.HasPrefix(state, "cannot merge")
}

func (t Ticket) mergeView() MergeView {
	if t.PRNumber == 0 {
		return MergeView{}
	}
	var hold MergeHold
	if t.MergeHold.PR == t.PRNumber {
		hold = t.MergeHold
	}
	view := MergeView{HeadSHA: hold.Head}
	if hold.Approval != nil {
		view.ApprovedBy = hold.Approval.By
	}
	var watch struct {
		Hold   string `json:"hold"`
		OnHold string `json:"on_hold"`
	}
	watched := t.Shipping != "" && json.Unmarshal([]byte(t.Shipping), &watch) == nil
	if watch.OnHold == "" {
		watch.OnHold = hold.OnHold
	}
	switch {
	case t.PRState == PRMerged || t.MergedAt != nil:
		view.MergeState = "merged"
		return view
	case t.PRState == PRClosed:
		view.MergeState = "cannot merge: the pull request was closed"
		return view
	case t.State == StateWorking || t.State == StateWaiting:
		view.MergeState = "cannot merge: the job is still running"
		return view
	case hold.Held() && watch.OnHold != "":
		view.MergeState = "held: " + hold.Reason + "; " + watch.OnHold
	case hold.Held():
		view.MergeState = "held: " + hold.Reason
	case watch.OnHold != "":
		view.MergeState = "held: " + watch.OnHold
	case watched && (watch.Hold == "" || hold.Approval != nil):
		view.MergeState = "waiting for CI"
	case hold.LeftOpen != "":
		view.MergeState = "held: " + hold.LeftOpen
	case t.State == StateFailed || t.State == StateCancelled:
		view.MergeState = "held: the job did not finish"
	default:
		view.MergeState = "ready"
	}
	view.CanMerge = hold.Approval == nil || !watched
	return view
}

func decodeMergeHold(raw string) (MergeHold, error) {
	var hold MergeHold
	if raw == "" {
		return hold, nil
	}
	if err := json.Unmarshal([]byte(raw), &hold); err != nil {
		return hold, fmt.Errorf("decode stored merge hold: %w", err)
	}
	return hold, nil
}

func setMergeHold(ctx context.Context, q querier, ticketID string, hold MergeHold) error {
	// A MergeHold is strings, a number and a time, so it always encodes.
	body, _ := json.Marshal(hold)
	if hold == (MergeHold{}) {
		body = nil
	}
	_, err := q.ExecContext(ctx, `UPDATE tickets SET merge_hold=? WHERE id=?`, string(body), ticketID)
	return err
}

// UpdateMergeHold changes the hold of a job's pull request number. change gets
// the stored one and returns the new one with a message for the job's log, if
// any. Nothing changes when the job has another pull request by now.
func (s *Store) UpdateMergeHold(ctx context.Context, ticketID string, number int, change func(MergeHold) (MergeHold, string)) (Ticket, error) {
	var updated Ticket
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		updated = ticket
		if ticket.PRNumber != number {
			return nil
		}
		hold, message := change(ticket.MergeHold)
		if hold == ticket.MergeHold && message == "" {
			return nil
		}
		if err = setMergeHold(ctx, tx, ticketID, hold); err != nil {
			return err
		}
		if message != "" {
			if err = insertMessage(ctx, tx, ticket, message, nil, s.now()); err != nil {
				return err
			}
		}
		updated, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	return updated, err
}

// ApproveMerge records a person's approval to merge pull request number and
// starts waiting for its checks with shipping, also when an earlier wait ended.
// seen is the merge state they were shown, which must name the hold they lift.
func (s *Store) ApproveMerge(ctx context.Context, ticketID string, number int, approval MergeApproval, seen, shipping, message string) (Ticket, error) {
	var updated Ticket
	err := s.inTx(ctx, func(tx querier) error {
		ticket, err := s.loadTicketForUpdate(ctx, tx, ticketID)
		if err != nil {
			return err
		}
		if !tracksOpenPR(ticket.State) || ticket.PRNumber != number || !openPRState(ticket.PRState) {
			return fmt.Errorf("%w: the job changed meanwhile; look at it again", ErrCannotMerge)
		}
		hold := ticket.MergeHold
		if hold.PR != number {
			hold = MergeHold{PR: number, Reason: UnknownHold}
		}
		if hold.Held() && !strings.Contains(seen, hold.Reason) {
			return HoldNotSeen(hold.Reason)
		}
		hold.Approval, hold.Head, hold.LeftOpen, hold.OnHold = &approval, approval.Head, "", ""
		if err = setMergeHold(ctx, tx, ticketID, hold); err != nil {
			return err
		}
		now := s.now()
		if _, err = tx.ExecContext(ctx, `UPDATE tickets SET state=?,pr_state=?,pr_state_at=?,shipping=?,updated_at=? WHERE id=?`, StatePRReady, PROpen, stamp(now), shipping, stamp(now), ticketID); err != nil {
			return err
		}
		if err = insertMessage(ctx, tx, ticket, message, nil, now); err != nil {
			return err
		}
		updated, err = loadTicket(ctx, tx, ticketID)
		return err
	})
	if err != nil && (isScheduleActiveUniqueViolation(err) || isIssueActiveUniqueViolation(err)) {
		return Ticket{}, fmt.Errorf("%w: another job is working on the same issue", ErrCannotMerge)
	}
	return updated, err
}

// HoldNotSeen refuses an approval by a person who was not shown the hold.
func HoldNotSeen(reason string) error {
	return fmt.Errorf("%w: a hold that this page did not show is in effect: %s", ErrCannotMerge, reason)
}

// WorkingTicketsWithPRs lists the jobs that run while they have a pull request.
func (s *Store) WorkingTicketsWithPRs(ctx context.Context) ([]Ticket, error) {
	return s.ticketsWhere(ctx, `state IN (?,?) AND COALESCE(pr_number,0)>0 AND COALESCE(pr_state,'') IN ('',?) ORDER BY created_at`, StateWorking, StateWaiting, PROpen)
}

func (s *Store) ticketsWhere(ctx context.Context, where string, args ...any) ([]Ticket, error) {
	query := `SELECT ` + ticketColumns + ` FROM tickets WHERE deleted_at IS NULL AND ` + where
	if before, after, ok := strings.Cut(where, " ORDER BY "); ok {
		query = `SELECT ` + ticketColumns + ` FROM tickets WHERE deleted_at IS NULL AND (` + before + `) ORDER BY ` + after
	}
	rows, err := s.q().QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var found []Ticket
	for rows.Next() {
		ticket, err := scanTicket(rows)
		if err != nil {
			return nil, err
		}
		found = append(found, ticket)
	}
	return found, rows.Err()
}

// carryMergeHolds keeps the holds an older Machinist had only in its wait for
// the checks, which a new run ends. It runs when the database is opened.
func (s *Store) carryMergeHolds(ctx context.Context) error {
	waiting, err := s.ticketsWhere(ctx, `COALESCE(shipping,'')<>'' AND COALESCE(merge_hold,'')='' AND COALESCE(pr_number,0)>0`)
	if err != nil {
		return err
	}
	for _, ticket := range waiting {
		var watch struct {
			Hold string `json:"hold"`
		}
		if json.Unmarshal([]byte(ticket.Shipping), &watch) != nil {
			watch.Hold = UnknownHold
		}
		if reason := strings.TrimSpace(watch.Hold); reason != "" && reason != protocol.AutoMergeOff {
			if _, err := s.UpdateMergeHold(ctx, ticket.ID, ticket.PRNumber, func(hold MergeHold) (MergeHold, string) {
				if hold.PR == 0 {
					hold = MergeHold{PR: ticket.PRNumber, Reason: reason}
				}
				return hold, ""
			}); err != nil {
				return err
			}
		}
	}
	return nil
}
