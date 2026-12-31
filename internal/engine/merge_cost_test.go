package engine

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

type fakeCIRuns struct {
	runs    []ghclient.WorkflowRun
	minutes map[int64]int
	usd     map[int64]float64
}

func (f *fakeCIRuns) CompletedRuns(_ context.Context, _ string, _ time.Time) ([]ghclient.WorkflowRun, error) {
	return f.runs, nil
}

func (f *fakeCIRuns) RunCost(_ context.Context, _ string, run int64) (int, float64, error) {
	return f.minutes[run], f.usd[run], nil
}

type postedComment struct {
	repo   string
	number int
	body   string
}

type autoMergePR struct {
	head string
}

func (p autoMergePR) CheckHold(context.Context) error { return nil }
func (p autoMergePR) PullRequest(context.Context) (ship.PullRequest, error) {
	return ship.PullRequest{HeadRefOid: p.head, State: "OPEN"}, nil
}
func (p autoMergePR) Checks(context.Context, string) ([]ship.Check, error) {
	return []ship.Check{{Name: "ci", Bucket: "pass"}}, nil
}
func (autoMergePR) ChangelogConflict(context.Context, ship.PullRequest) (bool, error) {
	return false, nil
}
func (autoMergePR) DefaultBranch(context.Context) (string, error) { return "main", nil }
func (autoMergePR) HadRuns(context.Context, string) (bool, error) { return true, nil }
func (autoMergePR) NotBaseUpdate(context.Context, ship.PullRequest, string) (string, error) {
	return "", nil
}
func (autoMergePR) NotConflictFix(context.Context, ship.PullRequest, string) (string, error) {
	return "", nil
}
func (autoMergePR) BrokenBase(context.Context, ship.PullRequest, string) (string, error) {
	return "", nil
}
func (autoMergePR) Merge(context.Context, ship.PullRequest) (string, error) {
	return "merge-sha", nil
}
func (autoMergePR) UpdateBranch(context.Context) error    { return nil }
func (autoMergePR) Body(context.Context) (string, error)  { return "", nil }
func (autoMergePR) SetBody(context.Context, string) error { return nil }
func (autoMergePR) RemoveHold(context.Context) error      { return nil }

func completeWithCost(t *testing.T, e *Engine, ticket tickets.Ticket, prNumber int, cost float64) {
	t.Helper()
	request := assignRun(t, e)
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		return &PR{Number: prNumber}, nil
	}
	if err := e.Complete(t.Context(), request.RunID, protocol.Completion{
		State:  tickets.RunSucceeded,
		Report: &protocol.Report{Outcome: "pr_ready", Summary: "Opened PR"},
		Stages: []protocol.StageResult{{Name: "implement", State: tickets.RunSucceeded, Cost: &cost}},
	}); err != nil {
		t.Fatal(err)
	}
}

func TestCheckPRsPostsMergeCostOnceAndRefreshesCI(t *testing.T) {
	e := newEngine(t)
	e.PublicURL = "https://machinist.example"
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }

	var posted []postedComment
	e.Post = func(_ context.Context, repo string, number int, body string) error {
		posted = append(posted, postedComment{repo: repo, number: number, body: body})
		return nil
	}

	ticket := newTicket(t, e, "api")
	completeWithCost(t, e, ticket, 42, 45.92)
	e.CI = &fakeCIRuns{
		runs: []ghclient.WorkflowRun{
			{ID: 1001, Attempt: 1, Branch: ticket.Branch(), Created: now},
			{ID: 1002, Attempt: 1, Branch: "other-branch", Created: now},
		},
		minutes: map[int64]int{1001: 3, 1002: 50},
		usd:     map[int64]float64{1001: 0.25, 1002: 9.99},
	}
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		return &PR{Number: 42, Merged: true, ChangedAt: now}, nil
	}

	if err := e.CheckPRs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 {
		t.Fatalf("posted %d comments, want 1: %+v", len(posted), posted)
	}
	got := posted[0]
	wantLink := "[" + ticket.ID + "](https://machinist.example/#/jobs/" + ticket.ID + ")"
	if got.repo != ticket.Repo || got.number != 42 {
		t.Fatalf("posted to %s#%d, want %s#42", got.repo, got.number, ticket.Repo)
	}
	if !strings.Contains(got.body, "Machinist job cost: $46.17 (Agents $45.92 · CI $0.25)") ||
		!strings.Contains(got.body, wantLink) ||
		!strings.Contains(got.body, "<!-- machinist -->") {
		t.Fatalf("unexpected comment body: %q", got.body)
	}

	has, err := e.Store.HasReported(t.Context(), ticket.ID, tickets.ReportPRCost)
	if err != nil || !has {
		t.Fatalf("HasReported(pr_cost) = (%v, %v), want true", has, err)
	}
	// Re-calling postMergeCost must not post a second time.
	e.postMergeCost(t.Context(), ticket, 42)
	if len(posted) != 1 {
		t.Fatalf("double posted: %d comments", len(posted))
	}
}

func TestCheckPRsPostsCombinedPRCost(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	var posted []postedComment
	e.Post = func(_ context.Context, repo string, number int, body string) error {
		posted = append(posted, postedComment{repo: repo, number: number, body: body})
		return nil
	}

	ticket := newTicket(t, e, "api")
	completeWithCost(t, e, ticket, 12, 10.00)
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		return &PR{Number: 12, Closed: true, ChangedAt: now}, nil
	}
	e.MergedIn = func(context.Context, string, int) (*PR, error) {
		return &PR{Number: 99, Merged: true, ChangedAt: now}, nil
	}
	if err := e.CheckPRs(t.Context()); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || !strings.Contains(posted[0].body, "(merged in #99)") || !strings.Contains(posted[0].body, "$10.00") {
		t.Fatalf("posted = %+v, want cost with (merged in #99)", posted)
	}
}

func TestCheckPRsSkipsCostForCancelledAndZeroSpend(t *testing.T) {
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)

	t.Run("cancelled", func(t *testing.T) {
		e := newEngine(t)
		e.now = func() time.Time { return now }
		var posted []postedComment
		e.Post = func(_ context.Context, repo string, number int, body string) error {
			posted = append(posted, postedComment{repo: repo, number: number, body: body})
			return nil
		}
		ticket := newTicket(t, e, "api")
		completeWithCost(t, e, ticket, 21, 5.00)
		if _, err := e.Store.Cancel(t.Context(), ticket.ID, "alice"); err != nil {
			t.Fatal(err)
		}
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 21, Merged: true, ChangedAt: now}, nil
		}
		if err := e.CheckPRs(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(posted) != 0 {
			t.Fatalf("cancelled job posted %+v, want none", posted)
		}
	})

	t.Run("zero spend", func(t *testing.T) {
		e := newEngine(t)
		e.now = func() time.Time { return now }
		var posted []postedComment
		e.Post = func(_ context.Context, repo string, number int, body string) error {
			posted = append(posted, postedComment{repo: repo, number: number, body: body})
			return nil
		}
		ticket := newTicket(t, e, "api")
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 22}, nil
		}
		prReady(t, e, ticket)
		e.FindPR = func(context.Context, string, string) (*PR, error) {
			return &PR{Number: 22, Merged: true, ChangedAt: now}, nil
		}
		if err := e.CheckPRs(t.Context()); err != nil {
			t.Fatal(err)
		}
		if len(posted) != 0 {
			t.Fatalf("zero-spend job posted %+v, want none", posted)
		}
	})
}

func TestCheckPRsPostFailureDoesNotFailOrMarkReported(t *testing.T) {
	e := newEngine(t)
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	e.Post = func(context.Context, string, int, string) error {
		return errors.New("github unavailable")
	}
	ticket := newTicket(t, e, "api")
	completeWithCost(t, e, ticket, 33, 3.50)
	e.FindPR = func(context.Context, string, string) (*PR, error) {
		return &PR{Number: 33, Merged: true, ChangedAt: now}, nil
	}
	if err := e.CheckPRs(t.Context()); err != nil {
		t.Fatalf("CheckPRs returned %v, want nil on post error", err)
	}
	has, err := e.Store.HasReported(t.Context(), ticket.ID, tickets.ReportPRCost)
	if err != nil || has {
		t.Fatalf("HasReported(pr_cost) = (%v, %v), want false", has, err)
	}
}

func TestLookAtAutoMergePostsCostOnce(t *testing.T) {
	e := newEngine(t)
	e.AutoMerge = true
	now := time.Date(2026, 12, 31, 18, 0, 0, 0, time.UTC)
	e.now = func() time.Time { return now }
	var posted []postedComment
	e.Post = func(_ context.Context, repo string, number int, body string) error {
		posted = append(posted, postedComment{repo: repo, number: number, body: body})
		return nil
	}
	ticket := newTicket(t, e, "api")
	completeWithCost(t, e, ticket, 44, 7.25)
	watch := ship.NewWatch(true, protocol.Ship{Head: "head-sha", WithoutReview: true}, now)
	reloaded, err := e.Store.Ticket(t.Context(), ticket.ID)
	if err != nil {
		t.Fatal(err)
	}
	reloaded, _, err = e.Store.SetShipping(t.Context(), reloaded, tickets.Shipped{Shipping: encodeWatch(watch), At: now})
	if err != nil {
		t.Fatal(err)
	}
	reloaded.Shipping = encodeWatch(watch)
	e.PullRequests = func(tickets.Ticket, int) PullRequest { return autoMergePR{head: "head-sha"} }
	if err := e.lookAt(t.Context(), reloaded, 44, ""); err != nil {
		t.Fatal(err)
	}
	if len(posted) != 1 || !strings.Contains(posted[0].body, "Machinist job cost: $7.25") {
		t.Fatalf("posted = %+v, want single $7.25 cost comment", posted)
	}
}
