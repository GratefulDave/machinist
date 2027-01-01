package engine

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

const confidenceRevisionStep = "revise"

type confidenceReviewRound struct {
	Round int    `json:"round"`
	Head  string `json:"head"`
	ship.Review
	Risk            json.RawMessage `json:"risk,omitempty"`
	ReviewerVerdict string          `json:"reviewer_verdict,omitempty"`
}

func confidenceRisk(head string, security int) json.RawMessage {
	return json.RawMessage(fmt.Sprintf(`{"head":%q,"axes":{
		"blast_radius":{"score":1,"reason":"One package"},
		"reversibility":{"score":5,"reason":"One commit to revert"},
		"security":{"score":%d,"reason":"Permission checks need verification"},
		"performance":{"score":5,"reason":"No additional requests"},
		"drift":{"score":1,"reason":"Follows the existing interface"}
	}}`, head, security))
}

func confidenceHoldRound(number int) confidenceReviewRound {
	head := strings.Repeat(fmt.Sprintf("%x", number), 40)
	return confidenceReviewRound{
		Round: number, Head: head,
		Review: ship.Review{Verdict: ship.HumanDecisionNeeded, Summary: "Permission checks need verification", Findings: []ship.Finding{}},
		Risk: confidenceRisk(head, 2), ReviewerVerdict: ship.Accepted,
	}
}

func actionableConfidenceRound(number int) confidenceReviewRound {
	r := confidenceHoldRound(number)
	r.Review = ship.Review{
		Verdict:  ship.RevisionNeeded,
		Summary:  "One reproducible failure",
		Findings: []ship.Finding{{File: "access.go", Line: 42, Unambiguous: true, Text: "Handle the denied request before returning the data"}},
	}
	r.Risk, r.ReviewerVerdict = nil, ""
	return r
}

func confidenceCheckpoint(t *testing.T, rounds ...confidenceReviewRound) *protocol.Checkpoint {
	t.Helper()
	encode := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	latest := rounds[len(rounds)-1]
	return &protocol.Checkpoint{
		Revision: true, FailedStep: confidenceRevisionStep, HeadSHA: latest.Head,
		BaseSHA: strings.Repeat("0", 40), Patch: []byte("opaque exact-head bundle"),
		ControlFiles: map[string]string{
			protocol.ReviewRoundsFile: encode(map[string]any{"rounds": rounds}),
			ship.ReviewFile: encode(struct {
				Head string `json:"head"`
				ship.Review
			}{latest.Head, latest.Review}),
			"risk.json": string(latest.Risk),
		},
	}
}

func TestValidateRevisionCheckpointAcceptsRepeatedConfidenceHolds(t *testing.T) {
	var prior *protocol.Checkpoint
	for _, batch := range [][]int{{1}, {2, 3}, {4, 5}} {
		t.Run(fmt.Sprint(batch), func(t *testing.T) {
			var records []confidenceReviewRound
			for _, n := range batch {
				if n == 4 {
					records = append(records, actionableConfidenceRound(n))
				} else {
					records = append(records, confidenceHoldRound(n))
				}
			}
			cp := confidenceCheckpoint(t, records...)
			got, err := runner.ValidateRevisionCheckpoint(cp, prior, confidenceRevisionStep, cp.ControlFiles[protocol.ReviewRoundsFile])
			if err != nil || len(got) != len(batch) {
				t.Errorf("validate rounds %v: got %d rounds and %v", batch, len(got), err)
			}
			prior = cp
		})
	}
}

func TestValidateRevisionCheckpointRefusesUnprovenConfidenceHolds(t *testing.T) {
	prior := confidenceCheckpoint(t, confidenceHoldRound(1))
	for _, tc := range []struct {
		name   string
		mutate func(*confidenceReviewRound)
		edit   func(*protocol.Checkpoint)
	}{
		{name: "ordinary human decision", mutate: func(r *confidenceReviewRound) { r.Risk, r.ReviewerVerdict = nil, "" }},
		{name: "human decision with incidental critical risk", mutate: func(r *confidenceReviewRound) { r.ReviewerVerdict = ship.HumanDecisionNeeded }},
		{name: "caution is not 55 percent", mutate: func(r *confidenceReviewRound) { r.Risk = confidenceRisk(r.Head, 3) }},
		{name: "consistent but stale risk", mutate: func(r *confidenceReviewRound) { r.Risk = confidenceRisk(strings.Repeat("2", 40), 2) }},
		{name: "invalid axis score", mutate: func(r *confidenceReviewRound) { r.Risk = confidenceRisk(r.Head, 0) }},
		{name: "malformed checkpoint risk", edit: func(cp *protocol.Checkpoint) { cp.ControlFiles["risk.json"] = `{"head":` }},
		{name: "mismatched checkpoint risk", edit: func(cp *protocol.Checkpoint) { cp.ControlFiles["risk.json"] = string(confidenceRisk(cp.HeadSHA, 1)) }},
		{name: "replayed round number", mutate: func(r *confidenceReviewRound) { r.Round-- }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			latest := confidenceHoldRound(3)
			if tc.mutate != nil {
				tc.mutate(&latest)
			}
			cp := confidenceCheckpoint(t, actionableConfidenceRound(2), latest)
			if tc.edit != nil {
				tc.edit(cp)
			}
			if _, err := runner.ValidateRevisionCheckpoint(cp, prior, confidenceRevisionStep, cp.ControlFiles[protocol.ReviewRoundsFile]); err == nil {
				t.Fatal("checkpoint authorized a continuation without a new, verified 55% hold")
			}
		})
	}
}

func TestEngineConfidenceRevisionGateContinuesAndStopsWithoutMergeApproval(t *testing.T) {
	ctx := t.Context()
	e := newEngine(t)
	e.Factory = loadAutoRouteFactory(t, map[string]string{"default": `steps:
  - name: revise
    run: revise.sh
    revision_gate: true
`})
	job := newTicket(t, e, "manual")
	request := assignRun(t, e)
	pause := func(cp *protocol.Checkpoint, number int) {
		t.Helper()
		details := cp.ControlFiles[protocol.ReviewRoundsFile]
		if err := e.Complete(ctx, request.RunID, protocol.Completion{
			State: tickets.RunWaiting, GateStep: confidenceRevisionStep, GateDetails: details, Checkpoint: cp,
		}); err != nil {
			t.Fatal(err)
		}
		job, err := e.Store.Ticket(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if job.State != tickets.StateWaiting || job.Gate == nil || job.Gate.Kind != protocol.RevisionGateKind ||
			job.Gate.RunID != request.RunID || job.Gate.Step != confidenceRevisionStep || job.Gate.Details != details || job.MergeHold.Approval != nil {
			t.Fatalf("at review %d: state=%s gate=%+v merge approval=%+v", number, job.State, job.Gate, job.MergeHold.Approval)
		}
		message := strings.ToLower(job.Gate.Message)
		if !strings.Contains(message, "55%") || !strings.Contains(message, "human decision") ||
			number == 1 && strings.Contains(message, "two rounds") {
			t.Fatalf("at review %d: gate did not explain the current 55%% decision: %q", number, job.Gate.Message)
		}
	}
	for i, batch := range [][]confidenceReviewRound{
		{confidenceHoldRound(1)},
		{confidenceHoldRound(2), confidenceHoldRound(3)},
		{confidenceHoldRound(4), confidenceHoldRound(5)},
	} {
		cp := confidenceCheckpoint(t, batch...)
		pause(cp, batch[len(batch)-1].Round)
		if i == 2 {
			break
		}
		continued, err := e.Store.ApproveGate(ctx, job.ID, "owner", "Continue", confidenceRevisionStep, request.RunID)
		if err != nil || continued.State != tickets.StateWorking || continued.MergeHold.Approval != nil {
			t.Fatalf("Continue: state=%s merge approval=%+v error=%v", continued.State, continued.MergeHold.Approval, err)
		}
		request = assignRun(t, e)
		if request.TicketID != job.ID || request.ResumeFromStep != confidenceRevisionStep || !request.RevisionContinuation ||
			request.Checkpoint == nil || request.Checkpoint.HeadSHA != cp.HeadSHA || request.Checkpoint.ControlFiles["risk.json"] != cp.ControlFiles["risk.json"] {
			t.Fatalf("Continue did not restore the same job and reviewed commit: %+v", request)
		}
	}
	stopped, err := e.Store.DenyGate(ctx, job.ID, "owner", "Stop", request.RunID)
	if err != nil || stopped.State != tickets.StateCancelled || stopped.MergeHold.Approval != nil {
		t.Fatalf("Stop: state=%s merge approval=%+v error=%v", stopped.State, stopped.MergeHold.Approval, err)
	}
	if err := e.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	runs, err := e.Store.Runs(ctx, job.ID)
	if err != nil || len(runs) != 3 {
		t.Fatalf("Stop queued another run: count=%d error=%v", len(runs), err)
	}
}
