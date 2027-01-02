package controlplane

import (
	"bytes"
	"database/sql"
	"encoding/json"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// These tests run a job through the HTTP API, the engine and the GitHub
// adapter, against a fake gh.

const (
	confidence = "the review needs a person's decision: Held by Merge Confidence: critical risk axis detected."
	eligible   = "**Overall: 90% (High)** — Auto-merge eligible\n\n| Axis | Score |\n"
)

var (
	clean = protocol.Ship{Verdict: ship.Accepted, Head: reviewedSHA, Base: "main"}
	held  = protocol.Ship{Verdict: "human_decision_needed", Hold: confidence, Head: reviewedSHA, Base: "main"}
)

type prJob struct {
	*fixture
	t      *testing.T
	path   string
	id     string
	run    string
	cookie *http.Cookie
}

// newPRJob starts a job whose pull request 7 is at reviewedSHA with green CI.
func newPRJob(t *testing.T) *prJob {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tickets.db")
	f := newFixtureOn(t, openStoreAt(t, path))
	f.server.engine.AutoMerge = true
	j := &prJob{fixture: f, t: t, path: path, id: f.run(t, "job").ID}
	f.github.SetBranchPR(j.ticket().Branch(), 7, "OPEN", false)
	f.github.SetView(7, view(reviewedSHA))
	return j
}

func openStoreAt(t *testing.T, path string) *tickets.Store {
	t.Helper()
	store, err := tickets.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })
	return store
}

func (j *prJob) ticket() tickets.Ticket {
	j.t.Helper()
	ticket, err := j.store.Ticket(j.t.Context(), j.id)
	if err != nil {
		j.t.Fatal(err)
	}
	return ticket
}

// start begins the job's queued run and returns its prompt.
func (j *prJob) start() string {
	j.t.Helper()
	if err := j.server.engine.Tick(j.t.Context()); err != nil {
		j.t.Fatal(err)
	}
	run, err := j.server.engine.Assign(j.t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run == nil {
		j.t.Fatalf("assign = %+v, %v", run, err)
	}
	j.run = run.RunID
	return run.Prompt
}

func (j *prJob) finish(state string, request *protocol.Ship, summary ...string) {
	j.t.Helper()
	completion := protocol.Completion{State: state, Report: &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: strings.Join(append(summary, "Done."), " ")}, Ship: request}
	if state != tickets.RunSucceeded {
		completion.Report = nil
	}
	if response, body := j.call(j.t, http.MethodPost, "/api/v1/runs/"+j.run+"/complete", j.token, completion); response.StatusCode != http.StatusNoContent {
		j.t.Fatalf("complete = %d: %s", response.StatusCode, body)
	}
}

func (j *prJob) work(request protocol.Ship) {
	j.t.Helper()
	j.start()
	j.finish(tickets.RunSucceeded, &request)
}

func (j *prJob) check() {
	j.t.Helper()
	if err := j.server.engine.CheckPRs(j.t.Context()); err != nil {
		j.t.Fatal(err)
	}
}

func (j *prJob) rerun() {
	j.t.Helper()
	if response, body := j.call(j.t, http.MethodPost, "/machinist/jobs/"+j.id+"/rerun", j.token, nil); response.StatusCode >= 300 {
		j.t.Fatalf("rerun = %d: %s", response.StatusCode, body)
	}
}

// restart replaces the control plane by a new one on the same database.
func (j *prJob) restart() {
	j.t.Helper()
	if err := j.store.Close(); err != nil {
		j.t.Fatal(err)
	}
	j.store = openStoreAt(j.t, j.path)
	server, err := New(testConfig(), j.store, testFactory(), "v1.2.4", io.Discard)
	if err != nil {
		j.t.Fatal(err)
	}
	server.engine.AutoMerge = true
	j.server = server
	j.http.Config.Handler = server.Handler()
}

func (j *prJob) wantMerged(want bool) {
	j.t.Helper()
	if merged := len(j.github.Merged()) > 0; merged != want {
		j.t.Fatalf("merged = %v, want %v; job %+v", merged, want, j.ticket())
	}
}

func (j *prJob) wantView(can bool, state, approvedBy string) {
	j.t.Helper()
	got := j.getJob(j.t, j.id)
	if got.CanMerge != can || !strings.HasPrefix(got.MergeState, state) || got.ApprovedBy != approvedBy {
		j.t.Fatalf("view = %+v, want %v %q %q", got.MergeView, can, state, approvedBy)
	}
}

func (j *prJob) wantHeldText(reason string) {
	j.t.Helper()
	if text := j.github.PRText(7); ship.HeldInBody(text) == "" || !strings.Contains(ship.HeldInBody(text), reason) || strings.Contains(text, "Auto-merge eligible") {
		j.t.Fatalf("pull request text = %q, want held for %q", text, reason)
	}
}

// merge presses the button as a person signed in to the web app, who sees the
// job as it is now.
func (j *prJob) merge(head string) (int, string) {
	j.t.Helper()
	return j.mergeSeeing(head, j.ticket().MergeState)
}

func (j *prJob) mergeSeeing(head, state string) (int, string) {
	j.t.Helper()
	if j.cookie == nil {
		j.cookie = j.signInCookie(j.t, j.token)
	}
	body, _ := json.Marshal(map[string]string{"head_sha": head, "merge_state": state})
	request, err := http.NewRequest(http.MethodPost, j.http.URL+"/machinist/jobs/"+j.id+"/merge", bytes.NewReader(body))
	if err != nil {
		j.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	request.AddCookie(j.cookie)
	response, err := j.http.Client().Do(request)
	if err != nil {
		j.t.Fatal(err)
	}
	defer response.Body.Close()
	answer, _ := io.ReadAll(response.Body)
	return response.StatusCode, string(answer)
}

func (j *prJob) press() {
	j.t.Helper()
	if status, body := j.merge(reviewedSHA); status != http.StatusOK {
		j.t.Fatalf("merge = %d: %s", status, body)
	}
}

func TestAHeldPullRequestStaysHeldAfterACleanRerun(t *testing.T) {
	again := func(j *prJob) { j.check(); j.rerun() }
	steward := func(j *prJob) {
		j.github.SetChecks([]map[string]string{{"name": "test", "bucket": "fail"}})
		j.check()
		j.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
	}
	for name, requeue := range map[string]func(*prJob){"run again": again, "agent repair": steward} {
		for _, end := range []string{tickets.RunSucceeded, tickets.RunFailed, "cancelled"} {
			for _, restart := range []bool{false, true} {
				t.Run(name+"/"+end+map[bool]string{true: "/restart"}[restart], func(t *testing.T) {
					j := newPRJob(t)
					j.work(held)
					requeue(j)
					if got := j.ticket().State; got != tickets.StateWorking {
						t.Fatalf("state = %s", got)
					}
					j.start()
					// The run publishes its own, better score.
					j.github.SetPRText(7, eligible)
					if restart {
						j.restart()
					}
					j.check()
					j.wantHeldText("critical risk axis detected")
					j.github.SetPRText(7, eligible)
					if end == "cancelled" {
						if response, body := j.call(t, http.MethodPost, "/machinist/jobs/"+j.id+"/cancel", j.token, nil); response.StatusCode >= 300 {
							t.Fatalf("cancel = %d: %s", response.StatusCode, body)
						}
					} else {
						j.finish(end, &clean)
					}
					j.check()
					j.check()
					j.wantMerged(false)
					j.wantHeldText("critical risk axis detected")
					j.wantView(true, "held: "+confidence, "")
				})
			}
		}
	}
}

func TestAMergeGateHoldOutlivesARerunAndANewPullRequestStartsWithoutIt(t *testing.T) {
	j := newPRJob(t)
	gate := clean
	gate.MergeGateDecision, gate.MergeGateRisk, gate.MergeGateReason = ship.GateHumanReview, ship.RiskHigh, "Migration."
	j.work(gate)
	j.check()
	j.wantView(true, "held: merge gate", "")
	j.github.SetBranchPR(j.ticket().Branch(), 7, "CLOSED", false)
	j.check()
	j.wantView(false, "cannot merge: the pull request was closed", "")
	j.rerun()
	j.github.SetBranchPR(j.ticket().Branch(), 8, "OPEN", false)
	j.github.SetView(8, view(reviewedSHA, "number", 8))
	j.work(clean)
	j.check()
	j.wantMerged(true)
	j.wantView(false, "merged", "")
}

// forget makes the job as an older Machinist kept it.
func (j *prJob) forget() {
	j.t.Helper()
	if _, err := j.store.UpdateMergeHold(j.t.Context(), j.id, 7, func(tickets.MergeHold) (tickets.MergeHold, string) { return tickets.MergeHold{}, "" }); err != nil {
		j.t.Fatal(err)
	}
}

func TestHoldsFromBeforeTheUpdateAreKept(t *testing.T) {
	inText := "**Overall: 55% (Low)** — Held for human review\n"
	for _, tc := range []struct {
		name string
		set  func(*prJob)
		want string // "" merges after a clean rerun
	}{
		{"in the watch", func(j *prJob) { j.forget(); j.restart() }, confidence},
		{"in the pull request's text", func(j *prJob) { j.check(); j.forget(); j.github.SetPRText(7, inText); j.restart(); j.check() }, "55% (Low)"},
		{"text says eligible", func(j *prJob) { j.check(); j.forget(); j.github.SetPRText(7, eligible); j.restart(); j.check() }, ""},
		{"in a text Machinist wrote", func(j *prJob) { j.check(); j.forget(); j.restart(); j.check() }, confidence},
		{"nowhere", func(j *prJob) { j.check(); j.forget(); j.github.SetPRText(7, "Text"); j.restart(); j.check() }, tickets.UnknownHold},
		{"text cannot be read", func(j *prJob) {
			j.check()
			j.forget()
			j.github.FailOn("pulls/7", "gh: Not Found (HTTP 404)")
			j.restart()
			j.check()
			j.github.Recover()
		}, tickets.UnknownHold},
	} {
		t.Run(tc.name, func(t *testing.T) {
			j := newPRJob(t)
			j.work(held)
			tc.set(j)
			if tc.want != "" {
				if got := j.ticket().MergeHold.Reason; !strings.Contains(got, tc.want) {
					t.Fatalf("hold = %q, want %q", got, tc.want)
				}
			}
			j.rerun()
			j.work(clean)
			j.check()
			j.wantMerged(tc.want == "")
		})
	}
	t.Run("a watch without a hold, and a text that cannot be read", func(t *testing.T) {
		j := newPRJob(t)
		j.work(clean)
		j.forget()
		j.github.FailOn("pulls/7", "gh: Not Found (HTTP 404)")
		j.check()
		j.wantMerged(false)
	})
	t.Run("a run was going on", func(t *testing.T) {
		j := newPRJob(t)
		j.work(held)
		j.check()
		j.rerun()
		j.start()
		j.forget()
		j.restart()
		j.finish(tickets.RunSucceeded, &clean)
		j.check()
		j.wantMerged(false)
	})
}

func TestOnlyASignedInPersonCanMerge(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	for name, token := range map[string]string{
		"no token": "", "full token": j.token, "operator": j.newToken(t, "agent", tickets.RoleOperator),
		"runner": j.newToken(t, "runner-9", tickets.RoleRunner), "run scope": j.newScopedToken(t, "job", tickets.ScopeRun),
	} {
		response, _ := j.call(t, http.MethodPost, "/machinist/jobs/"+j.id+"/merge", token, map[string]string{"head_sha": reviewedSHA})
		if response.StatusCode != http.StatusForbidden && response.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s: status = %d", name, response.StatusCode)
		}
	}
	j.check()
	j.wantMerged(false)
	j.wantView(true, "held: ", "")
	j.press()
	j.check()
	j.wantMerged(true)
	j.wantView(false, "merged", "runner-1")
}

func TestTheMergeButtonLiftsEveryHold(t *testing.T) {
	j := newPRJob(t)
	j.server.engine.AutoMerge = false
	j.github.SetPRText(7, "**Overall: 55% (Low)** — Held for human review\n\nText\n")
	j.github.SetLabels(7, "hold")
	j.github.SetView(7, view(reviewedSHA, "baseRefName", "launch/checkout"))
	request := held
	request.Base = "launch/checkout"
	j.work(request)
	j.check()
	if j.ticket().Shipping != "" {
		t.Fatal("the wait for the checks should have ended")
	}
	// Nothing had looked for the label, so the page did not show it.
	if status, body := j.merge(reviewedSHA); status != http.StatusConflict || !strings.Contains(body, "the pull request has the label") {
		t.Fatalf("merge = %d: %s", status, body)
	}
	j.wantView(true, "held: "+confidence+"; the pull request has the label", "")
	j.press()
	j.check()
	j.wantMerged(true)
	if text := j.github.PRText(7); !strings.HasPrefix(text, "**Overall:** Auto-merge eligible. runner-1 approved merging aaaaaaa.\n\nText") {
		t.Fatalf("text = %q", text)
	}
}

func TestTheMergeButtonNeverSkipsCI(t *testing.T) {
	for name, tc := range map[string]struct {
		view   map[string]any
		checks []map[string]string
	}{
		"draft":    {view(reviewedSHA, "isDraft", true), []map[string]string{{"name": "test", "bucket": "pass"}}},
		"pending":  {view(reviewedSHA), []map[string]string{{"name": "test", "bucket": "pending"}}},
		"deferred": {view(reviewedSHA), []map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "Deferred / test", "bucket": "skipping"}}},
	} {
		t.Run(name, func(t *testing.T) {
			j := newPRJob(t)
			j.work(held)
			j.check()
			j.github.SetView(7, tc.view)
			j.github.SetChecks(tc.checks)
			j.press()
			j.check()
			j.wantMerged(false)
			j.wantView(false, "waiting for CI", "runner-1")
			j.restart()
			j.github.SetView(7, view(reviewedSHA))
			j.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
			j.check()
			j.wantMerged(true)
		})
	}
}

// When CI classified a draft and no merge queue was asked for, Approve and
// merge marks the draft ready on GitHub automatically after safety checks and
// waits for green CI before merging.
func TestTheMergeButtonMarksAnUnqueuedDraftReady(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	j.github.SetView(7, view(reviewedSHA, "isDraft", true, "body", "An ordinary description."))
	j.github.SetChecks([]map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "test", "bucket": "pending"}})
	j.press()
	if ready := j.github.MarkedReady(); len(ready) != 1 || ready[0] != "PR_7" {
		t.Fatalf("marked ready = %v, want [PR_7]", ready)
	}
	j.check()
	j.wantMerged(false)
	j.wantView(false, "waiting for CI", "runner-1")

	j.github.SetChecks([]map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "test", "bucket": "pass"}})
	j.check()
	j.wantMerged(true)
}

func TestTheMergeButtonReportsMarkReadyFailure(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	j.github.SetView(7, view(reviewedSHA, "isDraft", true, "body", "An ordinary description."))
	j.github.SetChecks([]map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "test", "bucket": "pass"}})
	j.github.FailMarkReady("GraphQL: Could not mark pull request ready")
	if status, body := j.merge(reviewedSHA); status != http.StatusBadGateway || !strings.Contains(body, "approval is saved") || !strings.Contains(body, "marked ready") {
		t.Fatalf("merge = %d: %s", status, body)
	}
	j.wantMerged(false)
	if j.ticket().MergeHold.Approval == nil {
		t.Fatal("expected approval to be saved even when MarkReady failed")
	}
}

// Feed CI classifies nothing, and its queue takes drafts that carry no marker.
// A person can approve a held one, also while a check of it is cancelled. It
// merges once the queue marks it ready and CI passes.
func TestTheMergeButtonAcceptsADraftItsQueueMayTake(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	j.github.SetView(7, view(reviewedSHA, "isDraft", true, "body", "An ordinary description."))
	j.github.SetChecks([]map[string]string{{"name": "route", "bucket": "skipping"}, {"name": "test", "bucket": "cancel"}})
	j.press()
	if ready := j.github.MarkedReady(); len(ready) != 0 {
		t.Fatalf("marked ready = %v, want none for queued draft", ready)
	}
	j.check()
	j.wantMerged(false)
	j.wantView(false, "waiting for CI", "runner-1")

	j.github.SetView(7, view(reviewedSHA))
	j.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
	j.check()
	j.wantMerged(true)
}

func TestAnApprovalCoversOnlyTheCodeThePersonSaw(t *testing.T) {
	approved := func(t *testing.T) *prJob {
		j := newPRJob(t)
		j.github.SetPRText(7, "**Overall: 55% (Low)** — Held for human review\n")
		j.work(held)
		j.check()
		j.github.SetView(7, view(reviewedSHA, "isDraft", true))
		j.press()
		j.check()
		return j
	}
	base := func(j *prJob) {
		w := &watchedPull{t: j.t, github: j.github}
		w.mergeMain(headSHA, reviewedSHA, mainSHA)
		w.change(reviewedSHA, "a.go", patch)
		w.change(headSHA, "a.go", patch)
		j.github.SetView(7, view(headSHA))
	}
	code := func(j *prJob) {
		j.github.SetCommit(headSHA, map[string]any{"sha": headSHA, "parents": []map[string]string{{"sha": reviewedSHA}}})
		j.github.SetView(7, view(headSHA))
	}
	t.Run("base update", func(t *testing.T) {
		j := approved(t)
		base(j)
		j.restart()
		j.check()
		j.check()
		j.wantMerged(true)
	})
	t.Run("a person pushes", func(t *testing.T) {
		j := approved(t)
		code(j)
		j.check()
		j.check()
		j.wantMerged(false)
		j.wantView(true, "held: "+confidence, "")
		j.wantHeldText("critical risk axis detected")
	})
	for name, merges := range map[string]bool{"agent changes the code": false, "agent only merges the base": true} {
		t.Run(name, func(t *testing.T) {
			j := approved(t)
			j.rerun()
			j.start()
			if merges {
				base(j)
			} else {
				code(j)
			}
			// A new hold must not outrank the approval while the code is the same.
			request := held
			request.Head = headSHA
			j.finish(tickets.RunSucceeded, &request)
			j.check()
			j.check()
			j.wantMerged(merges)
			if !merges {
				j.wantView(true, "held: "+confidence, "")
			}
		})
	}
}

func TestTheMergeButtonRefuses(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	refused := func(want string) {
		t.Helper()
		if status, body := j.merge(reviewedSHA); status != http.StatusConflict || !strings.Contains(body, want) {
			t.Fatalf("merge = %d: %s; want 409 with %q", status, body, want)
		}
	}
	j.github.SetView(7, view(headSHA))
	refused("changed after this page was loaded and is now at ccccccc")
	if got := j.getJob(t, j.id).HeadSHA; got != headSHA {
		t.Fatalf("head_sha = %q", got)
	}
	j.github.SetView(7, view(reviewedSHA, "state", "CLOSED"))
	refused("already closed")
	j.github.SetView(7, view(reviewedSHA))
	j.rerun()
	refused("the job is still running")
	j.wantView(false, "cannot merge: the job is still running", "")
	if j.ticket().MergeHold.Approval != nil {
		t.Fatal("a refused merge stored an approval")
	}
}

func TestTheMergeButtonDoesNotLiftAHoldThePersonDidNotSee(t *testing.T) {
	t.Run("merge confidence", func(t *testing.T) {
		j := newPRJob(t)
		j.github.SetView(7, view(reviewedSHA, "isDraft", true))
		j.work(clean)
		seen := j.ticket().MergeState
		j.rerun()
		j.work(held)
		if status, body := j.mergeSeeing(reviewedSHA, seen); status != http.StatusConflict || !strings.Contains(body, confidence) {
			t.Fatalf("merge = %d: %s", status, body)
		}
		j.wantView(true, "held: "+confidence, "")
		j.press()
		j.wantView(false, "waiting for CI", "runner-1")
	})
	t.Run("label", func(t *testing.T) {
		j := newPRJob(t)
		j.work(held)
		j.check()
		seen := j.ticket().MergeState
		j.github.SetLabels(7, "hold")
		if status, body := j.mergeSeeing(reviewedSHA, seen); status != http.StatusConflict || !strings.Contains(body, "has the label") {
			t.Fatalf("merge = %d: %s", status, body)
		}
		j.github.SetLabels(7)
		j.check()
		j.wantView(true, "held: "+confidence, "")
		if state := j.ticket().MergeState; state != seen {
			t.Fatalf("state after the label is gone = %q", state)
		}
	})
}

// The release before this one recorded no base branch, neither in its runners
// nor in its database.
func TestJobsFromBeforeTheUpdateGoOn(t *testing.T) {
	t.Run("old runner", func(t *testing.T) {
		j := newPRJob(t)
		request := clean
		request.Base = ""
		j.work(request)
		j.check()
		j.wantMerged(true)
	})
	for name, tc := range map[string]struct {
		watch  string
		merges bool
	}{
		"stored watch":          {`{"since":"2026-12-31T00:00:00Z","head":"` + reviewedSHA + `"}`, true},
		"stored watch, held":    {`{"hold":"Merge Confidence 2/5","since":"2026-12-31T00:00:00Z","head":"` + reviewedSHA + `"}`, false},
		"stored watch, no head": {`{"since":"2026-12-31T00:00:00Z"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			j := newPRJob(t)
			j.work(clean)
			db, err := sql.Open("sqlite", j.path)
			if err != nil {
				t.Fatal(err)
			}
			defer db.Close()
			if _, err := db.ExecContext(t.Context(), "UPDATE tickets SET shipping=?, merge_hold='' WHERE id=?", tc.watch, j.id); err != nil {
				t.Fatal(err)
			}
			j.github.SetPRText(7, eligible)
			j.github.SetBranchPRs(j.ticket().Branch(), []map[string]any{{"number": 7, "state": "OPEN", "headRefOid": reviewedSHA}})
			j.restart()
			j.check()
			j.wantMerged(tc.merges)
			if tc.merges {
				return
			}
			j.wantView(true, "held: ", "")
			// The page offers the button only with a head to send back.
			if head := j.getJob(t, j.id).HeadSHA; head != reviewedSHA {
				t.Fatalf("head_sha = %q", head)
			}
			j.press()
			j.check()
			j.wantMerged(true)
		})
	}
}

// The run publishes a held score and ends before its merge step.
func TestAHoldPublishedByARunThatDidNotFinishIsKept(t *testing.T) {
	inText := "**Overall: 55% (Low)** — Held for human review\n"
	for _, end := range []string{tickets.RunFailed, tickets.RunTimedOut} {
		for _, checked := range []bool{false, true} {
			t.Run(end+map[bool]string{true: "/checked"}[checked], func(t *testing.T) {
				j := newPRJob(t)
				j.start()
				j.github.SetPRText(7, inText)
				j.finish(end, nil)
				if checked {
					j.check()
				}
				j.rerun()
				j.check()
				j.github.SetPRText(7, eligible)
				j.work(clean)
				j.check()
				j.check()
				j.wantMerged(false)
				j.wantView(true, "held: ", "")
			})
		}
	}
}

func TestAReplacementOfAnOpenPullRequestKeepsItsHold(t *testing.T) {
	replace := func(j *prJob) {
		j.github.SetBranchPR(j.ticket().Branch(), 8, "OPEN", false)
		j.github.SetView(8, view(reviewedSHA, "number", 8))
		j.github.SetPRText(8, eligible)
	}
	t.Run("by a rerun", func(t *testing.T) {
		j := newPRJob(t)
		j.work(held)
		j.check()
		j.rerun()
		j.start()
		replace(j)
		j.finish(tickets.RunSucceeded, &clean)
		j.check()
		j.check()
		j.wantMerged(false)
		j.wantView(true, "held: "+confidence, "")
	})
	t.Run("between runs", func(t *testing.T) {
		j := newPRJob(t)
		j.github.SetView(7, view(reviewedSHA, "isDraft", true))
		j.work(held)
		j.check()
		replace(j)
		j.check()
		j.check()
		j.wantMerged(false)
		j.wantView(true, "held: "+confidence, "")
	})
}

func TestAHoldOutlivesACheckpointRetry(t *testing.T) {
	j := newPRJob(t)
	loaded := &factory.Factory{Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "work", Run: "true"}, {Name: "review", Run: "true"}}}}}
	j.server.factory, j.server.engine.Factory = loaded, loaded
	j.work(held)
	j.check()
	j.rerun()
	j.start()
	completion := protocol.Completion{State: tickets.RunFailed, Error: "review exit 1", FailedStep: "review", Checkpoint: &protocol.Checkpoint{FailedStep: "review", HeadSHA: "1111111", ControlFiles: map[string]string{"review.json": "{}"}}}
	if response, body := j.call(t, http.MethodPost, "/api/v1/runs/"+j.run+"/complete", j.token, completion); response.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", response.StatusCode, body)
	}
	if response, body := j.call(t, http.MethodPost, "/machinist/jobs/"+j.id+"/rerun", j.token, map[string]string{"from_step": "review"}); response.StatusCode != http.StatusOK {
		t.Fatalf("rerun from the checkpoint = %d: %s", response.StatusCode, body)
	}
	j.github.SetPRText(7, eligible)
	j.work(clean)
	j.check()
	j.check()
	j.wantMerged(false)
	j.wantView(true, "held: "+confidence, "")
}

func TestTheMergeButtonNamesEveryHoldLabel(t *testing.T) {
	j := newPRJob(t)
	if response, body := j.call(t, http.MethodPost, "/machinist/jobs/"+j.id+"/cancel", j.token, nil); response.StatusCode >= 300 {
		t.Fatalf("cancel = %d: %s", response.StatusCode, body)
	}
	created, _, err := j.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "github", Origin: "github", SourceURL: tickets.GitHubIssueURL("owner/repo", sourceIssue), Repo: "owner/repo", Title: "Fix", Body: "Fix it", Agent: "default", CreatedBy: "github", SourceKey: "github:1"})
	if err != nil {
		t.Fatal(err)
	}
	j.id = created.ID
	j.github.SetBranchPR(j.ticket().Branch(), 7, "OPEN", false)
	j.github.SetLabels(7, "hold")
	j.github.SetLabels(sourceIssue)
	j.work(clean)
	j.check()
	seen := j.ticket().MergeState
	if !strings.HasPrefix(seen, "held: the pull request has the label") {
		t.Fatalf("state = %q", seen)
	}
	j.github.SetLabels(sourceIssue, "hold")
	if status, body := j.mergeSeeing(reviewedSHA, seen); status != http.StatusConflict || !strings.Contains(body, "issue owner/repo#") {
		t.Fatalf("merge = %d: %s", status, body)
	}
	j.check()
	j.wantView(true, "held: the pull request has the label \"hold\"; issue owner/repo#", "")
	j.press()
	j.check()
	j.wantMerged(true)
}

func TestAHoldLabelThatStaysIsReported(t *testing.T) {
	j := newPRJob(t)
	j.work(held)
	j.check()
	j.github.SetLabels(7, "hold")
	_, _ = j.merge(reviewedSHA) // Shows the label.
	j.github.FailOn("labels/hold", "gh: Forbidden (HTTP 403)")
	if status, body := j.merge(reviewedSHA); status != http.StatusBadGateway || !strings.Contains(body, "hold label could not be removed") {
		t.Fatalf("merge = %d: %s", status, body)
	}
	j.check()
	j.wantMerged(false)
	j.wantView(false, "held: the pull request has the label", "runner-1")
	j.github.Recover()
	j.press()
	j.check()
	j.wantMerged(true)
}

// The job page reads the pull request's text, and an answer to it is refused
// once it was written about another pull request.
func TestPRTextAndAnswerNameThePullRequest(t *testing.T) {
	j := newPRJob(t)
	j.github.SetPRText(7, "## Summary\n\nRows are ordered.")
	j.work(protocol.Ship{})
	path := "/api/v1/tickets/" + j.id
	if resp, body := j.call(t, http.MethodGet, path+"/pr-text", j.token, nil); resp.StatusCode != http.StatusOK || !strings.Contains(string(body), "Rows are ordered.") {
		t.Fatalf("pr-text = %d: %s", resp.StatusCode, body)
	}
	if resp, body := j.call(t, http.MethodPost, path+"/rerun", j.token, map[string]any{"comment": "Yes.", "pr_number": 6}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("rerun = %d: %s", resp.StatusCode, body)
	}
	// An answer stays readable beside the text, which may still ask.
	said := "The question was: Who ends it?\nMy answer: The firm."
	if resp, body := j.call(t, http.MethodPost, path+"/rerun", j.token, map[string]any{"comment": said, "pr_number": 7}); resp.StatusCode != http.StatusOK {
		t.Fatalf("answer = %d: %s", resp.StatusCode, body)
	}
	if _, body := j.call(t, http.MethodGet, path+"/pr-text", j.token, nil); !strings.Contains(string(body), `"answers":[{"question":"Who ends it?","answer":"The firm."}]`) {
		t.Fatalf("pr-text = %s", body)
	}
	j.work(protocol.Ship{})
	// Closed without merging, it would be replaced too.
	j.github.SetBranchPR(j.ticket().Branch(), 7, "CLOSED", false)
	j.check()
	if state := j.ticket().PRState; state != tickets.PRClosed {
		t.Fatalf("pr state = %q", state)
	}
	if resp, body := j.call(t, http.MethodPost, path+"/rerun", j.token, map[string]any{"comment": "Yes.", "pr_number": 7}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("rerun = %d: %s", resp.StatusCode, body)
	}
}

// A later clean run does not know the earlier hold, so its result must not say
// that the pull request merges by itself.
func TestResultOfAHeldPullRequestSaysItStaysOpen(t *testing.T) {
	j := newPRJob(t)
	gate := clean
	gate.MergeGateDecision, gate.MergeGateRisk, gate.MergeGateReason = ship.GateHumanReview, ship.RiskHigh, "Migration."
	j.work(gate)
	j.check()
	j.rerun()
	j.start()
	again := clean
	j.finish(tickets.RunSucceeded, &again, "Merges once its checks pass: https://github.com/o/r/pull/7")
	path := "/api/v1/tickets/" + j.id
	_, body := j.call(t, http.MethodGet, path, j.token, nil)
	if !strings.Contains(string(body), "Stays open until you approve it: https://github.com/o/r/pull/7") || strings.Contains(string(body), "Merges once its checks pass: ") {
		t.Fatalf("job = %s", body)
	}
	j.check()
	j.wantMerged(false)
}

// Without a hold the runner's sentence is true and stays.
func TestResultOfAnUnheldPullRequestSaysItMerges(t *testing.T) {
	j := newPRJob(t)
	j.start()
	again := clean
	j.finish(tickets.RunSucceeded, &again, "Merges once its checks pass: https://github.com/o/r/pull/7")
	_, body := j.call(t, http.MethodGet, "/api/v1/tickets/"+j.id, j.token, nil)
	if !strings.Contains(string(body), "Merges once its checks pass: https://github.com/o/r/pull/7") || strings.Contains(string(body), "Stays open until") {
		t.Fatalf("job = %s", body)
	}
}
