package runner

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"reflect"

	"github.com/owainlewis/machinist/internal/protocol"
)

const revisionReviewRetryEnv = "MACHINIST_REVISION_REVIEW_RETRY"

// ValidateRevisionReviewRetry checks the tested commit and completed history,
// then derives the permitted round window from the server-assigned checkpoint.
// Only a validated retry may carry that window past the previous run's failure.
func ValidateRevisionReviewRetry(cp, previous *protocol.Checkpoint, step, branch string) error {
	pending, history, err := pendingRevisionHistory(cp, step)
	if err != nil {
		return err
	}
	if pending.Branch != branch {
		return errors.New("pending review proof belongs to a different branch")
	}
	if previous == nil {
		if pending.Start != 2 || pending.Size != 1 {
			return errors.New("pending review has no owner-approved rounds")
		}
		return nil
	}
	if previous.Revision {
		base, err := revisionCheckpointLastRound(previous, step)
		if err != nil || pending.Start != base+1 || pending.Size != 2 ||
			pending.Round == pending.Start && cp.ControlFiles[protocol.ReviewRoundsFile] != previous.ControlFiles[protocol.ReviewRoundsFile] {
			return errors.New("pending review does not match its approved batch")
		}
		return nil
	}
	prior, _, err := pendingRevisionHistory(previous, step)
	if err != nil || pending.Start != prior.Start || pending.Size != prior.Size || pending.Round < prior.Round ||
		pending.Reviewer != prior.Reviewer || pending.Reviser != prior.Reviser {
		return errors.New("pending review cannot change its approved round window or agents")
	}
	if pending.Round == prior.Round {
		if pending.Head != prior.Head || pending.HistorySHA256 != prior.HistorySHA256 {
			return errors.New("retry changed the tested commit or completed review history")
		}
	} else {
		var completed revisionRound
		if json.Unmarshal(history[0], &completed) != nil || completed.Head != prior.Head {
			return errors.New("retry did not review the tested checkpoint HEAD")
		}
	}
	return nil
}

func pendingRevisionHistory(cp *protocol.Checkpoint, step string) (*protocol.PendingRevisionReview, []json.RawMessage, error) {
	pending := cp.PendingRevisionReview()
	if pending == nil || cp.Revision || !cp.Exact || cp.FailedStep != step || cp.HeadSHA == cp.BaseSHA || len(cp.Patch) == 0 ||
		len(cp.Worktree) != 0 || !validGitSHA.MatchString(cp.HeadSHA) || !validGitSHA.MatchString(cp.BaseSHA) ||
		pending.Head != cp.HeadSHA || pending.VerifiedHead != cp.HeadSHA || pending.Version != 1 ||
		pending.Start < 2 || int64(pending.Start) > maxReviewRound-1 || pending.Size < 1 || pending.Size > 2 ||
		pending.Round < pending.Start || int64(pending.Round) >= int64(pending.Start)+int64(pending.Size) ||
		!protocol.ValidControlFileName(pending.Reviewer) || !protocol.ValidControlFileName(pending.Reviser) {
		return nil, nil, errors.New("pending review has no exact tested workspace checkpoint")
	}
	body := cp.ControlFiles[protocol.ReviewRoundsFile]
	digest := sha256.Sum256([]byte(body))
	if len(body) > protocol.MaxControlFileBytes || pending.HistorySHA256 != hex.EncodeToString(digest[:]) {
		return nil, nil, errors.New("pending review does not match its checkpoint history")
	}
	rounds, err := revisionRounds(body)
	if err != nil {
		return nil, nil, err
	}
	if pending.Size == 1 && (pending.Start != 2 || len(rounds) != 1) ||
		pending.Round > pending.Start && len(rounds) != 1 {
		return nil, nil, errors.New("pending review history exceeds its authorized rounds")
	}
	for i, body := range rounds {
		var round revisionRound
		if json.Unmarshal(body, &round) != nil || !validGitSHA.MatchString(round.Head) ||
			round.Round != pending.Round-len(rounds)+i || round.Round < 1 {
			return nil, nil, errors.New("pending review history has invalid round numbers or HEADs")
		}
		risk, err := validateUnresolvedRound(round)
		if err != nil || pending.Size == 1 && risk != nil ||
			pending.Size == 2 && pending.Round == pending.Start && len(rounds) == 1 && (round.Round != 1 || risk == nil) {
			return nil, nil, errors.New("pending review does not follow eligible unresolved findings or confidence hold")
		}
	}
	return pending, rounds, nil
}

func sameRevisionHistoryEntry(a, b json.RawMessage) bool {
	if bytes.Equal(a, b) {
		return true
	}
	var first, second any
	return json.Unmarshal(a, &first) == nil && json.Unmarshal(b, &second) == nil && reflect.DeepEqual(first, second)
}
