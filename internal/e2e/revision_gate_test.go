package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

const revisionPollPath = "/api/v1/runners/poll"

type revisionGateView struct {
	Kind    string `json:"kind"`
	Step    string `json:"step"`
	RunID   string `json:"run_id"`
	Details string `json:"details"`
}

type revisionRoundView struct {
	Round    int    `json:"round"`
	Head     string `json:"head"`
	Verdict  string `json:"verdict"`
	Findings []struct {
		Text string `json:"text"`
	} `json:"findings"`
}

func startRevisionGate(t *testing.T, acceptAt int, staleReview bool) (*system, tickets.Ticket) {
	t.Helper()
	return startRevisionGateFixture(t, acceptAt, staleReview, "", "")
}

func startRevisionGateFixture(t *testing.T, acceptAt int, staleReview bool, publishAfterAccepted, reviewAfterReport string, reviseOverride ...string) (*system, tickets.Ticket) {
	t.Helper()
	s := startWith(t, options{manualRunner: true, factory: func(t *testing.T, dir string) {
		setPipeline(t, dir, "review-pair", `description: Two independent reviews before asking to continue.
steps:
  - name: checkout
    run: checkout.sh
  - name: implement
    run: printf '1\n' > revision.txt && git add revision.txt && git commit -qm implement
  - name: review
    run: pair-review.sh
  - name: revise
    run: pair-revise.sh
    revision_gate: true
  - name: publish
    run: pair-publish.sh
`)
		writeFile(t, filepath.Join(dir, "scripts", "pair-publish.sh"), `#!/bin/sh
set -eu
test "$(machinist verdict)" = accepted
`+publishAfterAccepted+`
printf 'Acceptance reached\n' > "$MACHINIST_DIR/result.md"
`, 0o700)
		// Fake the reviewer only; its reports describe the actual checked-out commit.
		writeFile(t, filepath.Join(dir, "scripts", "pair-review.sh"), fmt.Sprintf(`#!/bin/sh
set -eu
round=$(cat revision.txt)
head=$(git rev-parse HEAD)
if [ %t = true ] && [ "$round" -eq 2 ]; then head=$(git rev-parse HEAD^); fi
verdict=revision_needed
findings=$(printf '[{"file":"revision.txt","line":1,"unambiguous":true,"addressed":false,"text":"Finding from review %%s"}]' "$round")
if [ "$round" -eq %d ]; then verdict=accepted; findings='[]'; fi
review=$(printf '{"head":"%%s","verdict":"%%s","summary":"Review %%s","findings":%%s}' "$head" "$verdict" "$round" "$findings")
printf '%%s\n' "$review" > "$MACHINIST_DIR/review.json"
history='{"rounds":['
if [ -f "$MACHINIST_DIR/review-rounds.json" ]; then
  history=$(sed 's/]}$//' "$MACHINIST_DIR/review-rounds.json"),
fi
printf '%%s{"round":%%s,%%s]}\n' "$history" "$round" "${review#?}" > "$MACHINIST_DIR/review-rounds.json"
`, staleReview, acceptAt)+reviewAfterReport, 0o700)
		revise := `#!/bin/sh
set -eu
round=$(cat revision.txt)
steps=1
if [ "${MACHINIST_REVISION_CONTINUATION:-}" = 1 ]; then
  test "$round" -gt 1
  grep -F "\"head\":\"$(git rev-parse HEAD)\"" "$MACHINIST_DIR/review.json" >/dev/null
  rm "$MACHINIST_DIR/review-rounds.json"
  steps=2
else
  test "$round" -eq 1
fi
while [ "$steps" -gt 0 ]; do
  if [ "$(machinist verdict)" = accepted ]; then exit 0; fi
  round=$((round + 1))
  printf '%s\n' "$round" > revision.txt
  git add revision.txt
  git commit -qm "Revision $round"
  pair-review.sh
  steps=$((steps - 1))
done
if [ "$(machinist verdict)" = accepted ]; then exit 0; fi
exit 75
`
		if len(reviseOverride) != 0 {
			revise = reviseOverride[0]
		}
		writeFile(t, filepath.Join(dir, "scripts", "pair-revise.sh"), revise, 0o700)
	}})
	return s, s.createTicketWithPipeline(t, "review-pair")
}

func pollRevisionRunner(t *testing.T, s *system, status int) runner.RunRequest {
	t.Helper()
	got, body := s.call(t, http.MethodPost, revisionPollPath, protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}, Probed: true, Kind: "local", Slots: 1})
	if got != status {
		t.Fatalf("poll runner: HTTP %d, want %d: %s", got, status, body)
	}
	var req runner.RunRequest
	if status == http.StatusOK {
		if err := json.Unmarshal(body, &req); err != nil || req.RunID == "" {
			t.Fatalf("invalid runner assignment: %s (%v)", body, err)
		}
	}
	return req
}

func runRevisionPair(t *testing.T, s *system, job tickets.Ticket, previous *protocol.Checkpoint) (runner.RunRequest, protocol.Completion) {
	t.Helper()
	s.waitForState(t, job.ID, tickets.StateWorking)
	// The server's tick is asynchronous; wait for the persisted queue entry,
	// never queue on the test's behalf.
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		runs, err := s.store.Runs(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) > 0 && runs[len(runs)-1].Status == tickets.RunQueued {
			break
		}
		select {
		case <-ctx.Done():
			t.Fatalf("run not queued for %s: %s", job.ID, s.log.String())
		case <-ticker.C:
		}
	}
	req := pollRevisionRunner(t, s, http.StatusOK)
	if req.TicketID != job.ID || req.Branch != job.Branch() {
		t.Fatalf("assignment job/branch = %s/%s, want %s/%s", req.TicketID, req.Branch, job.ID, job.Branch())
	}
	if previous != nil {
		if req.ResumeFromStep != "revise" || req.Checkpoint == nil || req.Checkpoint.HeadSHA != previous.HeadSHA ||
			req.Checkpoint.ControlFiles["review.json"] != previous.ControlFiles["review.json"] ||
			req.Checkpoint.ControlFiles["review-rounds.json"] != previous.ControlFiles["review-rounds.json"] {
			t.Fatalf("continuation lost the revise checkpoint: step=%q checkpoint=%+v", req.ResumeFromStep, req.Checkpoint)
		}
	}
	result := s.local.Execute(t.Context(), req)
	completion := protocol.Completion{State: string(result.State), Error: result.Error, Report: result.Report, Stages: result.Stages, Patch: result.Patch, Ship: result.Ship, Checkpoint: result.Checkpoint, FailedStep: result.FailedStep, GateStep: result.GateStep, GateDetails: result.GateDetails, Triggers: result.Triggers}
	postRevisionCompletion(t, s, req.RunID, completion, http.StatusNoContent)
	return req, completion
}

func postRevisionCompletion(t *testing.T, s *system, runID string, completion protocol.Completion, want int) {
	t.Helper()
	status, body := s.call(t, http.MethodPost, "/api/v1/runs/"+runID+"/complete", completion)
	if status != want {
		t.Fatalf("complete %s: HTTP %d, want %d: %s", runID, status, want, body)
	}
}

func decideRevisionGate(t *testing.T, s *system, id, action, runID string, want int) {
	t.Helper()
	body := map[string]string{}
	if runID != "" {
		body["run_id"] = runID
	}
	if status, reply := s.call(t, http.MethodPost, "/machinist/jobs/"+id+"/"+action, body); status != want {
		t.Fatalf("%s gate for %q: HTTP %d, want %d: %s", action, runID, status, want, reply)
	}
}

func readRevisionGate(t *testing.T, s *system, id string) revisionGateView {
	t.Helper()
	status, body := s.call(t, http.MethodGet, "/machinist/jobs/"+id, nil)
	var job struct {
		Gate revisionGateView `json:"gate"`
	}
	if err := json.Unmarshal(body, &job); err != nil || status != http.StatusOK {
		t.Fatalf("job detail: HTTP %d: %s (%v)", status, body, err)
	}
	return job.Gate
}

func assertRevisionPause(t *testing.T, s *system, job tickets.Ticket, req runner.RunRequest, done protocol.Completion, rounds int) {
	t.Helper()
	if done.State != tickets.RunWaiting || done.GateStep != "revise" || done.Checkpoint == nil || done.Checkpoint.FailedStep != "revise" {
		t.Fatalf("after %d reviews: want waiting at the revise checkpoint, got state=%q gate=%q checkpoint=%+v error=%q", rounds, done.State, done.GateStep, done.Checkpoint, done.Error)
	}
	s.waitForState(t, job.ID, tickets.StateWaiting)
	saved, err := s.store.RunCheckpoint(t.Context(), req.RunID)
	if err != nil {
		t.Fatalf("load pending review checkpoint: %v", err)
	}
	if saved.HeadSHA != done.Checkpoint.HeadSHA || saved.FailedStep != "revise" {
		t.Fatalf("pending checkpoint has step %q and HEAD %s, want revise and %s", saved.FailedStep, saved.HeadSHA, done.Checkpoint.HeadSHA)
	}
	gate := readRevisionGate(t, s, job.ID)
	if gate.Kind != "revision" || gate.Step != "revise" || gate.RunID != req.RunID {
		t.Fatalf("gate after %d reviews does not identify the paused run %s: %+v", rounds, req.RunID, gate)
	}
	var history struct {
		Rounds []revisionRoundView `json:"rounds"`
	}
	if err := json.Unmarshal([]byte(gate.Details), &history); err != nil || len(history.Rounds) != 2 {
		t.Fatalf("gate must show only reviews %d and %d: %q (%v)", rounds-1, rounds, gate.Details, err)
	}
	for i, review := range history.Rounds {
		number := rounds - 1 + i
		if review.Round != number || review.Head == "" || review.Verdict != "revision_needed" ||
			len(review.Findings) != 1 || review.Findings[0].Text != fmt.Sprintf("Finding from review %d", number) {
			t.Fatalf("wrong review %d in gate details: %+v", number, review)
		}
	}
	if history.Rounds[0].Head == history.Rounds[1].Head || done.Checkpoint.HeadSHA != history.Rounds[1].Head {
		t.Fatalf("each review must name a fresh commit; checkpoint %s, reviews %+v", done.Checkpoint.HeadSHA, history.Rounds)
	}
	for _, stage := range done.Stages {
		if stage.Name == "publish" && stage.State != protocol.StageSkipped {
			t.Fatalf("publish ran while revision findings were unresolved: %+v", stage)
		}
	}
	pollRevisionRunner(t, s, http.StatusNoContent)
}

func TestRevisionGateRepeatsAndStopsOnSameJob(t *testing.T) {
	s, job := startRevisionGate(t, 0, false)
	first, two := runRevisionPair(t, s, job, nil)
	assertRevisionPause(t, s, job, first, two, 2)
	decideRevisionGate(t, s, job.ID, "approve", "", http.StatusConflict)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusOK)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusConflict)

	second, four := runRevisionPair(t, s, job, two.Checkpoint)
	assertRevisionPause(t, s, job, second, four, 4)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusConflict)
	decideRevisionGate(t, s, job.ID, "deny", first.RunID, http.StatusConflict)
	postRevisionCompletion(t, s, first.RunID, two, http.StatusConflict)
	if gate := readRevisionGate(t, s, job.ID); gate.RunID != second.RunID {
		t.Fatalf("stale decisions or completion replaced the pending gate: %+v", gate)
	}
	decideRevisionGate(t, s, job.ID, "approve", second.RunID, http.StatusOK)

	third, six := runRevisionPair(t, s, job, four.Checkpoint)
	assertRevisionPause(t, s, job, third, six, 6)
	decideRevisionGate(t, s, job.ID, "deny", third.RunID, http.StatusOK)
	final := s.waitForState(t, job.ID, tickets.StateCancelled)
	if final.Gate == nil || final.Gate.Decision != tickets.GateDecisionDenied {
		t.Fatalf("stop recorded something other than a denial: %+v", final.Gate)
	}
	decideRevisionGate(t, s, job.ID, "approve", third.RunID, http.StatusConflict)
	status, body := s.call(t, http.MethodPost, "/machinist/jobs/"+job.ID+"/rerun", map[string]string{"from_step": "revise"})
	if status != http.StatusBadRequest {
		t.Fatalf("a denied review checkpoint must not authorize rerun: HTTP %d: %s", status, body)
	}
	pollRevisionRunner(t, s, http.StatusNoContent)

	runs, err := s.store.Runs(t.Context(), job.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(runs) != 3 {
		t.Fatalf("job must have exactly three attempts, got %+v", runs)
	}
	for i, wantID := range []string{first.RunID, second.RunID, third.RunID} {
		run := runs[i]
		if run.ID != wantID || run.Status != tickets.RunWaiting {
			t.Fatalf("run %d did not retain its pause: %+v", i+1, run)
		}
		data, err := json.Marshal(run.Report)
		if err != nil {
			t.Fatal(err)
		}
		var report struct {
			Gate   revisionGateView    `json:"gate"`
			Rounds []revisionRoundView `json:"review_rounds"`
		}
		if err := json.Unmarshal(data, &report); err != nil || report.Gate.RunID != wantID || len(report.Rounds) != 2 {
			t.Fatalf("run %d did not retain its review pair: %s (%v)", i+1, data, err)
		}
		want := []protocol.Completion{two, four, six}[i]
		for j, round := range report.Rounds {
			number := 2*i + j + 1
			if round.Round != number || round.Head == "" || round.Verdict != "revision_needed" ||
				len(round.Findings) != 1 || round.Findings[0].Text != fmt.Sprintf("Finding from review %d", number) {
				t.Fatalf("run %d has wrong historic review %d: %+v", i+1, number, round)
			}
		}
		if report.Rounds[1].Head != want.Checkpoint.HeadSHA || report.Rounds[0].Head == report.Rounds[1].Head {
			t.Fatalf("run %d did not retain the two reviewed heads: %+v", i+1, report.Rounds)
		}
	}
}

func TestRevisionGateAcceptedPublishRetryRestoresReviewedHead(t *testing.T) {
	// Fail the first publish then require the precise accepted review and
	// history on retry, without authorizing any further revision.
	firstPublish := filepath.Join(t.TempDir(), "publish-attempted")
	checkPublish := fmt.Sprintf(`
if [ ! -e %q ]; then touch %q; exit 1; fi
test -z "${MACHINIST_REVISION_CONTINUATION:-}"
grep -F "\"head\":\"$(git rev-parse HEAD)\"" "$MACHINIST_DIR/review.json" > /dev/null
grep -F "\"round\":3" "$MACHINIST_DIR/review-rounds.json" > /dev/null
`, firstPublish, firstPublish)
	s, job := startRevisionGateFixture(t, 3, false, checkPublish, "")
	first, two := runRevisionPair(t, s, job, nil)
	assertRevisionPause(t, s, job, first, two, 2)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusOK)
	_, failed := runRevisionPair(t, s, job, two.Checkpoint)
	s.waitForState(t, job.ID, tickets.StateFailed)
	if failed.FailedStep != "publish" || failed.Checkpoint == nil || failed.Checkpoint.HeadSHA == two.Checkpoint.HeadSHA {
		t.Fatalf("publish failure did not save the accepted commit: state=%s step=%s checkpoint=%+v", failed.State, failed.FailedStep, failed.Checkpoint)
	}
	status, body := s.call(t, http.MethodPost, "/machinist/jobs/"+job.ID+"/rerun", map[string]string{"from_step": "publish"})
	if status != http.StatusOK {
		t.Fatalf("rerun publish: HTTP %d: %s", status, body)
	}
	retry, completed := runRevisionPair(t, s, job, nil)
	if retry.ResumeFromStep != "publish" || retry.RevisionContinuation || completed.State != tickets.RunSucceeded {
		t.Fatalf("publish retry: resume=%q continuation=%t state=%s error=%s", retry.ResumeFromStep, retry.RevisionContinuation, completed.State, completed.Error)
	}
}

func TestRevisionGateRetryReviewsExistingTestedCommitAndFinishesApprovedBatch(t *testing.T) {
	testedHead := filepath.Join(t.TempDir(), "tested-head")
	revise := fmt.Sprintf(`#!/bin/sh
set -eu
revision=$(cat revision.txt)
commit_revision() {
  revision=$((revision+1))
  printf '%%s\n' "$revision" > revision.txt
  git add revision.txt
  git commit -qm "Revision $revision"
  grep -Fx "$revision" revision.txt >/dev/null
}
if [ "${MACHINIST_REVISION_REVIEW_RETRY:-}" = 1 ]; then
  test -z "${MACHINIST_REVISION_CONTINUATION:-}"
  test "$revision" = 4
  test "$(git rev-parse HEAD)" = "$(cat %[1]q)"
  grep -F '"round":3' "$MACHINIST_DIR/review-rounds.json" >/dev/null
  pair-review.sh
  proof="$MACHINIST_DIR/tests-first-proof.json"
  sed -E 's/,"pending_review":\{.*\}\}/,"pending_review":null}/' "$proof" > "$proof.next"
  mv "$proof.next" "$proof"
  exit 75
fi
if [ "${MACHINIST_REVISION_CONTINUATION:-}" != 1 ]; then
  test "$revision" = 1
  commit_revision
  pair-review.sh
  exit 75
fi
test "$revision" = 2
rm "$MACHINIST_DIR/review-rounds.json"
commit_revision
pair-review.sh
commit_revision
head=$(git rev-parse HEAD)
printf '%%s\n' "$head" > %[1]q
history_digest=$(shasum -a 256 "$MACHINIST_DIR/review-rounds.json")
printf '{"base":"%%s","test_commit":"%%s","branch":"%%s","verified_head":"%%s","pending_review":{"version":1,"head":"%%s","round":4,"start":3,"size":2,"history_sha256":"%%s","reviewer":"pair-review","reviser":"pair-revise"}}\n' \
  "$(git rev-parse HEAD~4)" "$(git rev-parse HEAD~3)" "$(git branch --show-current)" "$head" "$head" "${history_digest%%%% *}" > "$MACHINIST_DIR/tests-first-proof.json"
rm "$MACHINIST_DIR/review.json"
echo 'Independent reviewer temporarily unavailable' >&2
exit 1
`, testedHead)
	s, job := startRevisionGateFixture(t, 0, false, "", "", revise)
	first, paused := runRevisionPair(t, s, job, nil)
	assertRevisionPause(t, s, job, first, paused, 2)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusOK)

	failedRun, failed := runRevisionPair(t, s, job, paused.Checkpoint)
	s.waitForState(t, job.ID, tickets.StateFailed)
	headBytes, err := os.ReadFile(testedHead)
	if err != nil {
		t.Fatalf("read the tested revision's recorded HEAD: %v", err)
	}
	head := strings.TrimSpace(string(headBytes))
	if failed.State != tickets.RunFailed || failed.FailedStep != "revise" || failed.GateStep != "" ||
		!strings.Contains(failed.Error, "Independent reviewer temporarily unavailable") ||
		failed.Checkpoint == nil || failed.Checkpoint.HeadSHA != head || failed.Checkpoint.Revision {
		t.Fatalf("review failure should save the new tested HEAD %s as a retry, not a gate: state=%s step=%s gate=%s error=%s checkpoint=%+v",
			head, failed.State, failed.FailedStep, failed.GateStep, failed.Error, failed.Checkpoint)
	}
	saved, err := s.store.RunCheckpoint(t.Context(), failedRun.RunID)
	if err != nil || saved.HeadSHA != head {
		t.Fatalf("engine did not retain the failed review's exact tested HEAD %s: checkpoint=%+v error=%v", head, saved, err)
	}
	status, body := s.call(t, http.MethodPost, "/machinist/jobs/"+job.ID+"/rerun", map[string]string{"from_step": "revise"})
	if status != http.StatusOK {
		t.Fatalf("retry independent review: HTTP %d: %s", status, body)
	}
	retry, reviewed := runRevisionPair(t, s, job, nil)
	if retry.ResumeFromStep != "revise" || retry.RevisionContinuation || retry.Checkpoint == nil ||
		retry.Checkpoint.HeadSHA != head {
		t.Fatalf("retry must resume review at %s without reopening approval or revising again: %+v", head, retry)
	}
	assertRevisionPause(t, s, job, retry, reviewed, 4)
	if reviewed.Checkpoint.HeadSHA != head {
		t.Fatalf("the final review changed the tested HEAD: got %s, want %s", reviewed.Checkpoint.HeadSHA, head)
	}
}

func TestRevisionGateFailedReviewRetainsHistoryWithoutResult(t *testing.T) {
	afterReport := `
if [ "$round" -eq 2 ]; then
  echo 'The unresolved finding requires a human decision' >&2
  exit 1
fi
`
	s, job := startRevisionGateFixture(t, 0, false, "", afterReport)
	_, failed := runRevisionPair(t, s, job, nil)
	s.waitForState(t, job.ID, tickets.StateFailed)
	if failed.Report == nil || failed.Report.Outcome != protocol.OutcomeFailed ||
		!strings.Contains(failed.Report.Summary, "requires a human decision") || len(failed.Report.ReviewRounds) != 2 {
		t.Fatalf("review failure without result.md lost its diagnosis or reviewed rounds: %+v", failed.Report)
	}
}

func TestRevisionGateEarlyAcceptanceContinuesToPublish(t *testing.T) {
	s, job := startRevisionGate(t, 3, false)
	first, two := runRevisionPair(t, s, job, nil)
	assertRevisionPause(t, s, job, first, two, 2)
	decideRevisionGate(t, s, job.ID, "approve", first.RunID, http.StatusOK)
	_, accepted := runRevisionPair(t, s, job, two.Checkpoint)
	if accepted.State != tickets.RunSucceeded || accepted.Checkpoint != nil || accepted.Report == nil || strings.TrimSpace(accepted.Report.Summary) != "Acceptance reached" {
		t.Fatalf("accepted review 3 should end the batch and reach publish: %+v", accepted)
	}
	s.waitForState(t, job.ID, tickets.StateDone)
	pollRevisionRunner(t, s, http.StatusNoContent)
}

func TestRevisionGateRejectsReviewOfPreviousHead(t *testing.T) {
	s, job := startRevisionGate(t, 0, true)
	_, done := runRevisionPair(t, s, job, nil)
	if done.State != tickets.RunFailed || done.GateStep != "" || !strings.Contains(strings.ToLower(done.Error), "head") {
		t.Fatalf("review of an old HEAD must not open a continuation gate: %+v", done)
	}
	s.waitForState(t, job.ID, tickets.StateFailed)
	pollRevisionRunner(t, s, http.StatusNoContent)
}
