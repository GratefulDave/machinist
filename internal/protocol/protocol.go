package protocol

import (
	"encoding/json"
	"regexp"
	"time"
)

var validControlFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// ValidControlFileName reports whether name is a safe single-segment filename
// inside $MACHINIST_DIR (no slashes, no leading dot, no path traversal).
func ValidControlFileName(name string) bool { return validControlFileName.MatchString(name) }

// StepsHarness is the one kind of run: a preset's steps. A runner that does not
// offer it is an older runner that cannot run steps.
const StepsHarness = "steps"

// MaxTokensCapability is offered beside StepsHarness by a runner that enforces
// a step's max_tokens. A runner without it would ignore the budget, so it gets
// no job that sets one.
const MaxTokensCapability = "max_tokens"

// TestAmendmentCapability is offered beside StepsHarness by a runner that hands
// an owner's test amendment to the retried step. A retry that carries one is
// queued under this name instead of StepsHarness, because a runner without it
// would drop the statement and spend the checkpoint.
const TestAmendmentCapability = "test_amendment"

// PollRequest offers the harnesses this runner can run. Kind and Slots say
// where it runs and how many runs it does at once, for the fleet page.
type PollRequest struct {
	// Harnesses is "steps" and, when Probed, every agent harness the runner
	// found installed, such as "claude".
	Harnesses []string `json:"harnesses"`
	// Labels are optional host tags configured on this runner (e.g. macos, gpu).
	Labels []string `json:"labels,omitempty"`
	// Probed says the runner looked for its harnesses. The control plane then
	// gives it only jobs whose agents it can run. A runner that did not look,
	// such as a Kubernetes runner or one from before this, takes any job.
	Probed bool   `json:"probed,omitempty"`
	Kind   string `json:"kind,omitempty"`
	Slots  int    `json:"slots,omitempty"`
}

type HeartbeatResponse struct {
	Cancel bool `json:"cancel"`
}

// Completion ends a run. Error says why a run has no report. Patch is the
// change a step saved when it could not push it, so it can be recovered
// without running the job again.
type Completion struct {
	State  string        `json:"state"`
	Report *Report       `json:"report,omitempty"`
	Tokens *int64        `json:"tokens,omitempty"`
	Cost   *float64      `json:"cost,omitempty"`
	Error  string        `json:"error,omitempty"`
	Stages []StageResult `json:"stages,omitempty"`
	Patch  []byte        `json:"patch,omitempty"`
	// Ship asks the control plane to see the job's pull request through its
	// checks, and to merge it when Ship allows. The runner is free once the
	// run ends, so no runner waits on CI.
	Ship *Ship `json:"ship,omitempty"`
	// Confidence is the Merge Confidence a step left in ConfidenceFile.
	Confidence *Confidence `json:"confidence,omitempty"`
	// FailedStep names the step that failed or timed out, when any.
	FailedStep string `json:"failed_step,omitempty"`
	// GateStep names the gate step that paused the run, when State is waiting.
	GateStep string `json:"gate_step,omitempty"`
	// GateDetails holds the optional details file body read at a gate step.
	GateDetails string `json:"gate_details,omitempty"`
	// Checkpoint carries workspace commits, uncommitted changes and control
	// files saved when a step after checkout fails or pauses at a gate, so the
	// job can resume from a later step.
	Checkpoint *Checkpoint `json:"checkpoint,omitempty"`
	// Triggers lists downstream presets recorded by trigger steps during the run.
	Triggers []TriggerRequest `json:"triggers,omitempty"`
}

// TriggerRequest records a downstream preset triggered by a trigger step during
// a run. The control plane creates the linked child job when the run completes
// or pauses at a gate, so sandboxed runners never call the API mid-run.
type TriggerRequest struct {
	Step   string            `json:"step"`
	Preset string            `json:"preset"`
	Vars   map[string]string `json:"vars,omitempty"`
}

// TestsFirstProofFile binds test-author evidence to the original Git history.
const TestsFirstProofFile = "tests-first-proof.json"

// RiskFile records the independent reviewer's assessments of the reviewed HEAD.
const RiskFile = "risk.json"

// CheckpointControlFiles lists the $MACHINIST_DIR control files persisted in a
// failure checkpoint and restored when retrying from a step.
var CheckpointControlFiles = []string{
	"review.json",
	"first-review.json",
	RiskFile,
	"pr.json",
	TestsFirstProofFile,
	"assumptions.md",
	"merge-gate.json",
	// The pull request text says from this whether the job is held. The
	// scores in confidence.json are not restored: only a run that assessed
	// them may report them.
	"confidence.md",
}

// Checkpoint is the workspace state saved when a step after checkout fails or
// pauses at a gate, bounded to MaxPatchBytes in total payload size.
type Checkpoint struct {
	FailedStep   string            `json:"failed_step"`
	Revision     bool              `json:"revision,omitempty"` // A reviewed checkpoint with an exact Git bundle.
	Exact        bool              `json:"exact,omitempty"`    // Patch is a Git bundle, not a mail patch.
	HeadSHA      string            `json:"head_sha,omitempty"`
	BaseRef      string            `json:"base_ref,omitempty"`
	BaseSHA      string            `json:"base_sha,omitempty"`
	Patch        []byte            `json:"patch,omitempty"`
	Worktree     []byte            `json:"worktree,omitempty"`
	ControlFiles map[string]string `json:"control_files,omitempty"`
}

// PendingRevisionReview records the outstanding independent review of a tested
// revision. It is provisional evidence, not an approval or a review verdict.
type PendingRevisionReview struct {
	Version       int    `json:"version"`
	Head          string `json:"head"`
	Round         int    `json:"round"`
	Start         int    `json:"start"`
	Size          int    `json:"size"`
	HistorySHA256 string `json:"history_sha256"`
	Reviewer      string `json:"reviewer"`
	Reviser       string `json:"reviser"`
	Branch        string `json:"-"`
	VerifiedHead  string `json:"-"`
}

// PendingRevisionReview reads structured pending evidence from a checkpoint.
// Legacy tests-first proofs used a string for unrelated revision scripts.
func (c *Checkpoint) PendingRevisionReview() *PendingRevisionReview {
	if c == nil || c.ControlFiles[ReviewRoundsFile] == "" {
		return nil
	}
	body := c.ControlFiles[TestsFirstProofFile]
	if len(body) > MaxControlFileBytes {
		return nil
	}
	var proof struct {
		Branch       string                 `json:"branch"`
		VerifiedHead string                 `json:"verified_head"`
		Pending      *PendingRevisionReview `json:"pending_review"`
	}
	if json.Unmarshal([]byte(body), &proof) != nil || proof.Pending == nil {
		return nil
	}
	proof.Pending.Branch, proof.Pending.VerifiedHead = proof.Branch, proof.VerifiedHead
	return proof.Pending
}

// SizeBytes returns the total payload size of the checkpoint in bytes.
func (c *Checkpoint) SizeBytes() int {
	if c == nil {
		return 0
	}
	total := len(c.FailedStep) + len(c.HeadSHA) + len(c.BaseRef) + len(c.BaseSHA) + len(c.Patch) + len(c.Worktree)
	for name, body := range c.ControlFiles {
		total += len(name) + len(body)
	}
	return total
}

// AutoMergeOff is the Ship.Hold of a run that may not merge because of the
// settings, not because of what it found.
const AutoMergeOff = "auto-merge is off"

// ShipFile is where machinist merge leaves the Ship for the control plane, in
// the control directory.
const ShipFile = "ship.json"

// Ship is what the merge step found, which decides whether the control plane
// may merge the pull request once its checks pass. The control plane also
// requires github.auto_merge, whatever a step says.
type Ship struct {
	// Verdict is the verdict in review.json, or empty when there was none.
	Verdict string `json:"verdict,omitempty"`
	// WithoutReview means the preset has no review step, so no verdict is
	// needed.
	WithoutReview bool `json:"without_review,omitempty"`
	// Hold says why the pull request must stay open, such as an invalid
	// review.json. Its checks are still watched, so a failed one fails the job.
	Hold string `json:"hold,omitempty"`
	// Head is the workspace's commit when the step ran, which the review saw.
	// Only that commit, or one that merges the base branch into it, may merge.
	Head string `json:"head,omitempty"`
	// Base is the branch the pull request targeted then.
	Base string `json:"base,omitempty"`
	// MergeGateDecision, MergeGateRisk and MergeGateReason carry the judgment
	// from merge-gate.json when the merge-gate step produced a valid verdict.
	MergeGateDecision string `json:"merge_gate_decision,omitempty"`
	MergeGateRisk     string `json:"merge_gate_risk,omitempty"`
	MergeGateReason   string `json:"merge_gate_reason,omitempty"`
}

const (
	// PatchFile is where a step leaves the job's change, in the control
	// directory, when it could not push it. machinist push writes it.
	PatchFile = "change.patch"
	// MaxPatchBytes caps a saved patch. A larger one is not kept.
	MaxPatchBytes = 4 << 20
	// MaxControlFileBytes caps a single control file read from $MACHINIST_DIR
	// (such as result.md or a gate's details file).
	MaxControlFileBytes = 64 << 10
)

// GitHubToken is a new token for a run's repository, for a runner whose run
// outlasts the one it started with.
type GitHubToken struct {
	Token string `json:"token"`
}

// StageSkipped is the state of a stage that never ran, because an earlier
// stage ended the run or was skipped when resuming from a checkpoint.
// StageWaiting is the state of a gate stage that paused the run for approval.
const (
	StageSkipped        = "skipped"
	StageWaiting        = "waiting"
	StageOutcomeResumed = "resumed"
)

// StageResult is what one stage of a run produced. State is a runner state or
// StageSkipped. Outcome is the report outcome of an agent stage.
type StageResult struct {
	Name    string   `json:"name"`
	Kind    string   `json:"kind"`
	State   string   `json:"state"`
	Outcome string   `json:"outcome,omitempty"`
	Tokens  *int64   `json:"tokens,omitempty"`
	Cost    *float64 `json:"cost,omitempty"`
	// CostUnknown is true when an agent in the step reports no cost, so Cost,
	// when set, is only part of what the step spent.
	CostUnknown bool `json:"cost_unknown,omitempty"`
	// EstimatedCost is the list price of tokens whose agent reported no cost.
	// It is never part of Cost.
	EstimatedCost *float64 `json:"estimated_cost,omitempty"`
	// NoListPrice is true when such an agent's model has no list price.
	NoListPrice bool `json:"no_list_price,omitempty"`
	// Unpriced is the tokens by kind that the control plane prices. A runner
	// sends it; reads leave it out.
	Unpriced       []TokenUse `json:"unpriced,omitempty"`
	DurationMillis int64      `json:"duration_millis,omitempty"`
	Error          string     `json:"error,omitempty"`
	// Agents are the factory agents the step ran, in order.
	Agents []Agent `json:"agents,omitempty"`
}

// TokenUse is one agent's tokens by the kinds that are priced apart.
type TokenUse struct {
	Model      string `json:"model"`
	Input      int64  `json:"input,omitempty"`
	CacheRead  int64  `json:"cache_read,omitempty"`
	CacheWrite int64  `json:"cache_write,omitempty"`
	Output     int64  `json:"output,omitempty"`
}

// CI is where the checks of an open pull request stand. State is "not
// started", "waiting in line", "running", "passed" or "failed".
type CI struct {
	State string `json:"state"`
	Draft bool   `json:"draft,omitempty"`
	// Deferred is true when the run left its tests for later.
	Deferred bool `json:"deferred,omitempty"`
	// Passed and Total leave out skipped checks.
	Passed int `json:"passed"`
	Total  int `json:"total"`
	// Failed names the first failed check, and URL links to it.
	Failed string    `json:"failed,omitempty"`
	URL    string    `json:"url,omitempty"`
	Checks []CICheck `json:"checks,omitempty"`
	AsOf   time.Time `json:"as_of"`
}

// CICheck is one check, whose State is "passed", "failed", "skipped",
// "running" or "waiting".
type CICheck struct {
	Name  string `json:"name"`
	State string `json:"state"`
	URL   string `json:"url,omitempty"`
}

// Agent names one of the factory's agents and what runs it. Model is empty
// when the agent uses its harness's default.
type Agent struct {
	Name    string `json:"name"`
	Harness string `json:"harness"`
	Model   string `json:"model,omitempty"`
	// Effort is the requested reasoning effort level, when set.
	Effort string `json:"effort,omitempty"`
	// Transport selects vm vs local execution for harnesses that support both.
	Transport string `json:"transport,omitempty"`
	// ModelSource says where Model came from: ModelReported, ModelFromSettings,
	// or empty for the model Machinist asked for.
	ModelSource string `json:"model_source,omitempty"`
	// Command is the agent file's command, the program run instead of the
	// harness's own.
	Command string `json:"command,omitempty"`
	// ResolvedModel and ReasoningEffort are set only when reported by the harness.
	ResolvedModel   string `json:"resolved_model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
	// RequestedModel retains any explicit choice replaced by the reported model.
	RequestedModel string `json:"requested_model,omitempty"`
}

// EventStepAgents is the run event that names the running step's agents. Its
// message is the JSON of a list of Agent.
const EventStepAgents = "step.agents"

// Where an agent's model came from, when it is not the one asked for.
const (
	ModelReported     = "reported"
	ModelFromSettings = "settings"
)

// Totals adds up the tokens and cost the stages reported. It returns nil for
// each that no stage reported.
func Totals(stages []StageResult) (*int64, *float64) {
	var tokens *int64
	var cost *float64
	for _, stage := range stages {
		if stage.Tokens != nil {
			if tokens == nil {
				tokens = new(int64)
			}
			*tokens += *stage.Tokens
		}
		if stage.Cost != nil {
			if cost == nil {
				cost = new(float64)
			}
			*cost += *stage.Cost
		}
	}
	return tokens, cost
}
