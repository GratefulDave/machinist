package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
)

const revisionContinuationEnv = "MACHINIST_REVISION_CONTINUATION"
const revisionGateExitCode = 75
const maxReviewRound = 1<<53 - 1

type revisionRound struct {
	Round int    `json:"round"`
	Head  string `json:"head"`
	ship.Review
	Risk            json.RawMessage `json:"risk,omitempty"`
	ReviewerVerdict string          `json:"reviewer_verdict,omitempty"`
}

func revisionRounds(body string) ([]json.RawMessage, error) {
	var history struct {
		Rounds []json.RawMessage `json:"rounds"`
	}
	if err := json.Unmarshal([]byte(body), &history); err != nil {
		return nil, fmt.Errorf("invalid review round history: %w", err)
	}
	if len(history.Rounds) == 0 || len(history.Rounds) > 2 {
		return nil, errors.New("review history must contain one or two rounds")
	}
	return history.Rounds, nil
}

func actionableReview(review ship.Review) bool {
	var open bool
	for _, finding := range review.Findings {
		if finding.Addressed {
			continue
		}
		if !finding.Unambiguous || strings.TrimSpace(finding.Text) == "" {
			return false
		}
		open = true
	}
	return review.Verdict == ship.RevisionNeeded && open
}

type reviewRiskAxis struct {
	Score  float64 `json:"score"`
	Reason string  `json:"reason"`
}

// criticalReviewRisk independently applies the deterministic confidence rubric.
// An intermediate round carries its own risk; the last round must also agree
// with the separate reviewer risk artifact retained in the checkpoint.
func criticalReviewRisk(body []byte, head string) (map[string]reviewRiskAxis, error) {
	const invalid = "risk evidence must have five valid assessments for the reviewed HEAD"
	var risk map[string]json.RawMessage
	if len(body) > protocol.MaxControlFileBytes || !utf8.Valid(body) || json.Unmarshal(body, &risk) != nil || len(risk) != 2 {
		return nil, errors.New(invalid)
	}
	var reviewedHead string
	var axes map[string]json.RawMessage
	if json.Unmarshal(risk["head"], &reviewedHead) != nil || reviewedHead != head ||
		json.Unmarshal(risk["axes"], &axes) != nil || len(axes) != 5 {
		return nil, errors.New(invalid)
	}
	assessments := make(map[string]reviewRiskAxis, len(axes))
	critical := false
	for _, name := range [...]string{"blast_radius", "drift", "performance", "reversibility", "security"} {
		var fields map[string]json.RawMessage
		var axis reviewRiskAxis
		if json.Unmarshal(axes[name], &fields) != nil || len(fields) != 2 ||
			json.Unmarshal(fields["score"], &axis.Score) != nil || json.Unmarshal(fields["reason"], &axis.Reason) != nil ||
			axis.Score < 1 || axis.Score > 5 || axis.Score != float64(int(axis.Score)) ||
			strings.TrimSpace(axis.Reason) == "" || utf8.RuneCountInString(axis.Reason) > 300 ||
			strings.ContainsFunc(axis.Reason, func(r rune) bool { return unicode.IsControl(r) || r == '\u2028' || r == '\u2029' }) {
			return nil, errors.New(invalid)
		}
		lowerIsBetter := name == "blast_radius" || name == "drift"
		critical = critical || (lowerIsBetter && axis.Score >= 4) || (!lowerIsBetter && axis.Score <= 2)
		assessments[name] = axis
	}
	if !critical {
		return nil, errors.New("risk evidence has no critical axis for a 55% confidence hold")
	}
	return assessments, nil
}

func validateUnresolvedRound(round revisionRound) (map[string]reviewRiskAxis, error) {
	if round.Verdict != ship.HumanDecisionNeeded {
		if actionableReview(round.Review) && len(round.Risk) == 0 && round.ReviewerVerdict == "" {
			return nil, nil
		}
		return nil, errors.New("review must contain actionable unresolved findings")
	}
	review := round.Review
	review.Verdict = round.ReviewerVerdict
	switch review.Verdict {
	case ship.Accepted:
		if len(review.Findings) != 0 {
			return nil, errors.New("reviewer acceptance must have no findings")
		}
	case ship.RevisionNeeded:
		if !actionableReview(review) {
			return nil, errors.New("review must contain actionable unresolved findings")
		}
		for _, finding := range review.Findings {
			if finding.Addressed {
				return nil, errors.New("review findings must be reported by the current reviewer")
			}
		}
	default:
		return nil, errors.New("ordinary human decisions cannot authorize more review rounds")
	}
	return criticalReviewRisk(round.Risk, round.Head)
}

// ValidateRevisionCheckpoint checks the pause against the saved review and the
// previous owner-approved batch. The control plane repeats the runner's check.
func ValidateRevisionCheckpoint(cp, previous *protocol.Checkpoint, step, details string) ([]json.RawMessage, error) {
	if !hasExactRevisionCheckpoint(cp) || cp.PendingRevisionReview() != nil || cp.FailedStep != step {
		return nil, errors.New("revision pause has no exact workspace checkpoint")
	}
	if details != cp.ControlFiles[protocol.ReviewRoundsFile] || len(details) > protocol.MaxControlFileBytes {
		return nil, errors.New("revision pause history does not match its checkpoint")
	}
	rounds, err := revisionRounds(details)
	if err != nil {
		return nil, err
	}
	next := 1
	var retry *protocol.PendingRevisionReview
	if previous != nil && previous.Revision {
		base, err := revisionCheckpointLastRound(previous, step)
		if err != nil {
			return nil, err
		}
		next = base + 1
	} else if previous != nil {
		pending, history, err := pendingRevisionHistory(previous, step)
		if err != nil {
			return nil, err
		}
		retry = pending
		if pending.Size == 2 {
			next = pending.Start
		}
		if (pending.Size == 1 || pending.Round != pending.Start) && !sameRevisionHistoryEntry(rounds[0], history[len(history)-1]) {
			return nil, errors.New("revision retry changed the completed review in its batch")
		}
	}
	if next != 1 && len(rounds) != 2 {
		return nil, errors.New("revision continuation requires two completed review rounds")
	}
	var latest revisionRound
	var latestRisk map[string]reviewRiskAxis
	for i, body := range rounds {
		var round revisionRound
		if err := json.Unmarshal(body, &round); err != nil || round.Round != next+i || !validGitSHA.MatchString(round.Head) {
			return nil, fmt.Errorf("round %d must identify its reviewed HEAD", next+i)
		}
		if retry != nil && round.Round == retry.Round && round.Head != retry.Head {
			return nil, errors.New("revision retry did not review the exact tested HEAD")
		}
		risk, err := validateUnresolvedRound(round)
		if err != nil {
			return nil, fmt.Errorf("round %d: %w", round.Round, err)
		}
		if next == 1 && i == 0 && (len(rounds) == 1) != (risk != nil) {
			return nil, errors.New("initial revision pause requires one round for a confidence hold or two rounds after an actionable first review")
		}
		latest, latestRisk = round, risk
	}
	body := []byte(cp.ControlFiles[ship.ReviewFile])
	review, err := ship.ParseReview(body)
	if err != nil {
		return nil, err
	}
	var current revisionRound
	if err := json.Unmarshal(body, &current); err != nil {
		return nil, err
	}
	if current.Head != cp.HeadSHA || latest.Head != cp.HeadSHA {
		return nil, errors.New("unresolved review does not describe the checkpoint HEAD")
	}
	if !reflect.DeepEqual(review, latest.Review) {
		return nil, errors.New("latest review round does not match review.json")
	}
	if latestRisk != nil {
		if cp.HeadSHA == cp.BaseSHA {
			return nil, errors.New("confidence hold requires commits beyond the checkpoint base")
		}
		saved, err := criticalReviewRisk([]byte(cp.ControlFiles[protocol.RiskFile]), cp.HeadSHA)
		if err != nil || !reflect.DeepEqual(latestRisk, saved) {
			return nil, errors.New("latest confidence hold does not match a valid risk.json for the checkpoint HEAD")
		}
	}
	return rounds, nil
}

func revisionCheckpointLastRound(previous *protocol.Checkpoint, step string) (int, error) {
	if !hasExactRevisionCheckpoint(previous) || previous.FailedStep != step {
		return 0, errors.New("revision continuation has no approved batch")
	}
	prior, err := revisionRounds(previous.ControlFiles[protocol.ReviewRoundsFile])
	if err != nil {
		return 0, err
	}
	var last revisionRound
	if json.Unmarshal(prior[len(prior)-1], &last) != nil || last.Round <= 0 ||
		last.Round > int(^uint(0)>>1)-2 || int64(last.Round) > maxReviewRound-2 {
		return 0, errors.New("invalid previous review round")
	}
	return last.Round, nil
}

// RevisionPauseReport turns a validated batch into the same report on the
// runner and server. A confidence hold is still an unresolved verdict.
func RevisionPauseReport(runID, step, details string, rounds []json.RawMessage) *protocol.Report {
	var latest struct {
		Verdict string `json:"verdict"`
	}
	_ = json.Unmarshal(rounds[len(rounds)-1], &latest)
	message := protocol.RevisionGateMessage
	if latest.Verdict == ship.HumanDecisionNeeded {
		message = protocol.RevisionConfidenceGateMessage
	}
	return &protocol.Report{
		Outcome: protocol.OutcomeNoChange, Summary: message, ReviewRounds: rounds,
		Gate: &protocol.RevisionGateReport{Kind: protocol.RevisionGateKind, RunID: runID, Step: step, Message: message, Details: details},
	}
}

func hasExactRevisionCheckpoint(cp *protocol.Checkpoint) bool {
	return cp != nil && cp.Revision && validGitSHA.MatchString(cp.HeadSHA) && validGitSHA.MatchString(cp.BaseSHA) &&
		len(cp.Worktree) == 0 && (len(cp.Patch) != 0 || cp.BaseSHA == cp.HeadSHA)
}

// ValidateAcceptedCheckpoint prevents a failed downstream step from providing
// a retry checkpoint on unapplied or unreviewed work.
func ValidateAcceptedCheckpoint(cp *protocol.Checkpoint) error {
	if !hasExactRevisionCheckpoint(cp) || cp.PendingRevisionReview() != nil || len(cp.ControlFiles[protocol.ReviewRoundsFile]) > protocol.MaxControlFileBytes {
		return errors.New("accepted review has no exact workspace checkpoint")
	}
	rounds, err := revisionRounds(cp.ControlFiles[protocol.ReviewRoundsFile])
	if err != nil {
		return err
	}
	var latest, current revisionRound
	body := []byte(cp.ControlFiles[ship.ReviewFile])
	review, err := ship.ParseReview(body)
	if err != nil {
		return err
	}
	if json.Unmarshal(rounds[len(rounds)-1], &latest) != nil || json.Unmarshal(body, &current) != nil ||
		review.Verdict != ship.Accepted || len(latest.Risk) != 0 || latest.ReviewerVerdict != "" ||
		current.Head != cp.HeadSHA || latest.Head != cp.HeadSHA || !reflect.DeepEqual(review, latest.Review) {
		return errors.New("checkpoint HEAD does not have a matching accepted review")
	}
	return nil
}

func captureRevisionCheckpoint(ctx context.Context, workspace Workspace, request RunRequest, step string) (*protocol.Checkpoint, error) {
	return captureRevisionStepCheckpoint(ctx, workspace, request, step, false)
}

func captureRevisionStepCheckpoint(ctx context.Context, workspace Workspace, request RunRequest, step string, pending bool) (*protocol.Checkpoint, error) {
	controlFiles := protocol.CheckpointControlFiles
	if pending {
		// A failed reviewer can leave stale or partial outputs. The retried
		// reviewer regenerates them; only completed review evidence is saved.
		controlFiles = []string{protocol.TestsFirstProofFile, "first-review.json", "pr.json", "assumptions.md"}
	}
	files, err := readCheckpointFiles(workspace.Control, controlFiles, protocol.ReviewRoundsFile)
	if err != nil {
		return nil, err
	}
	cp := &protocol.Checkpoint{FailedStep: step, Revision: !pending, Exact: pending, ControlFiles: files}
	if pending && cp.PendingRevisionReview() == nil {
		return nil, errors.New("revision step failed without a pending independent review")
	}
	ctx, cancel := context.WithTimeout(ctx, checkpointCommandTimeout)
	defer cancel()
	env := checkpointGitEnv(workspace.Environment)
	if status, err := gitStdoutLimited(ctx, workspace.Directory, env, protocol.MaxControlFileBytes, "status", "--porcelain", "--untracked-files=normal"); err != nil || len(status) != 0 {
		return nil, errors.New("revision checkpoint requires a clean committed workspace")
	}
	if err := captureExactHead(ctx, workspace, cp, env, request.Branch, request.BaseBranch); err != nil {
		return nil, err
	}
	return cp, nil
}

func captureExactHead(ctx context.Context, workspace Workspace, cp *protocol.Checkpoint, env []string, branch, baseBranch string) error {
	dir := workspace.Directory
	head, err := gitStdout(ctx, dir, env, "rev-parse", "--verify", "HEAD")
	if err != nil {
		return fmt.Errorf("read checkpoint HEAD: %w", err)
	}
	baseRef, err := resolveCheckpointBase(ctx, dir, env, branch, baseBranch)
	if err != nil || baseRef == "" {
		return errors.New("could not resolve the workspace base")
	}
	base, err := gitStdout(ctx, dir, env, "merge-base", baseRef, head)
	if err != nil || !validGitSHA.MatchString(base) {
		return errors.New("could not pin the workspace base commit")
	}
	cp.HeadSHA, cp.BaseSHA, cp.BaseRef = head, base, baseRef
	remaining := protocol.MaxPatchBytes - cp.SizeBytes()
	if remaining <= 0 {
		return errCheckpointTooLarge
	}
	var tips []string
	if head != base {
		tips = []string{"HEAD"}
	}
	// The authored commit is an extra: when it cannot be bundled, such as past
	// the size limit, the checkpoint still saves HEAD.
	if authored := lostTestCommit(ctx, dir, env, cp); authored != "" {
		if patch, err := bundleWithTestCommit(ctx, dir, env, remaining, base, authored, tips); err == nil {
			cp.Patch = patch
			return nil
		}
	}
	if len(tips) > 0 {
		cp.Patch, err = bundleTips(ctx, dir, env, remaining, base, tips)
		if err != nil {
			return fmt.Errorf("save exact checkpoint HEAD: %w", err)
		}
	}
	return nil
}

func bundleTips(ctx context.Context, dir string, env []string, limit int, base string, tips []string) ([]byte, error) {
	args := append([]string{"bundle", "create", "-"}, tips...)
	return gitStdoutLimited(ctx, dir, env, limit, append(args, "^"+base)...)
}

// bundleWithTestCommit bundles tips and the authored test commit, which needs a
// name because a bundle carries only named tips.
func bundleWithTestCommit(ctx context.Context, dir string, env []string, limit int, base, authored string, tips []string) ([]byte, error) {
	if _, err := gitStdout(ctx, dir, env, "-c", "core.hooksPath=/dev/null", "update-ref", "--no-deref", testsFirstRef, authored); err != nil {
		return nil, err
	}
	defer func() {
		_, _ = gitStdout(ctx, dir, env, "-c", "core.hooksPath=/dev/null", "update-ref", "--no-deref", "-d", testsFirstRef)
	}()
	return bundleTips(ctx, dir, env, limit, base, slices.Concat(tips, []string{testsFirstRef}))
}

// lostTestCommit returns the authored test commit when a step rewrote history so
// that HEAD no longer contains it, and the history repair needs it; else "".
func lostTestCommit(ctx context.Context, dir string, env []string, cp *protocol.Checkpoint) string {
	authored := testsFirstCommit(cp)
	if authored == "" || !isGitCommit(ctx, dir, env, authored) {
		return ""
	}
	if kept, err := isGitAncestor(ctx, dir, env, authored, cp.HeadSHA); err != nil || kept {
		return ""
	}
	// With commits to restore, carry it only when it adds no prerequisite
	// beyond base: a shallow checkout must still be able to read the bundle.
	if cp.HeadSHA != cp.BaseSHA {
		if descends, err := isGitAncestor(ctx, dir, env, cp.BaseSHA, authored); err != nil || !descends {
			return ""
		}
	}
	return authored
}

// testsFirstRef names the authored test commit inside a checkpoint bundle.
const testsFirstRef = "refs/machinist/tests-first-commit"

var fullGitSHA = regexp.MustCompile(`^([0-9a-f]{40}|[0-9a-f]{64})$`)

// testsFirstCommit returns the authored test commit the saved proof names, or "".
// Agents can write the proof, so only a full object ID is accepted.
func testsFirstCommit(cp *protocol.Checkpoint) string {
	var proof struct {
		TestCommit string `json:"test_commit"`
	}
	if json.Unmarshal([]byte(cp.ControlFiles[protocol.TestsFirstProofFile]), &proof) != nil || !fullGitSHA.MatchString(proof.TestCommit) {
		return ""
	}
	return proof.TestCommit
}

func isGitCommit(ctx context.Context, dir string, env []string, sha string) bool {
	kind, err := gitStdout(ctx, dir, env, "cat-file", "-t", sha)
	return err == nil && kind == "commit"
}

func restoreExactHead(ctx context.Context, workspace Workspace, cp *protocol.Checkpoint, env []string) error {
	dir := workspace.Directory
	if !validGitSHA.MatchString(cp.HeadSHA) {
		return errors.New("exact checkpoint has no valid HEAD")
	}
	if _, err := gitStdout(ctx, dir, env, "cat-file", "-e", cp.HeadSHA+"^{commit}"); err != nil {
		base, err := resolveRestoreBaseSHA(ctx, dir, env, checkpointFetchGitEnv(env, workspace), cp.BaseSHA)
		if err != nil {
			return err
		}
		if base == cp.HeadSHA {
			return runGitWithInput(ctx, dir, env, nil, "reset", "--hard", base)
		}
		if len(cp.Patch) == 0 {
			return errors.New("missing bundle for checkpoint HEAD")
		}
		if err := unbundleCheckpoint(ctx, workspace, cp, env); err != nil {
			return fmt.Errorf("restore exact checkpoint HEAD: %w", err)
		}
	}
	return runGitWithInput(ctx, dir, env, nil, "reset", "--hard", cp.HeadSHA)
}

// restoreTestsFirstCommit makes the authored test commit readable when restoring
// HEAD did not, without moving HEAD. Older checkpoints do not carry it.
func restoreTestsFirstCommit(ctx context.Context, workspace Workspace, cp *protocol.Checkpoint, env []string) error {
	authored := testsFirstCommit(cp)
	if authored == "" || len(cp.Patch) == 0 || isGitCommit(ctx, workspace.Directory, env, authored) {
		return nil
	}
	if _, err := resolveRestoreBaseSHA(ctx, workspace.Directory, env, checkpointFetchGitEnv(env, workspace), cp.BaseSHA); err != nil {
		return err
	}
	if err := unbundleCheckpoint(ctx, workspace, cp, env); err != nil {
		return fmt.Errorf("restore the authored test commit: %w", err)
	}
	return nil
}

// unbundleCheckpoint adds the bundle's objects to the repository. It moves no ref.
func unbundleCheckpoint(ctx context.Context, workspace Workspace, cp *protocol.Checkpoint, env []string) error {
	file, err := os.CreateTemp(workspace.Control, ".checkpoint-bundle-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.Write(cp.Patch)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return runGitWithInput(ctx, workspace.Directory, env, nil, "bundle", "unbundle", file.Name())
}

func readRevisionRounds(control string) ([]json.RawMessage, error) {
	body, err := readControlFile(control, protocol.ReviewRoundsFile)
	if err != nil {
		return nil, err
	}
	return revisionRounds(body)
}
