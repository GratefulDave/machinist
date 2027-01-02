package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

const (
	OutcomePRReady  = "pr_ready"
	OutcomeNoChange = "no_change"
	OutcomeFailed   = "failed"
	// OutcomeMerged is never reported by a runner. The control plane records
	// it on a run whose pull request had merged by the time the run ended.
	OutcomeMerged = "merged"
)

// Report is the one result of every run. A run never asks a person anything.
type Report struct {
	Outcome      string              `json:"outcome"`
	Summary      string              `json:"summary"`
	FailedStep   string              `json:"failed_step,omitempty"`
	Gate         *RevisionGateReport `json:"gate,omitempty"`
	ReviewRounds []json.RawMessage   `json:"review_rounds,omitempty"`
}

// RevisionGateReport preserves a paused revision decision with its originating run.
type RevisionGateReport struct {
	Kind    string `json:"kind"`
	RunID   string `json:"run_id"`
	Step    string `json:"step"`
	Message string `json:"message"`
	Details string `json:"details"`
}

const (
	RevisionGateKind              = "revision"
	RevisionGateMessage           = "Review findings remain after two rounds."
	RevisionConfidenceGateMessage = "Merge confidence is 55% (low): a critical risk axis needs a human decision."
	ReviewRoundsFile              = "review-rounds.json"
	// OwnerQuestionFile pauses a job when the step that left it fails.
	OwnerQuestionFile = "owner-question.md"
)

func (r Report) Validate() error {
	switch r.Outcome {
	case OutcomePRReady, OutcomeNoChange, OutcomeFailed:
	default:
		return fmt.Errorf("report outcome %q is not one of pr_ready, no_change or failed", r.Outcome)
	}
	if strings.TrimSpace(r.Summary) == "" {
		return errors.New("report summary is empty")
	}
	return nil
}
