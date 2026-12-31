package runner

import (
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

// A retry must not restore an earlier run's Merge Confidence as its own. The
// confidence step's hold reaches the merge in review.json, which it keeps.
func TestCheckpointKeepsTheHoldButNotTheConfidence(t *testing.T) {
	bare := initBareRemote(t)
	result, _ := run(t, stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "confidence", Run: `echo '{"verdict":"human_decision_needed"}' > "$MACHINIST_DIR/review.json"; echo '{}' > "$MACHINIST_DIR/confidence.json"`},
		Step{Name: "publish", Run: "exit 1"},
	))
	if result.Checkpoint == nil {
		t.Fatalf("result = %+v", result)
	}
	files := result.Checkpoint.ControlFiles
	if _, restored := files[protocol.ConfidenceFile]; restored || files["review.json"] == "" {
		t.Fatalf("control files = %v", files)
	}
}
