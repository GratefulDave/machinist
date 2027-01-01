package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"reflect"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
)

const revisionContinuationEnv = "MACHINIST_REVISION_CONTINUATION"
const revisionGateExitCode = 75

type revisionRound struct {
	Round int    `json:"round"`
	Head  string `json:"head"`
	ship.Review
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

// ValidateRevisionCheckpoint checks the pause against the saved review and the
// previous owner-approved batch. The control plane repeats the runner's check.
func ValidateRevisionCheckpoint(cp, previous *protocol.Checkpoint, step, details string) ([]json.RawMessage, error) {
	if !hasExactRevisionCheckpoint(cp) || cp.FailedStep != step {
		return nil, errors.New("revision pause has no exact workspace checkpoint")
	}
	if details != cp.ControlFiles[protocol.ReviewRoundsFile] || len(details) > protocol.MaxControlFileBytes {
		return nil, errors.New("revision pause history does not match its checkpoint")
	}
	rounds, err := revisionRounds(details)
	if err != nil {
		return nil, err
	}
	if len(rounds) != 2 {
		return nil, errors.New("revision pause requires two completed review rounds")
	}
	next := 1
	if previous != nil {
		if !previous.Revision || previous.FailedStep != step {
			return nil, errors.New("revision continuation has no approved batch")
		}
		prior, err := revisionRounds(previous.ControlFiles[protocol.ReviewRoundsFile])
		if err != nil {
			return nil, err
		}
		var last revisionRound
		if err := json.Unmarshal(prior[len(prior)-1], &last); err != nil || last.Round <= 0 || last.Round > int(^uint(0)>>1)-2 {
			return nil, errors.New("invalid previous review round")
		}
		next = last.Round + 1
	}
	var latest revisionRound
	for i, body := range rounds {
		var round revisionRound
		if err := json.Unmarshal(body, &round); err != nil || round.Round != next+i || !validGitSHA.MatchString(round.Head) || !actionableReview(round.Review) {
			return nil, fmt.Errorf("round %d must contain actionable unresolved findings and its reviewed HEAD", next+i)
		}
		latest = round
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
	return rounds, nil
}

func hasExactRevisionCheckpoint(cp *protocol.Checkpoint) bool {
	return cp != nil && cp.Revision && validGitSHA.MatchString(cp.HeadSHA) && validGitSHA.MatchString(cp.BaseSHA) &&
		len(cp.Worktree) == 0 && (len(cp.Patch) != 0 || cp.BaseSHA == cp.HeadSHA)
}

// ValidateAcceptedCheckpoint prevents a failed downstream step from providing
// a retry checkpoint on unapplied or unreviewed work.
func ValidateAcceptedCheckpoint(cp *protocol.Checkpoint) error {
	if !hasExactRevisionCheckpoint(cp) || len(cp.ControlFiles[protocol.ReviewRoundsFile]) > protocol.MaxControlFileBytes {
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
		review.Verdict != ship.Accepted || current.Head != cp.HeadSHA || latest.Head != cp.HeadSHA || !reflect.DeepEqual(review, latest.Review) {
		return errors.New("checkpoint HEAD does not have a matching accepted review")
	}
	return nil
}

func captureRevisionCheckpoint(ctx context.Context, workspace Workspace, request RunRequest, step string) (*protocol.Checkpoint, error) {
	ctx, cancel := context.WithTimeout(ctx, checkpointCommandTimeout)
	defer cancel()
	env := checkpointGitEnv(workspace.Environment)
	dir := workspace.Directory
	if status, err := gitStdoutLimited(ctx, dir, env, protocol.MaxControlFileBytes, "status", "--porcelain", "--untracked-files=normal"); err != nil || len(status) != 0 {
		return nil, errors.New("revision pause requires a clean committed workspace")
	}
	files, err := readCheckpointControlFiles(workspace.Control, protocol.ReviewRoundsFile)
	if err != nil {
		return nil, err
	}
	cp := &protocol.Checkpoint{FailedStep: step, Revision: true, ControlFiles: files}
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
	if head != base {
		cp.Patch, err = gitStdoutLimited(ctx, dir, env, remaining, "bundle", "create", "-", "HEAD", "^"+base)
		if err != nil {
			return fmt.Errorf("save exact checkpoint HEAD: %w", err)
		}
	}
	return nil
}

func restoreExactHead(ctx context.Context, workspace Workspace, cp *protocol.Checkpoint, env []string) error {
	dir := workspace.Directory
	if !validGitSHA.MatchString(cp.HeadSHA) {
		return errors.New("exact checkpoint has no valid HEAD")
	}
	if _, err := gitStdout(ctx, dir, env, "cat-file", "-e", cp.HeadSHA+"^{commit}"); err != nil {
		if _, err := resolveRestoreBaseSHA(ctx, dir, env, checkpointFetchGitEnv(env, workspace), cp.BaseSHA); err != nil {
			return err
		}
		if len(cp.Patch) == 0 {
			return errors.New("missing bundle for checkpoint HEAD")
		}
		file, err := os.CreateTemp(workspace.Control, ".checkpoint-bundle-*")
		if err != nil {
			return err
		}
		defer os.Remove(file.Name())
		_, err = file.Write(cp.Patch)
		if err := errors.Join(err, file.Close()); err != nil {
			return err
		}
		if err := runGitWithInput(ctx, dir, env, nil, "bundle", "unbundle", file.Name()); err != nil {
			return fmt.Errorf("restore exact checkpoint HEAD: %w", err)
		}
	}
	return runGitWithInput(ctx, dir, env, nil, "reset", "--hard", cp.HeadSHA)
}

func readRevisionRounds(control string) ([]json.RawMessage, error) {
	body, err := readControlFile(control, protocol.ReviewRoundsFile)
	if err != nil {
		return nil, err
	}
	return revisionRounds(body)
}
