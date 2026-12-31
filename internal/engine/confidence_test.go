package engine

import (
	"reflect"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// Merge Confidence is stored with its run, and an invalid one is dropped
// without failing the job.
func TestCompleteStoresMergeConfidence(t *testing.T) {
	for _, percent := range []int{90, 900} {
		e := newEngine(t)
		newTicket(t, e, "api")
		request := assignRun(t, e)
		confidence := &protocol.Confidence{Percent: percent, Band: "high", Hold: new(bool)}
		ok := protocol.ConfidenceAxis{Score: 5, Status: "ok", Reason: "Fine."}
		confidence.Axes.BlastRadius, confidence.Axes.Drift, confidence.Axes.Reversibility, confidence.Axes.Security, confidence.Axes.Performance = ok, ok, ok, ok, ok
		completion := protocol.Completion{State: tickets.RunFailed, Error: "boom", Confidence: confidence}
		if err := e.Complete(t.Context(), request.RunID, completion); err != nil {
			t.Fatal(err)
		}
		run, err := e.Store.Run(t.Context(), request.RunID)
		if err != nil {
			t.Fatal(err)
		}
		if stored := run.Confidence != nil; stored != (percent == 90) {
			t.Fatalf("percent %d: confidence = %+v", percent, run.Confidence)
		}
		if run.Confidence != nil && !reflect.DeepEqual(run.Confidence, confidence) {
			t.Fatalf("confidence = %+v", run.Confidence)
		}
	}
}
