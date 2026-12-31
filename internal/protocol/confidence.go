package protocol

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
)

// ConfidenceFile is where a confidence step leaves its Merge Confidence, in
// the control directory.
const ConfidenceFile = "confidence.json"

// maxConfidenceReason caps the characters kept of one axis's reason.
const maxConfidenceReason = 500

// Confidence is a step's assessment of how safe the job's change is to merge.
// An agent wrote it, so it is untrusted: read it with ParseConfidence.
type Confidence struct {
	Percent int    `json:"confidence_pct"`
	Band    string `json:"band"`
	Hold    *bool  `json:"hold"`
	Axes    struct {
		BlastRadius   ConfidenceAxis `json:"blast_radius"`
		Drift         ConfidenceAxis `json:"drift"`
		Reversibility ConfidenceAxis `json:"reversibility"`
		Security      ConfidenceAxis `json:"security"`
		Performance   ConfidenceAxis `json:"performance"`
	} `json:"axes"`
}

// ConfidenceAxis is one axis's score from 1 to 5, its status and why.
type ConfidenceAxis struct {
	Score  int    `json:"score"`
	Status string `json:"status"`
	Reason string `json:"reason"`
}

// ParseConfidence reads and checks a confidence.json body.
func ParseConfidence(body []byte) (*Confidence, error) {
	if len(body) > MaxControlFileBytes {
		return nil, fmt.Errorf("%s exceeds size limit", ConfidenceFile)
	}
	// Absent numbers must not read as zero.
	confidence := Confidence{Percent: -1}
	if err := json.Unmarshal(body, &confidence); err != nil {
		return nil, fmt.Errorf("%s is not valid: %w", ConfidenceFile, err)
	}
	if err := confidence.Validate(); err != nil {
		return nil, err
	}
	return &confidence, nil
}

// Validate checks the values and shortens long reasons.
func (c *Confidence) Validate() error {
	if c.Percent < 0 || c.Percent > 100 || !slices.Contains([]string{"low", "medium", "high"}, c.Band) {
		return errors.New("merge confidence has no valid percent and band")
	}
	// A missing hold must not read as "not held".
	if c.Hold == nil {
		return errors.New("merge confidence does not say whether it holds")
	}
	for _, axis := range []*ConfidenceAxis{&c.Axes.BlastRadius, &c.Axes.Drift, &c.Axes.Reversibility, &c.Axes.Security, &c.Axes.Performance} {
		if axis.Score < 1 || axis.Score > 5 || !slices.Contains([]string{"ok", "caution", "critical"}, axis.Status) {
			return errors.New("merge confidence has an invalid axis")
		}
		if reason := []rune(axis.Reason); len(reason) > maxConfidenceReason {
			axis.Reason = string(reason[:maxConfidenceReason])
		}
	}
	return nil
}
