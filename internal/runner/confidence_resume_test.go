package runner

import "testing"

// A publish retried from its checkpoint writes the same pull request text, so
// it needs confidence.md, which says whether the job is held.
func TestAResumedPublishStillHasTheConfidenceText(t *testing.T) {
	bare := initBareRemote(t)
	request := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "confidence", Run: `echo '**Overall: 60%** Held' > "$MACHINIST_DIR/confidence.md"`},
		Step{Name: "publish", Run: "exit 1"},
	)
	failed, _ := run(t, request)
	if failed.Checkpoint == nil {
		t.Fatalf("result = %+v", failed)
	}
	request.ResumeFromStep, request.Checkpoint = "publish", failed.Checkpoint
	request.Steps[2].Run = `grep -q 'Overall: 60%' "$MACHINIST_DIR/confidence.md"`
	if resumed, _ := run(t, request); resumed.State != StateSucceeded {
		t.Fatalf("resumed = %+v", resumed)
	}
}
