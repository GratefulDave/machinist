package controlplane

import (
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// A pull request gets one full CI run, whatever merges before it.

var (
	ciPassed  = []map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "tests", "bucket": "pass"}}
	ciRunning = []map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "tests", "bucket": "pending"}}
	// ciAgain is a second CI run, whose tests are deferred or still running.
	ciAgain = []map[string]string{{"name": "Deferred / tests", "bucket": "skipping"}, {"name": "lint", "bucket": "pending"}}
)

func files(status string, names ...string) map[string]any {
	listed := []map[string]any{}
	for _, name := range names {
		listed = append(listed, map[string]any{"filename": strings.TrimSuffix(name, "!"), "status": "modified", "patch": "@@ -1 +1 @@\n+" + name})
	}
	return map[string]any{"status": status, "merge_base_commit": map[string]string{"sha": olderMain}, "files": listed}
}

// mergesMain makes commit a merge of main into onto. The pull request changed
// before; after the merge its change is after, where "a.go!" is another change
// to a.go. main changed theirs.
func (j *prJob) mergesMain(commit, onto, main string, before, after, theirs []string) {
	(&watchedPull{t: j.t, github: j.github}).mergeMain(commit, onto, main)
	j.github.SetCompare(main, reviewedSHA, files("diverged", before...))
	j.github.SetCompare(main, commit, files("ahead", after...))
	j.github.SetCompare(reviewedSHA, main, files("diverged", theirs...))
}

// conflict makes main conflict with the pull request, whose CI passed, and
// starts the agent that resolves it. It returns the agent's prompt.
func (j *prJob) conflict(head string) string {
	j.t.Helper()
	j.github.SetView(7, view(head, "mergeStateStatus", "DIRTY"))
	j.check()
	if got := j.ticket().State; got != tickets.StateWorking {
		j.t.Fatalf("no agent resolves the conflict: %s", got)
	}
	return j.start()
}

func (j *prJob) handsOver(head string) {
	j.t.Helper()
	request := clean
	request.Head = head
	j.finish(tickets.RunSucceeded, &request)
}

func newRepairedJob(t *testing.T) *prJob {
	j := newPRJob(t)
	j.server.engine.StewardRetries = 2
	j.github.SetChecks(ciPassed)
	return j
}

func (j *prJob) wantNoUpdate() {
	j.t.Helper()
	for _, call := range j.github.Calls() {
		if strings.Contains(call, "update-branch") {
			j.t.Fatalf("updated the branch: %s", call)
		}
	}
}

func TestAPullRequestBehindMainMergesAsItIs(t *testing.T) {
	j := newRepairedJob(t)
	j.work(clean)
	j.check()
	j.wantMerged(true)
	j.wantNoUpdate()
}

func TestAQueuesMergeOfMainNeedsNoSecondCIRun(t *testing.T) {
	j := newRepairedJob(t)
	j.github.SetChangelog(olderMain, "# Changelog\n")
	j.github.SetCompare("main", reviewedSHA, files("diverged", "CHANGELOG.md"))
	j.github.SetCompare(reviewedSHA, "main", files("diverged", "CHANGELOG.md"))
	j.github.SetView(7, view(reviewedSHA, "mergeStateStatus", "DIRTY"))
	j.work(clean)
	j.check()
	if got := j.ticket().State; got != tickets.StatePRReady {
		t.Fatalf("state = %s, want a wait for the queue", got)
	}
	j.mergesMain(headSHA, reviewedSHA, mainSHA, []string{"a.go"}, []string{"a.go"}, []string{"b.go"})
	j.github.SetChecks(ciAgain)
	j.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
	j.check()
	j.wantMerged(true)
}

func TestAConflictAnAgentResolvedNeedsNoSecondCIRun(t *testing.T) {
	for name, restart := range map[string]bool{"": false, "restart": true} {
		t.Run(name, func(t *testing.T) {
			j := newRepairedJob(t)
			j.work(clean)
			prompt := j.conflict(reviewedSHA)
			if !strings.Contains(prompt, "CI already passed on aaaaaaa and does not run in full again") {
				t.Fatalf("prompt = %s", prompt)
			}
			j.mergesMain(headSHA, reviewedSHA, mainSHA, []string{"a.go", "b.go"}, []string{"a.go!", "b.go"}, []string{"a.go"})
			j.handsOver(headSHA)
			if restart {
				j.restart()
			}
			j.github.SetChecks(ciAgain)
			// GitHub still requires a check, so the merge waits for that one.
			j.github.SetView(7, view(headSHA, "mergeStateStatus", "BLOCKED"))
			j.check()
			j.wantMerged(false)
			j.wantView(true, "waiting for CI", "")
			j.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
			j.check()
			j.wantMerged(true)
			j.wantNoUpdate()
		})
	}
}

func TestARequiredCheckMayTakeLongAfterAResolvedConflict(t *testing.T) {
	w := watchPull(t)
	w.watch.Head, w.watch.Green, w.watch.Covered = headSHA, reviewedSHA, headSHA
	w.github.SetView(7, view(headSHA, "mergeStateStatus", "BLOCKED"))
	w.github.SetChecks([]map[string]string{{"name": "classify", "bucket": "pass"}, {"name": "Deferred / tests", "bucket": "skipping"}})
	w.now = w.now.Add(time.Hour)
	w.want(ship.Waiting, "")
}

func TestAFailedCheckStopsAResolvedConflict(t *testing.T) {
	w := watchPull(t)
	w.watch.Head, w.watch.Green, w.watch.Covered = headSHA, reviewedSHA, headSHA
	w.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
	w.github.SetChecks([]map[string]string{{"name": "lint", "bucket": "fail"}})
	w.want(ship.CheckFailed, "lint")
}

func TestAnApprovedResolvedConflictNeedsNoSecondCIRun(t *testing.T) {
	j := newRepairedJob(t)
	j.work(held)
	j.conflict(reviewedSHA)
	j.mergesMain(headSHA, reviewedSHA, mainSHA, []string{"a.go"}, []string{"a.go!"}, []string{"a.go"})
	j.handsOver(headSHA)
	j.github.SetChecks(ciAgain)
	j.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
	j.check()
	j.wantMerged(false)
	if status, body := j.merge(headSHA); status != http.StatusOK {
		t.Fatalf("merge = %d: %s", status, body)
	}
	j.check()
	j.wantMerged(true)
}

func TestMainMovingAgainAfterAResolvedConflict(t *testing.T) {
	j := newRepairedJob(t)
	j.work(clean)
	j.conflict(reviewedSHA)
	j.mergesMain(middleSHA, reviewedSHA, mainSHA, []string{"a.go"}, []string{"a.go!"}, []string{"a.go"})
	j.handsOver(middleSHA)
	j.github.SetChecks(ciAgain)
	prompt := j.conflict(middleSHA)
	if !strings.Contains(prompt, "CI already passed on aaaaaaa") {
		t.Fatalf("prompt = %s", prompt)
	}
	newerMain := strings.Repeat("f", 40)
	j.mergesMain(headSHA, middleSHA, newerMain, []string{"a.go"}, []string{"a.go!"}, []string{"a.go"})
	j.handsOver(headSHA)
	j.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
	j.check()
	j.wantMerged(true)
}

func TestAChangeToThePullRequestItselfNeedsItsOwnCIRun(t *testing.T) {
	for name, push := range map[string]func(*prJob){
		"another file": func(j *prJob) {
			j.mergesMain(headSHA, reviewedSHA, mainSHA, []string{"a.go", "b.go"}, []string{"a.go!", "b.go!"}, []string{"a.go"})
		},
		"a file only main changed": func(j *prJob) {
			j.mergesMain(headSHA, reviewedSHA, mainSHA, []string{"a.go"}, []string{"a.go!", "c.go"}, []string{"a.go", "c.go"})
		},
		"a commit after the merge": func(j *prJob) {
			j.mergesMain(middleSHA, reviewedSHA, mainSHA, []string{"a.go"}, []string{"a.go!"}, []string{"a.go"})
			j.github.SetCommit(headSHA, map[string]any{"sha": headSHA, "parents": []map[string]string{{"sha": middleSHA}}})
		},
	} {
		t.Run(name, func(t *testing.T) {
			j := newRepairedJob(t)
			j.work(clean)
			j.conflict(reviewedSHA)
			push(j)
			j.handsOver(headSHA)
			j.github.SetView(7, view(headSHA, "mergeStateStatus", "UNSTABLE"))
			for _, checks := range [][]map[string]string{ciAgain, ciRunning} {
				j.github.SetChecks(checks)
				j.check()
				j.wantMerged(false)
			}
			j.github.SetChecks(ciPassed)
			j.check()
			j.wantMerged(true)
		})
	}
}

func TestAConflictWaitsForTheRunningCIRun(t *testing.T) {
	j := newRepairedJob(t)
	j.github.SetChecks(ciRunning)
	j.github.SetView(7, view(reviewedSHA, "mergeStateStatus", "DIRTY"))
	j.work(clean)
	j.check()
	if got := j.ticket().State; got != tickets.StatePRReady {
		t.Fatalf("state = %s, want a wait for CI", got)
	}
	j.github.SetChecks(ciPassed)
	j.conflict(reviewedSHA)
}

func TestAConflictTheAgentCannotResolveStopsOnlyItsPullRequest(t *testing.T) {
	j := newRepairedJob(t)
	j.work(clean)
	j.conflict(reviewedSHA)
	completion := protocol.Completion{State: tickets.RunFailed, Error: "type check failed after the merge"}
	if response, body := j.call(t, http.MethodPost, "/api/v1/runs/"+j.run+"/complete", j.token, completion); response.StatusCode != http.StatusNoContent {
		t.Fatalf("complete = %d: %s", response.StatusCode, body)
	}
	j.check()
	if got := j.ticket().State; got != tickets.StateFailed {
		t.Fatalf("state = %s", got)
	}
	entries, err := j.store.Entries(t.Context(), j.id)
	if err != nil || !strings.Contains(entries[len(entries)-1].Body, "type check failed after the merge") {
		t.Fatalf("the job does not say why: %v, %+v", err, entries)
	}
	next, _, err := j.store.CreateTicket(t.Context(), tickets.NewTicket{Source: "run", Repo: "owner/repo", Title: "Next", Body: "Next", Agent: "default", CreatedBy: "alice", SourceKey: "run:next"})
	if err != nil {
		t.Fatal(err)
	}
	j.id = next.ID
	j.github.SetBranchPR(j.ticket().Branch(), 8, "OPEN", false)
	j.github.SetView(8, view(reviewedSHA, "number", 8))
	j.work(clean)
	j.check()
	j.wantMerged(true)
}

func TestNothingMergesWhileMainIsBroken(t *testing.T) {
	run := func(id int, status, conclusion string) map[string]any {
		return map[string]any{"name": "CI", "workflow_id": id, "event": "push", "status": status, "conclusion": conclusion, "head_sha": mainSHA, "html_url": "https://ci/main"}
	}
	red := run(1, "completed", "failure")
	deferred := run(1, "completed", "success")
	deferred["id"] = 5
	broken := func(t *testing.T, main ...map[string]any) *prJob {
		j := newRepairedJob(t)
		j.github.SetRuns(map[string]any{"name": "CI", "workflow_id": 1, "event": "pull_request", "status": "completed", "conclusion": "success"})
		j.github.SetBaseRuns(main...)
		j.github.SetJobs(5, map[string]string{"name": "classify", "conclusion": "success"}, map[string]string{"name": "Deferred / tests", "conclusion": "skipped"})
		j.github.SetCompare(mainSHA, reviewedSHA, files("diverged"))
		j.work(clean)
		j.check()
		return j
	}
	t.Run("a person merges", func(t *testing.T) {
		j := broken(t, red)
		j.wantMerged(false)
		j.press()
		j.check()
		j.wantMerged(true)
	})
	for name, tc := range map[string]struct {
		main   []map[string]any
		merges bool
	}{
		"red":                             {[]map[string]any{red}, false},
		"red with a newer run going":      {[]map[string]any{run(1, "in_progress", ""), red}, false},
		"red with a newer cancelled run":  {[]map[string]any{run(1, "completed", "cancelled"), red}, false},
		"red, then its tests deferred":    {[]map[string]any{run(1, "in_progress", ""), deferred, red}, false},
		"green, then its tests deferred":  {[]map[string]any{deferred, run(1, "completed", "success"), red}, true},
		"green after red":                 {[]map[string]any{run(1, "completed", "success"), red}, true},
		"another workflow failed on main": {[]map[string]any{run(2, "completed", "failure")}, true},
	} {
		t.Run(name, func(t *testing.T) {
			j := broken(t, tc.main...)
			j.wantMerged(tc.merges)
			if tc.merges {
				return
			}
			j.wantView(true, "held: CI failed on main: https://ci/main", "")
			// The pull request that repairs main contains the broken commit.
			j.github.SetCompare(mainSHA, reviewedSHA, files("ahead"))
			j.check()
			j.wantMerged(true)
		})
	}
}
