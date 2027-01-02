package ship

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
)

// StartGrace is how long checks have to appear, on a new pull request or on
// an updated branch, before a repository counts as having none. It is also
// how long an updated branch has to show its new head commit, and how long
// GitHub has to finish computing mergeability when mergeStateStatus is UNKNOWN.
const StartGrace = 150 * time.Second

// ChangelogGrace is how long a conflict in CHANGELOG.md is left to the merge
// queue, which resolves it without an agent.
const ChangelogGrace = 15 * time.Minute

// maxBranchUpdates is how many times the branch is brought up to date before
// the pull request is left for a person.
const maxBranchUpdates = 3

// ErrCheckAccessDenied marks a permanent denial of access to CI check results,
// rather than an empty result or a temporary GitHub failure.
var ErrCheckAccessDenied = errors.New("GitHub denied access to CI check results")

// PullRequest is a pull request as GitHub reports it.
type PullRequest struct {
	Number           int    `json:"number"`
	URL              string `json:"url"`
	State            string `json:"state"`
	MergeStateStatus string `json:"mergeStateStatus"`
	HeadRefOid       string `json:"headRefOid"`
	BaseRefName      string `json:"baseRefName"`
	// IsDraft is true while the pull request waits to be marked ready.
	IsDraft bool `json:"isDraft"`
	// Body is the pull request's text, which says when a merge queue runs its CI.
	Body string `json:"body"`
	// UpdatedAt moves when the pull request is pushed to, labelled or marked
	// ready, each of which can start checks.
	UpdatedAt time.Time `json:"updatedAt"`
	// ReviewDecision is CHANGES_REQUESTED while a reviewer's request for
	// changes stands.
	ReviewDecision string `json:"reviewDecision"`
}

const changesRequested = "CHANGES_REQUESTED"

// Check is one check on a pull request's head commit. Bucket is gh's: pass,
// fail, pending, skipping or cancel.
type Check struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
	Link   string `json:"link"`
	// Workflow is the workflow the check belongs to, if any.
	Workflow string `json:"workflow"`
	// NeedsApproval marks a pending workflow run that a person must approve.
	NeedsApproval bool `json:"-"`
}

// GitHub is what watching one pull request needs. A non-transient error from
// Merge or UpdateBranch is GitHub's refusal, which the person is told; a
// TransientError (or context deadline/cancellation) is returned so the watcher
// keeps waiting and retries on a later look.
type GitHub interface {
	PullRequest(ctx context.Context) (PullRequest, error)
	// Checks lists the checks on head, with a workflow run that is not over
	// or did not succeed as one more check.
	Checks(ctx context.Context, head string) ([]Check, error)
	// DefaultBranch names the repository's default branch.
	DefaultBranch(ctx context.Context) (string, error)
	// ChangelogConflict says whether pr's conflict can be in CHANGELOG.md,
	// because both sides changed it.
	ChangelogConflict(ctx context.Context, pr PullRequest) (bool, error)
	// HadRuns says whether any workflow ever ran on head.
	HadRuns(ctx context.Context, head string) (bool, error)
	// NotBaseUpdate says why pr's head is more than the reviewed commit with
	// its base branch merged in, or "" when it is not.
	NotBaseUpdate(ctx context.Context, pr PullRequest, reviewed string) (string, error)
	// NotConflictFix is NotBaseUpdate, but allows another change to files that
	// the base branch changed too, as resolving a conflict makes.
	NotConflictFix(ctx context.Context, pr PullRequest, checked string) (string, error)
	// BrokenBase says why nothing may merge into the base branch: the newest
	// finished run there of a workflow that also ran on checked failed. It is
	// "" when checked already contains that broken commit, because its own CI
	// run then shows that it repairs the base branch.
	BrokenBase(ctx context.Context, pr PullRequest, checked string) (string, error)
	// Merge merges the pull request only if its head and base are still pr's
	// and no reviewer asked for changes. It returns the merge commit SHA landed
	// on the base branch when GitHub reports it. Merge and UpdateBranch return
	// an OnHoldError while a person holds the pull request.
	Merge(ctx context.Context, pr PullRequest) (string, error)
	UpdateBranch(ctx context.Context) error
	// CheckHold returns an OnHoldError while a person holds the pull request.
	CheckHold(ctx context.Context) error
}

// OnHoldError means a person holds the pull request, so LookOnce keeps waiting
// until they let it go.
type OnHoldError struct{ Reason string }

func (e *OnHoldError) Error() string { return e.Reason }

// TransientError marks a temporary GitHub failure from Merge or UpdateBranch
// so LookOnce returns it instead of permanently leaving the pull request open.
type TransientError struct{ Err error }

func (e *TransientError) Error() string { return e.Err.Error() }
func (e *TransientError) Unwrap() error { return e.Err }

func isTransient(ctx context.Context, err error) bool {
	if ctx.Err() != nil {
		return true
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	var transient *TransientError
	return errors.As(err, &transient)
}

// Watch is what the control plane keeps about a pull request between looks.
type Watch struct {
	// Hold says why the pull request must stay open once its checks pass, or
	// is empty when it may merge.
	Hold string `json:"hold,omitempty"`
	// Since is when the wait began for checks to appear, or for the branch
	// update in OldHead to show.
	Since time.Time `json:"since"`
	// Seen are the checks that passed before the last branch update. Each
	// must come back on the new head before the pull request may merge, or a
	// look that sees none would merge without CI.
	Seen []string `json:"seen,omitempty"`
	// OldHead is the head commit before the last branch update. Until GitHub
	// reports a new head, gh still shows the old head's passed checks.
	OldHead string `json:"old_head,omitempty"`
	// Updates counts the branch updates so far.
	Updates int `json:"updates,omitempty"`
	// Head is the only head commit that may merge: the one the review saw,
	// or one that only merged the base branch into it. A commit pushed after that
	// leaves the pull request for a person. It is empty for a watch an older
	// Machinist started, which never merges.
	Head string `json:"head,omitempty"`
	// BaseBranch is the pull request's custom target base branch, or empty
	// when targeting the repository's default branch.
	BaseBranch string `json:"base_branch,omitempty"`
	// UnknownSince is when LookOnce first waited on GitHub reporting
	// MergeStateStatus == "UNKNOWN" after checks had passed.
	UnknownSince time.Time `json:"unknown_since,omitzero"`
	// Mergeable is set once GitHub reported the pull request free of conflicts,
	// so a later conflict comes from a change on the base branch.
	Mergeable bool `json:"mergeable,omitempty"`
	// ConflictSince is when the wait began for the merge queue to resolve a
	// conflict in CHANGELOG.md.
	ConflictSince time.Time `json:"conflict_since,omitzero"`
	// Base is the branch the pull request targeted when it was handed over.
	Base string `json:"base,omitempty"`
	// Checked is set once any check was seen, so the pull request cannot merge
	// as one from a repository without CI.
	Checked bool `json:"checked,omitempty"`
	// Approval is the workflow run the person was last told to approve.
	Approval string `json:"approval,omitempty"`
	// OnHold is the hold the person was last told about.
	OnHold string `json:"on_hold,omitempty"`
	// HoldChecked is when a waiting draft was last checked for a hold.
	HoldChecked time.Time `json:"hold_checked,omitzero"`
	// Green is the head on which the pull request's full CI run passed. The run
	// also counts for a head that only merged the base branch into it.
	Green string `json:"green,omitempty"`
	// Covered is the head found to be such a merge of Green.
	Covered string `json:"covered,omitempty"`
}

// NewWatch starts watching a pull request a run handed over. autoMerge is
// the control plane's github.auto_merge.
func NewWatch(autoMerge bool, request protocol.Ship, now time.Time) Watch {
	return Watch{Hold: Blocker(autoMerge, request), Since: now, Head: request.Head, Base: request.Base}
}

// The outcomes of one look.
const (
	// Waiting means look again later, with Look.Watch.
	Waiting = "waiting"
	// Merged means this look merged the pull request.
	Merged = "merged"
	// LeftOpen means the pull request stays open for a person.
	LeftOpen = "left_open"
	// CheckFailed means a check failed, which fails the job.
	CheckFailed = "check_failed"
	// Settled means a person merged or closed the pull request, which the
	// pull request watcher records.
	Settled = "settled"
)

// Reasons PR Steward may requeue a job to shepherd its pull request back to green.
const (
	StewardCheckFailed   = "check_failed"
	StewardMergeConflict = "merge_conflict"
)

// Steward describes a pull request problem that PR Steward can attempt to fix
// automatically by requeueing the job on the same branch.
type Steward struct {
	// Reason is StewardCheckFailed or StewardMergeConflict.
	Reason string
	// Check is the failed check's name when Reason is StewardCheckFailed.
	Check string
	// Link is the failed check's URL, if GitHub provided one.
	Link string
	// Detail describes the failing check or merge conflict.
	Detail string
	// PRURL is the pull request's URL.
	PRURL string
	// NewConflict is true when a change on the base branch caused the conflict,
	// rather than an earlier attempt leaving it unresolved.
	NewConflict bool
	// Green is the head whose CI run counts for the resolved conflict too.
	Green string
}

// Look is what one look at a pull request found.
type Look struct {
	Outcome string
	// Watch is what to keep when waiting or deferring a Steward action.
	Watch Watch
	// MergeSHA is the commit SHA landed on the base branch when Outcome is Merged.
	MergeSHA string
	// Message tells the person what happened, or is empty when the run's own
	// result already said it.
	Message string
	// Log says what the look did, for the control plane's log.
	Log string
	// Steward is set when the failing check or merge conflict can be retried
	// automatically by PR Steward. It is nil for outcomes that require a
	// person, such as unreviewed commits pushed after the review, missing
	// human approval, or auto-merge being off.
	Steward *Steward
}

// LookOnce looks at the pull request once and does what its checks call for.
// It never waits: a check still running returns Waiting, and the control plane
// looks again later. A failed check is CheckFailed whether or not the pull
// request may merge, so a pull request left for a person never hides one. A
// passing pull request merges when the watch has no hold, naming the head
// commit whose checks passed, so GitHub refuses any other. Only the head the
// review saw, or one that only merged the base branch into it, may merge: a
// commit pushed after that leaves the pull request for a person. A draft waits
// to be marked ready, and its checks then count once they had time to start. A
// branch behind its base is updated when GitHub refuses to merge it as it is.
//
// A pull request gets one full CI run. Once it passed, a head that only merged
// the base branch, or resolved the conflicts of such a merge, merges as soon as
// GitHub allows it. Nothing merges while CI on the base branch is broken.
//
// When LookOnce returns a non-nil error after normalizing the watch (such as
// adopting a branch update's new head), Look.Outcome is Waiting with the
// updated Watch so the caller persists it before retrying.
func LookOnce(ctx context.Context, github GitHub, watch Watch, now time.Time) (Look, error) {
	look, err := lookOnce(ctx, github, watch, now)
	if err != nil || look.Steward == nil {
		return look, err
	}
	// No agent repairs a pull request that a person holds.
	return unlessOnHold(ctx, github, look, look.Watch, look.Steward.PRURL)
}

// holdInterval is how often a waiting draft is checked for a hold, which the
// merge queue skips.
const holdInterval = 10 * time.Minute

// unlessOnHold is look, or a wait with watch while a person holds the pull
// request.
func unlessOnHold(ctx context.Context, github GitHub, look Look, watch Watch, url string) (Look, error) {
	err := github.CheckHold(ctx)
	if hold := (*OnHoldError)(nil); errors.As(err, &hold) {
		return waitingOnHold(url, watch, hold.Reason), nil
	}
	if err != nil {
		return waiting(watch), err
	}
	return look, nil
}

func lookOnce(ctx context.Context, github GitHub, watch Watch, now time.Time) (Look, error) {
	pr, err := github.PullRequest(ctx)
	if err != nil {
		return Look{}, err
	}
	if pr.State != "OPEN" {
		return Look{Outcome: Settled}, nil
	}
	if watch.Head == "" {
		reason := "the commit the review saw is not recorded"
		look := leaveOpen(pr, reason)
		if watch.Hold != "" {
			reason = strings.TrimRight(watch.Hold, ". ")
		}
		look.Message = fmt.Sprintf("Left open: %s. Merge it with the button on the job page. %s", reason, pr.URL)
		return look, nil
	}
	if watch.Base == "" {
		// A runner or watch from before Base was recorded. The branch it should
		// target is known without trusting what it targets now. Head is then the
		// pull request's head when the merge step ran, so a commit pushed between
		// the review and that step is not noticed, as in those releases.
		if watch.Base = watch.BaseBranch; watch.Base == "" {
			if watch.Base, err = github.DefaultBranch(ctx); err != nil {
				return Look{}, err
			}
		}
	}
	if pr.BaseRefName != watch.Base {
		return leaveOpen(pr, baseChangedMessage(pr, watch)), nil
	}
	if watch.OldHead != "" {
		if pr.HeadRefOid == "" || pr.HeadRefOid == watch.OldHead {
			if now.Sub(watch.Since) >= StartGrace {
				return leaveOpen(pr, "the pull request did not move to the updated branch"), nil
			}
			return waiting(watch), nil
		}
		watch.OldHead = ""
	}
	if pr.HeadRefOid != watch.Head {
		moved, err := headMoved(ctx, github, pr, watch, now)
		if err != nil || moved.Outcome != Waiting {
			return moved, err
		}
		watch = moved.Watch
	}
	covered, err := covers(ctx, github, pr, &watch)
	if err != nil {
		return waiting(watch), err
	}
	if pr.MergeStateStatus == "DIRTY" {
		if !covered && !pr.IsDraft {
			// Let the CI run end first, so that it need not be repeated.
			running, err := finishRun(ctx, github, pr, &watch, now)
			if err != nil || running {
				return waiting(watch), err
			}
		}
		return mergeConflict(ctx, github, pr, watch, baseConflictMessage(watch.BaseBranch), now)
	}
	if pr.MergeStateStatus != "UNKNOWN" && pr.MergeStateStatus != "BEHIND" {
		// GitHub can report a branch as behind before it sees a conflict.
		watch.Mergeable, watch.ConflictSince = true, time.Time{}
	}
	// Checks for a recent push, label or ready mark may not have registered.
	settling := now.Sub(pr.UpdatedAt) < StartGrace
	checks, err := github.Checks(ctx, pr.HeadRefOid)
	if err != nil {
		if errors.Is(err, ErrCheckAccessDenied) && !isTransient(ctx, err) {
			return leaveOpen(pr, "GitHub denied access to CI checks; configure a repository-scoped GitHub App with Checks and Actions read permissions, then verify the pull request"), nil
		}
		return waiting(watch), err
	}
	names := make([]string, len(checks))
	pending, passed := 0, 0
	var approval Check
	// A cancelled check on a draft that no merge queue will run again.
	stalled := ""
	watch.Checked = watch.Checked || len(checks) > 0
	for i, check := range checks {
		names[i] = check.Name
		if check.Bucket == "cancel" && covered {
			continue
		}
		if check.Bucket == "cancel" && settling {
			pending++
			continue
		}
		if check.Bucket == "cancel" && pr.IsDraft {
			// A queue starts the checks again when it marks the draft ready.
			if !pr.Queued(checks) {
				stalled = check.Name
			}
			continue
		}
		switch check.Bucket {
		case "fail", "cancel":
			failed := &CheckFailedError{Check: check.Name, Link: check.Link}
			return Look{
				Outcome: CheckFailed,
				Watch:   watch,
				Message: fmt.Sprintf("Left open: %s. %s", failed.Error(), pr.URL),
				Log:     failed.Error(),
				Steward: &Steward{
					Reason: StewardCheckFailed,
					Check:  check.Name,
					Link:   check.Link,
					Detail: failed.Error(),
					PRURL:  pr.URL,
				},
			}, nil
		case "pending":
			pending++
			if check.NeedsApproval {
				approval = check
			}
		case "pass":
			passed++
		}
	}
	// A running check is waited for first, so that its failure still counts.
	if stalled != "" && pending == 0 {
		return leaveOpen(pr, fmt.Sprintf("check %q was cancelled, and no merge queue will run it again on this draft. Run it again and mark the pull request ready", stalled)), nil
	}
	if (pr.IsDraft || !covered && deferred(checks)) && watch.Hold == "" && pr.ReviewDecision != changesRequested {
		// GitHub refuses to merge a draft, and the merge queue may defer the
		// checks of any head until its turn.
		if now.Sub(watch.HoldChecked) < holdInterval {
			return waitingForChecks(watch, approval), nil
		}
		held := watch
		held.HoldChecked, watch.HoldChecked, watch.OnHold = now, now, ""
		return unlessOnHold(ctx, github, waitingForChecks(watch, approval), held, pr.URL)
	}
	missing := absent(watch.Seen, names)
	blocked := pr.MergeStateStatus == "BLOCKED"
	switch {
	case covered && blocked && (pending > 0 || deferred(checks) || now.Sub(watch.Since) < StartGrace):
		// The repository requires a check that has not passed on this head yet.
		return waitingForChecks(watch, approval), nil
	case covered:
	case pending > 0:
		// Keep waiting while any check is still running. Advance Since when
		// previously-seen checks have not registered yet (such as an aggregator
		// job that depends on upstream jobs) so StartGrace does not expire
		// before those upstream checks finish.
		if len(missing) > 0 {
			watch.Since = now
		}
		return waitingForChecks(watch, approval), nil
	case len(checks) == 0 || len(missing) > 0:
		if now.Sub(watch.Since) < StartGrace {
			return waiting(watch), nil
		}
		if len(missing) > 0 {
			return leaveOpen(pr, (&missingChecksError{Checks: missing}).Error()), nil
		}
		// No checks started in all that time, so there are none to wait for.
	}
	if watch.Hold != "" {
		// The run's result already said why it stays open.
		return Look{Outcome: LeftOpen, Log: "checks passed; left open: " + watch.Hold}, nil
	}
	if pr.ReviewDecision == changesRequested {
		return leaveOpen(pr, changesRequestedMessage), nil
	}
	if settling && !covered {
		return waiting(watch), nil
	}
	if watch.Checked && passed == 0 && !covered {
		if now.Sub(watch.Since) < StartGrace {
			return waiting(watch), nil
		}
		return leaveOpen(pr, "no check passed on its final commit"), nil
	}
	if passed > 0 && !covered {
		watch.Green = pr.HeadRefOid
	}
	if pr.MergeStateStatus == "UNKNOWN" {
		return waitForMergeState(pr, watch, now), nil
	}
	if watch.Green != "" {
		broken, err := github.BrokenBase(ctx, pr, watch.Green)
		if err != nil {
			return waiting(watch), err
		}
		if broken != "" {
			return waitingOnHold(pr.URL, watch, broken), nil
		}
	}
	if pr.MergeStateStatus != "BEHIND" {
		mergeSHA, err := github.Merge(ctx, pr)
		if err == nil {
			return Look{Outcome: Merged, MergeSHA: mergeSHA, Message: "Merged: " + pr.URL, Log: "merged"}, nil
		}
		if isTransient(ctx, err) {
			return waiting(watch), err
		}
		if hold := (*OnHoldError)(nil); errors.As(err, &hold) {
			return waitingOnHold(pr.URL, watch, hold.Reason), nil
		}
		refused := "GitHub refused the merge: " + err.Error()
		// Another pull request can land between the look and the merge,
		// which leaves this branch behind. Look again, and update the branch
		// if that is why GitHub refused.
		if pr, err = github.PullRequest(ctx); err != nil {
			return waiting(watch), err
		}
		if pr.State != "OPEN" {
			return Look{Outcome: Settled}, nil
		}
		if pr.BaseRefName != watch.Base {
			return leaveOpen(pr, baseChangedMessage(pr, watch)), nil
		}
		if pr.ReviewDecision == changesRequested {
			return leaveOpen(pr, changesRequestedMessage), nil
		}
		if pr.IsDraft {
			return waiting(watch), nil
		}
		if pr.HeadRefOid != watch.Head {
			return headMoved(ctx, github, pr, watch, now)
		}
		if pr.MergeStateStatus == "DIRTY" {
			return mergeConflict(ctx, github, pr, watch, baseConflictMessage(watch.BaseBranch), now)
		}
		if pr.MergeStateStatus == "UNKNOWN" {
			return waitForMergeState(pr, watch, now), nil
		}
		if pr.MergeStateStatus != "BEHIND" {
			return leaveOpen(pr, refused), nil
		}
	}
	if watch.Updates == maxBranchUpdates {
		return leaveOpen(pr, baseBehindMessage(watch.BaseBranch)), nil
	}
	if err := github.UpdateBranch(ctx); err != nil {
		if isTransient(ctx, err) {
			return waiting(watch), err
		}
		if hold := (*OnHoldError)(nil); errors.As(err, &hold) {
			return waitingOnHold(pr.URL, watch, hold.Reason), nil
		}
		updateDetail := "GitHub could not update the branch: " + err.Error()
		if isConflictError(err) {
			latest, readErr := github.PullRequest(ctx)
			if readErr != nil {
				return waiting(watch), readErr
			}
			if latest.State != "OPEN" {
				return Look{Outcome: Settled}, nil
			}
			if latest.BaseRefName != watch.Base {
				return leaveOpen(latest, baseChangedMessage(latest, watch)), nil
			}
			if latest.HeadRefOid != watch.Head {
				return headMoved(ctx, github, latest, watch, now)
			}
			result, waitErr := mergeConflict(ctx, github, latest, watch, updateDetail, now)
			if result.Steward != nil {
				result.Steward.Detail = err.Error()
			}
			return result, waitErr
		}
		return leaveOpen(pr, updateDetail), nil
	}
	watch.Since, watch.Seen, watch.OldHead, watch.UnknownSince = now, names, pr.HeadRefOid, time.Time{}
	watch.Updates++
	watch.OnHold = ""
	return Look{Outcome: Waiting, Watch: watch, Log: "updated the branch"}, nil
}

// covers says whether the CI run that passed on watch.Green also counts for the
// pull request's newer head.
func covers(ctx context.Context, github GitHub, pr PullRequest, watch *Watch) (bool, error) {
	switch watch.Green {
	case "", pr.HeadRefOid:
		return false, nil
	}
	if watch.Covered == pr.HeadRefOid {
		return true, nil
	}
	reason, err := github.NotConflictFix(ctx, pr, watch.Green)
	if err != nil && isTransient(ctx, err) {
		return false, err
	}
	if err != nil || reason != "" {
		// The head needs its own CI run.
		watch.Green = ""
		return false, nil
	}
	watch.Covered = pr.HeadRefOid
	return true, nil
}

// finishRun says whether the CI run of a pull request with a conflict is still
// going, and records in watch when it passed.
func finishRun(ctx context.Context, github GitHub, pr PullRequest, watch *Watch, now time.Time) (bool, error) {
	checks, err := github.Checks(ctx, pr.HeadRefOid)
	if err != nil {
		if isTransient(ctx, err) {
			return false, err
		}
		return false, nil
	}
	if deferred(checks) {
		return false, nil
	}
	names := make([]string, len(checks))
	passed, pending := false, false
	for i, check := range checks {
		names[i] = check.Name
		switch {
		case check.Bucket == "fail" || check.Bucket == "cancel" || check.NeedsApproval:
			return false, nil
		case check.Bucket == "pending":
			pending = true
		case check.Bucket == "pass":
			passed = true
		}
	}
	if pending || passed && now.Sub(pr.UpdatedAt) < StartGrace {
		return true, nil
	}
	if passed && len(absent(watch.Seen, names)) == 0 {
		watch.Green = pr.HeadRefOid
	}
	return false, nil
}

// queueMarker is how a pull request's text asks a merge queue for its CI, read
// as loosely as the factory's publisher reads it.
var queueMarker = regexp.MustCompile(`(?i)<!--\s*(?:machinist|superplane):queue-ci:v1\s*-->`)

// Queued says whether a merge queue may mark this draft ready. Only CI that
// chooses what to defer, in a job named classify, shows that the queue takes just
// the drafts that ask: there a draft with neither the marker nor deferred tests
// is left for a person. Elsewhere the queue may take any draft.
func (pr PullRequest) Queued(checks []Check) bool {
	return queueMarker.MatchString(pr.Body) || deferred(checks) ||
		!slices.ContainsFunc(checks, func(check Check) bool { return check.Name == "classify" })
}

// deferred says whether CI left its tests for later.
func deferred(checks []Check) bool {
	found := make([]ghclient.Check, len(checks))
	for i, check := range checks {
		found[i] = ghclient.Check(check)
	}
	return ghclient.Deferred(found)
}

// headMoved follows a new head that only merged the base branch into the one
// that may merge, as a merge queue does. Any other leaves the pull request for
// a person.
func headMoved(ctx context.Context, github GitHub, pr PullRequest, watch Watch, now time.Time) (Look, error) {
	reason, err := github.NotBaseUpdate(ctx, pr, watch.Head)
	if err == nil && reason == "" && !watch.Checked {
		// The new head may start no checks, which must not read as no CI.
		watch.Checked, err = github.HadRuns(ctx, watch.Head)
	}
	if err != nil && isTransient(ctx, err) {
		return waiting(watch), err
	}
	if err != nil {
		return leaveOpen(pr, "GitHub could not show what was pushed after the review: "+err.Error()), nil
	}
	if reason != "" {
		return leaveOpen(pr, reason), nil
	}
	watch.Head, watch.Since, watch.UnknownSince, watch.ConflictSince = pr.HeadRefOid, now, time.Time{}, time.Time{}
	return Look{Outcome: Waiting, Watch: watch, Log: "followed a base branch update"}, nil
}

func baseConflictMessage(baseBranch string) string {
	if baseBranch != "" {
		return fmt.Sprintf("the branch has merge conflicts with base branch %q", baseBranch)
	}
	return "the branch has merge conflicts with the base branch"
}

func baseBehindMessage(baseBranch string) string {
	if baseBranch != "" {
		return fmt.Sprintf("the branch fell behind base branch %q three times", baseBranch)
	}
	return "the branch fell behind the base branch three times"
}

const changesRequestedMessage = "a reviewer asked for changes"

func baseChangedMessage(pr PullRequest, watch Watch) string {
	return fmt.Sprintf("its base branch changed from %q to %q after the review", watch.Base, pr.BaseRefName)
}

// waitingForChecks tells the person once about a workflow run that waits for
// their approval.
func waitingForChecks(watch Watch, approval Check) Look {
	run := approval.Link
	if run == "" {
		run = approval.Name
	}
	told := watch.Approval == run
	watch.Approval = run
	look := waiting(watch)
	if run != "" && !told {
		look.Message = fmt.Sprintf("Waiting for you to approve the workflow run %q: %s", approval.Name, run)
	}
	return look
}

// waitingOnHold tells the person once why the pull request does not merge yet.
func waitingOnHold(url string, watch Watch, reason string) Look {
	told := watch.OnHold == reason
	// A hold can last for days, so an earlier wait on GitHub must not count.
	watch.OnHold, watch.UnknownSince = reason, time.Time{}
	look := waiting(watch)
	if !told {
		look.Message = fmt.Sprintf("On hold: %s. %s", reason, url)
	}
	return look
}

func waiting(watch Watch) Look { return Look{Outcome: Waiting, Watch: watch} }

func waitForMergeState(pr PullRequest, watch Watch, now time.Time) Look {
	if watch.UnknownSince.IsZero() {
		watch.UnknownSince = now
	}
	if now.Sub(watch.UnknownSince) >= StartGrace {
		return leaveOpen(pr, "GitHub did not finish computing whether the pull request can be merged")
	}
	return waiting(watch)
}

func leaveOpen(pr PullRequest, reason string) Look {
	reason = strings.TrimRight(reason, ". ")
	return Look{Outcome: LeftOpen, Message: fmt.Sprintf("Left open: %s. %s", reason, pr.URL), Log: "left open: " + reason}
}

// mergeConflict hands a conflict to PR Steward, once the merge queue had time to
// resolve one in CHANGELOG.md.
func mergeConflict(ctx context.Context, github GitHub, pr PullRequest, watch Watch, detail string, now time.Time) (Look, error) {
	if watch.ConflictSince.IsZero() {
		changelog, err := github.ChangelogConflict(ctx, pr)
		if err != nil && isTransient(ctx, err) {
			return waiting(watch), err
		}
		if changelog {
			watch.ConflictSince = now
		}
	}
	if !watch.ConflictSince.IsZero() && now.Sub(watch.ConflictSince) < ChangelogGrace {
		return waiting(watch), nil
	}
	result := leaveOpen(pr, detail)
	result.Watch = watch
	result.Steward = &Steward{
		Reason:      StewardMergeConflict,
		Detail:      detail,
		PRURL:       pr.URL,
		NewConflict: watch.Mergeable,
		Green:       watch.Green,
	}
	return result, nil
}

func isConflictError(err error) bool {
	if err == nil {
		return false
	}
	return strings.Contains(strings.ToLower(err.Error()), "conflict")
}

// CheckFailedError is a check on the pull request that failed.
type CheckFailedError struct{ Check, Link string }

func (err *CheckFailedError) Error() string {
	if err.Link != "" {
		return fmt.Sprintf("check %q failed: %s", err.Check, err.Link)
	}
	return fmt.Sprintf("check %q failed", err.Check)
}

// missingChecksError names checks seen before a branch update that never
// started on the updated branch.
type missingChecksError struct{ Checks []string }

func (err *missingChecksError) Error() string {
	quoted := make([]string, len(err.Checks))
	for i, name := range err.Checks {
		quoted[i] = strconv.Quote(name)
	}
	return fmt.Sprintf("the checks %s did not start on the updated branch", strings.Join(quoted, ", "))
}

// absent returns the names in want that are not in have.
func absent(want, have []string) []string {
	var missing []string
	for _, name := range want {
		if !slices.Contains(have, name) {
			missing = append(missing, name)
		}
	}
	return missing
}
