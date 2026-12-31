package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/maintenance"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

var errShippingStopped = errors.New("job is no longer shipping")

// guardedPull wraps ship.GitHub so Merge and UpdateBranch re-verify that the
// job is still waiting to ship on the same generation before mutating GitHub.
type guardedPull struct {
	inner   ship.GitHub
	store   *tickets.Store
	ticket  tickets.Ticket
	stopped bool
	// approved is the head a person's approval covers, or empty without one.
	approved string
}

func (g *guardedPull) CheckHold(ctx context.Context) error {
	if g.stopped {
		return errShippingStopped
	}
	return g.inner.CheckHold(ctx)
}

func (g *guardedPull) PullRequest(ctx context.Context) (ship.PullRequest, error) {
	if g.stopped {
		return ship.PullRequest{}, errShippingStopped
	}
	return g.inner.PullRequest(ctx)
}

func (g *guardedPull) Checks(ctx context.Context, head string) ([]ship.Check, error) {
	if g.stopped {
		return nil, errShippingStopped
	}
	return g.inner.Checks(ctx, head)
}

func (g *guardedPull) ChangelogConflict(ctx context.Context, pr ship.PullRequest) (bool, error) {
	if g.stopped {
		return false, errShippingStopped
	}
	return g.inner.ChangelogConflict(ctx, pr)
}

func (g *guardedPull) DefaultBranch(ctx context.Context) (string, error) {
	if g.stopped {
		return "", errShippingStopped
	}
	return g.inner.DefaultBranch(ctx)
}

func (g *guardedPull) HadRuns(ctx context.Context, head string) (bool, error) {
	if g.stopped {
		return false, errShippingStopped
	}
	return g.inner.HadRuns(ctx, head)
}

func (g *guardedPull) NotBaseUpdate(ctx context.Context, pr ship.PullRequest, reviewed string) (string, error) {
	if g.stopped {
		return "", errShippingStopped
	}
	return g.inner.NotBaseUpdate(ctx, pr, reviewed)
}

func (g *guardedPull) NotConflictFix(ctx context.Context, pr ship.PullRequest, checked string) (string, error) {
	if g.stopped {
		return "", errShippingStopped
	}
	return g.inner.NotConflictFix(ctx, pr, checked)
}

func (g *guardedPull) BrokenBase(ctx context.Context, pr ship.PullRequest, checked string) (string, error) {
	if g.stopped {
		return "", errShippingStopped
	}
	if g.approved != "" {
		// Only automatic merges stop. A person may merge the repair.
		return "", nil
	}
	return g.inner.BrokenBase(ctx, pr, checked)
}

func (g *guardedPull) checkStillShipping(ctx context.Context) error {
	ok, err := g.store.StillShipping(ctx, g.ticket)
	if err != nil {
		return err
	}
	if !ok {
		g.stopped = true
		return errShippingStopped
	}
	return nil
}

func (g *guardedPull) Merge(ctx context.Context, pr ship.PullRequest) (string, error) {
	if g.approved != "" && pr.HeadRefOid != g.approved {
		return "", &ship.TransientError{Err: errors.New("the pull request changed after its approval was checked")}
	}
	if err := g.checkStillShipping(ctx); err != nil {
		return "", err
	}
	finish, admitted := maintenance.Begin(ctx)
	if !admitted {
		return "", &ship.TransientError{Err: maintenance.ErrFenced}
	}
	defer finish()
	return g.inner.Merge(ctx, pr)
}

func (g *guardedPull) UpdateBranch(ctx context.Context) error {
	if err := g.checkStillShipping(ctx); err != nil {
		return err
	}
	finish, admitted := maintenance.Begin(ctx)
	if !admitted {
		return &ship.TransientError{Err: maintenance.ErrFenced}
	}
	defer finish()
	return g.inner.UpdateBranch(ctx)
}

const (
	defaultPRInterval = time.Minute
	maxPRBackoff      = 5 * time.Minute
)

// runPRChecks checks open pull requests every PRInterval until ctx ends. After
// a failure it waits twice as long as before, up to five minutes.
func (e *Engine) runPRChecks(ctx context.Context) {
	interval := e.PRInterval
	if interval <= 0 {
		interval = defaultPRInterval
	}
	wait := interval
	for {
		if !e.wait(ctx, wait) {
			return
		}
		err := e.CheckPRs(ctx)
		switch {
		case ctx.Err() != nil:
			return
		case err != nil:
			wait = min(max(wait*2, interval), maxPRBackoff)
			e.logf("machinist: pull requests: %v; next check in %s\n", err, wait)
		default:
			wait = interval
		}
	}
}

func (e *Engine) wait(ctx context.Context, d time.Duration) bool {
	if e.sleep != nil {
		return e.sleep(ctx, d)
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return true
	}
}

// A closed pull request is looked at again this often, for this long.
const (
	closedPRInterval = time.Hour
	closedPRWindow   = 7 * 24 * time.Hour
)

// changedSince keeps the jobs whose closed pull request changed since it was
// last read, with one request per repository. It also returns the change each
// kept job is read at. After a restart every job is kept once.
func (e *Engine) changedSince(ctx context.Context, closed []tickets.Ticket) ([]tickets.Ticket, map[string]time.Time, error) {
	if e.closedSeen == nil {
		e.closedSeen = map[string]time.Time{}
	}
	repos := map[string]map[string]time.Time{}
	changed := map[string]time.Time{}
	var kept []tickets.Ticket
	var failures []error
	for _, ticket := range closed {
		updated, listed := repos[ticket.Repo]
		if !listed && e.Updated != nil {
			var err error
			if updated, err = e.Updated(ctx, ticket.Repo); err != nil {
				failures = append(failures, fmt.Errorf("%s: %w", ticket.Repo, err))
			}
			repos[ticket.Repo] = updated
		}
		// Without the list, as when it failed, the job waits for the next one.
		if e.Updated != nil && updated == nil {
			continue
		}
		at := updated[ticket.Branch()]
		if seen, read := e.closedSeen[ticket.ID]; e.Updated != nil && read && seen.Equal(at) {
			continue
		}
		changed[ticket.ID] = at
		kept = append(kept, ticket)
	}
	return kept, changed, errors.Join(failures...)
}

// CheckPRs asks GitHub about the pull request on each job's branch while it is
// open, one call per job, and records when it merges or closes. When one
// merges, it also reads who reviewed it. Machinist finds the pull request by
// the branch it named, never by asking the agent.
//
// A non-rate-limit failure on one job or repository is collected so other
// repositories keep being tracked; a rate-limit error stops the round early so
// the rate limit is not made worse.
func (e *Engine) CheckPRs(ctx context.Context) error {
	if e.FindPR == nil {
		return nil
	}
	open, err := e.Store.TicketsWithOpenPRs(ctx)
	if err != nil {
		return err
	}
	// A closed pull request can be reopened, or merged after all, so the
	// recent ones are looked at too, less often.
	var failures []error
	changed := map[string]time.Time{}
	if now := e.now(); now.Sub(e.closedChecked) >= closedPRInterval {
		closed, err := e.Store.TicketsWithClosedPRs(ctx, now.Add(-closedPRWindow))
		if err != nil {
			return err
		}
		e.closedChecked = now
		closed, changed, err = e.changedSince(ctx, closed)
		failures = append(failures, err)
		open = append(open, closed...)
	}
	for _, listed := range open {
		finish, admitted := maintenance.Begin(ctx)
		if !admitted {
			break
		}
		err := e.checkPR(ctx, listed)
		finish()
		if at, closed := changed[listed.ID]; closed && err == nil {
			e.closedSeen[listed.ID] = at
		}
		if err != nil {
			failures = append(failures, err)
			if ghclient.IsRateLimit(err) || ctx.Err() != nil {
				break
			}
		}
	}
	return errors.Join(append(failures, e.keepHoldsDuringRuns(ctx))...)
}

// keepHoldsDuringRuns keeps the hold of a pull request that a run is working
// on, because the run may write to it and then fail.
func (e *Engine) keepHoldsDuringRuns(ctx context.Context) error {
	if e.PullRequests == nil {
		return nil
	}
	working, err := e.Store.WorkingTicketsWithPRs(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, ticket := range working {
		if hold := ticket.MergeHold; hold.PR == ticket.PRNumber && hold.Reason == "" && hold.Approval == nil {
			continue
		}
		finish, admitted := maintenance.Begin(ctx)
		if !admitted {
			break
		}
		_, _, err := e.settleHold(ctx, ticket, ticket.PRNumber, "", e.PullRequests(ticket, ticket.PRNumber))
		finish()
		if err != nil {
			failures = append(failures, fmt.Errorf("job %s (%s): %w", ticket.ID, ticket.Repo, err))
			if ghclient.IsRateLimit(err) || ctx.Err() != nil {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) checkPR(ctx context.Context, listed tickets.Ticket) error {
	pr, err := e.FindPR(ctx, listed.Repo, listed.Branch())
	if err != nil {
		return fmt.Errorf("job %s (%s): %w", listed.ID, listed.Repo, err)
	}
	if pr == nil {
		return nil
	}
	state := tickets.PROpen
	switch {
	case pr.Merged:
		state = tickets.PRMerged
	case pr.Closed:
		state = tickets.PRClosed
	}
	at := pr.ChangedAt
	if at.IsZero() {
		at = e.now()
	}
	mergedIn := 0
	if state == tickets.PRClosed && e.MergedIn != nil {
		combined, err := e.MergedIn(ctx, listed.Repo, pr.Number)
		if err != nil {
			return fmt.Errorf("job %s (%s): pull request #%d: %w", listed.ID, listed.Repo, pr.Number, err)
		}
		if combined != nil {
			state, mergedIn, at, pr.MergeSHA = tickets.PRMerged, combined.Number, combined.ChangedAt, combined.MergeSHA
		}
	}
	update := tickets.PRUpdate{MergedIn: mergedIn, Number: pr.Number, State: state, At: at, OpenedAt: pr.OpenedAt, CI: pr.CI}
	if state == tickets.PRMerged && e.Reviews != nil {
		reviews, err := e.Reviews(ctx, listed.Repo, pr.Number, at)
		if err != nil {
			return fmt.Errorf("job %s (%s): reviews: %w", listed.ID, listed.Repo, err)
		}
		update.Reviews = &reviews
	}
	if state == tickets.PRMerged && listed.State != tickets.StateCancelled {
		update.Triggers = e.resolveOnMerge(ctx, e.currentFactory(), listed, pr.MergeSHA)
	}
	ticket, same, err := e.Store.SetPRState(ctx, listed, update)
	if err != nil {
		return fmt.Errorf("job %s (%s): %w", listed.ID, listed.Repo, err)
	}
	if !same {
		// The job was cancelled or run again while GitHub was asked, so
		// what was asked about it is out of date.
		return nil
	}
	if state != tickets.PROpen {
		e.logf("machinist: job %s: pull request #%d %s\n", ticket.ID, pr.Number, state)
		if state == tickets.PRMerged && ticket.State != tickets.StateCancelled {
			e.postMergeCost(ctx, ticket, pr.Number)
		}
		if state == tickets.PRMerged && ticket.State != tickets.StateCancelled && len(update.Triggers) > 0 {
			e.deliverTriggersBestEffort(ctx, ticket.ID)
		}
		if state == tickets.PRMerged && ticket.State == tickets.StateDone && ticket.PRState == tickets.PRMerged && ticket.MergedAt != nil {
			e.enqueueScorerAfterMerge(ctx, ticket, pr.MergeSHA)
		}
		return nil
	}
	// The job as it now stands, so a cancel or rerun is seen and a look
	// is recorded against its newest pull request result. Terminal jobs
	// (failed or cancelled) only reconcile PR state and never run shipping
	// checks, auto-merge, or PR Steward.
	if e.PullRequests == nil {
		return nil
	}
	ticket, approved, err := e.settleHold(ctx, ticket, pr.Number, pr.Head, e.PullRequests(ticket, pr.Number))
	if err != nil {
		return fmt.Errorf("job %s (%s): pull request #%d: %w", ticket.ID, listed.Repo, pr.Number, err)
	}
	if ticket.State == tickets.StatePRReady && ticket.Shipping != "" {
		if err := e.lookAt(ctx, ticket, pr.Number, approved); err != nil {
			return fmt.Errorf("job %s (%s): pull request #%d: %w", ticket.ID, listed.Repo, pr.Number, err)
		}
	}
	return nil
}

// startWatch is what a job keeps while the control plane waits for the
// checks of the pull request its run handed over. The run is over, so no
// runner waits on CI.
func (e *Engine) startWatch(request protocol.Ship, hold tickets.MergeHold) string {
	watch := ship.NewWatch(e.autoMerge(), request, e.now())
	if hold.Reason != "" {
		watch.Hold = hold.Reason
	}
	watch.Green = hold.Green
	return encodeWatch(watch)
}

func encodeWatch(watch ship.Watch) string {
	// A Watch is strings, times and numbers, so it always encodes.
	body, _ := json.Marshal(watch)
	return string(body)
}

// lookAt takes one look at the checks of a job's open pull request. It merges
// the pull request once every check passed, when the watch allows it, and
// fails the job when a check failed. A check still running waits for the
// next look.
// approved is the head a person's approval covers, which lifts every hold
// Machinist put on it.
func (e *Engine) lookAt(ctx context.Context, ticket tickets.Ticket, number int, approved string) error {
	if e.PullRequests == nil || ticket.State != tickets.StatePRReady {
		return nil
	}
	var watch ship.Watch
	if err := json.Unmarshal([]byte(ticket.Shipping), &watch); err != nil {
		// What an older Machinist kept cannot be read, so leave the pull
		// request for a person rather than guess.
		e.logf("machinist: job %s: pull request #%d: stopped waiting for checks: %v\n", ticket.ID, number, err)
		return e.setShipping(ctx, ticket, tickets.Shipped{})
	}
	watchForLook := watch
	if watchForLook.BaseBranch == "" && ticket.BaseBranch != "" {
		watchForLook.BaseBranch = ticket.BaseBranch
	}
	switch hold := ticket.MergeHold; {
	case approved != "":
		watchForLook.Hold = ""
	case hold.PR == number && hold.Reason != "":
		watchForLook.Hold = hold.Reason
	}
	autoMergeTurnedOff := approved == "" && !e.autoMerge() && watchForLook.Hold == ""
	if autoMergeTurnedOff {
		// Re-check github.auto_merge on every look so turning it off and
		// restarting the control plane stops in-flight pull requests from
		// merging, while still failing the job if a check fails.
		watchForLook.Hold = protocol.AutoMergeOff
	}
	guarded := &guardedPull{inner: e.PullRequests(ticket, number), store: e.Store, ticket: ticket, approved: approved}
	look, err := ship.LookOnce(ctx, guarded, watchForLook, e.now())
	if guarded.stopped || errors.Is(err, errShippingStopped) {
		return nil
	}
	watchBody := func(next ship.Watch) string {
		if autoMergeTurnedOff || approved != "" {
			next.Hold = watch.Hold
		}
		return encodeWatch(next)
	}
	persistWatch := func() error {
		return e.setShipping(ctx, ticket, tickets.Shipped{Shipping: watchBody(look.Watch), At: e.now()})
	}
	if err != nil {
		// Persist any normalized watch state before retrying so a later push
		// cannot be mistaken for Machinist's own branch update.
		if errors.Is(err, maintenance.ErrFenced) {
			return persistWatch()
		}
		if look.Outcome == ship.Waiting {
			return errors.Join(err, persistWatch())
		}
		return err
	}
	leftOpen := ""
	if look.Outcome == ship.CheckFailed || look.Outcome == ship.LeftOpen && watchForLook.Hold == "" {
		leftOpen = strings.TrimPrefix(look.Log, "left open: ")
	}
	if look.Steward != nil {
		finish, admitted := maintenance.Begin(ctx)
		if !admitted {
			return persistWatch()
		}
		defer finish()
		maxRetries := e.stewardRetries()
		if maxRetries > 0 && (look.Steward.NewConflict || ticket.StewardRetries < maxRetries) {
			attempt := ticket.StewardRetries + 1
			if look.Steward.NewConflict {
				attempt = 1
			}
			if green := look.Steward.Green; green != "" {
				// The run that resolves the conflict ends this watch.
				if ticket, err = e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
					hold.Green = green
					return hold, ""
				}); err != nil {
					return err
				}
			}
			prompt := stewardPrompt(ticket.Repo, number, attempt, maxRetries, ticket.BaseBranch, look.Steward)
			_, requeued, err := e.Store.StewardRequeue(ctx, ticket, tickets.StewardRequeueRequest{
				MaxRetries:  maxRetries,
				NewConflict: look.Steward.NewConflict,
				Prompt:      prompt,
			})
			if err != nil {
				return err
			}
			if requeued {
				e.logf("machinist: job %s: pull request #%d: steward attempt %d/%d: %s; requeueing\n",
					ticket.ID, number, attempt, maxRetries, stewardLogReason(look.Steward))
				return nil
			}
			if look.Steward.NewConflict {
				// Something else is running or the job changed: look again later.
				return persistWatch()
			}
			current, proceed, err := reloadStewardFallback(ctx, e.Store.Ticket, ticket, maxRetries)
			if err != nil {
				return err
			}
			if !proceed {
				return nil
			}
			ticket = current
		}
		if maxRetries > 0 && ticket.StewardRetries >= maxRetries {
			e.logf("machinist: job %s: pull request #%d: steward retries exhausted (%d/%d): %s\n",
				ticket.ID, number, ticket.StewardRetries, maxRetries, look.Log)
			look.Message = stewardExhaustedMessage(look.Message, ticket.StewardRetries, maxRetries)
			look.Log = ""
		}
	}
	if look.Log != "" {
		e.logf("machinist: job %s: pull request #%d: %s\n", ticket.ID, number, look.Log)
	}
	shipped := tickets.Shipped{Message: look.Message, At: e.now()}
	mergeSHA := ""
	switch look.Outcome {
	case ship.Settled:
		// A person merged or closed it, which the next look records.
		return nil
	case ship.Waiting:
		shipped.Shipping = watchBody(look.Watch)
	case ship.LeftOpen:
		if autoMergeTurnedOff && shipped.Message == "" {
			shipped.Message = fmt.Sprintf("Left open: auto-merge is off. https://github.com/%s/pull/%d", ticket.Repo, number)
		}
	case ship.Merged:
		shipped.Merged = true
		mergeSHA = look.MergeSHA
		if mergeSHA == "" && e.FindPR != nil && e.hasOnMerge(ticket.Agent) {
			if found, findErr := e.FindPR(ctx, ticket.Repo, ticket.Branch()); findErr == nil && found != nil && found.Merged {
				mergeSHA = found.MergeSHA
			}
		}
		if e.Reviews != nil {
			if reviews, err := e.Reviews(ctx, ticket.Repo, number, shipped.At); err != nil {
				e.logf("machinist: job %s: pull request #%d: reviews: %v\n", ticket.ID, number, err)
			} else {
				shipped.Reviews = &reviews
			}
		}
		shipped.Triggers = e.resolveOnMerge(ctx, e.currentFactory(), ticket, mergeSHA)
	case ship.CheckFailed:
		shipped.Failed = true
	}
	updated, changed, err := e.setShippingWithResult(ctx, ticket, shipped)
	if err != nil {
		return err
	}
	if changed && leftOpen != "" {
		if _, err := e.Store.UpdateMergeHold(ctx, ticket.ID, number, func(hold tickets.MergeHold) (tickets.MergeHold, string) {
			hold.LeftOpen = leftOpen
			return hold, ""
		}); err != nil {
			return err
		}
	}
	if changed && shipped.Merged && updated.State != tickets.StateCancelled {
		e.postMergeCost(ctx, updated, number)
	}
	if changed && shipped.Merged && updated.State != tickets.StateCancelled && len(shipped.Triggers) > 0 {
		e.deliverTriggersBestEffort(ctx, updated.ID)
	}
	if changed && shipped.Merged && updated.State == tickets.StateDone && updated.PRState == tickets.PRMerged && updated.MergedAt != nil {
		e.enqueueScorerAfterMerge(ctx, updated, mergeSHA)
	}
	return nil
}

// postMergeCost posts a single cost summary comment on a newly merged PR.
// Guarded by tracker_reports (ReportPRCost) so each merge is commented once.
func (e *Engine) postMergeCost(ctx context.Context, ticket tickets.Ticket, prNumber int) {
	if e.Post == nil || prNumber <= 0 || ticket.State == tickets.StateCancelled {
		return
	}
	reported, err := e.Store.HasReported(ctx, ticket.ID, tickets.ReportPRCost)
	if err != nil {
		e.logf("machinist: job %s: check pr_cost report: %v\n", ticket.ID, err)
		return
	}
	if reported {
		return
	}
	e.refreshTicketCI(ctx, ticket)
	spend, err := e.Store.TicketSpend(ctx, ticket)
	if err != nil {
		e.logf("machinist: job %s: compute merge cost: %v\n", ticket.ID, err)
		return
	}
	summary := tickets.FormatSpendSummary(spend)
	if summary == "" {
		return
	}
	jobRef := "`" + ticket.ID + "`"
	if base := strings.TrimRight(strings.TrimSpace(e.PublicURL), "/"); base != "" {
		jobRef = fmt.Sprintf("[%s](%s/#/jobs/%s)", ticket.ID, base, url.PathEscape(ticket.ID))
	}
	body := fmt.Sprintf("Machinist job cost: %s · Job %s", summary, jobRef)
	if ticket.MergedIn > 0 {
		body += fmt.Sprintf(" (merged in #%d)", ticket.MergedIn)
	}
	body += "\n\n<!-- machinist -->"
	if err := e.Post(ctx, ticket.Repo, prNumber, body); err != nil {
		e.logf("machinist: job %s: pull request #%d: post merge cost: %v\n", ticket.ID, prNumber, err)
		return
	}
	if err := e.Store.MarkReported(ctx, ticket.ID, tickets.ReportPRCost); err != nil {
		e.logf("machinist: job %s: record pr_cost report: %v\n", ticket.ID, err)
	}
}

func reloadStewardFallback(ctx context.Context, load func(context.Context, string) (tickets.Ticket, error), ticket tickets.Ticket, maxRetries int) (tickets.Ticket, bool, error) {
	current, loadErr := load(ctx, ticket.ID)
	if loadErr != nil {
		if errors.Is(loadErr, tickets.ErrNotFound) {
			return tickets.Ticket{}, false, nil
		}
		return tickets.Ticket{}, false, loadErr
	}
	if current.State != tickets.StatePRReady ||
		current.Shipping == "" ||
		!sameTime(current.PRStateAt, ticket.PRStateAt) ||
		current.StewardRetries < maxRetries {
		return tickets.Ticket{}, false, nil
	}
	return current, true, nil
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Equal(*b)
}

func stewardLogReason(s *ship.Steward) string {
	switch s.Reason {
	case ship.StewardMergeConflict:
		if s.Detail != "" {
			return "merge conflict (" + s.Detail + ")"
		}
		return "merge conflict"
	default:
		return s.Detail
	}
}

func stewardExhaustedMessage(message string, used, maxRetries int) string {
	note := fmt.Sprintf("PR Steward exhausted %d/%d retries", used, maxRetries)
	if message == "" {
		return note
	}
	return fmt.Sprintf("%s (%s)", message, note)
}

func stewardSummary(number, attempt, maxRetries int, baseBranch string, s *ship.Steward) string {
	target := "the base branch"
	if baseBranch != "" {
		target = baseBranch
	}
	switch s.Reason {
	case ship.StewardCheckFailed:
		if s.Link != "" {
			return fmt.Sprintf("PR Steward (attempt %d/%d): check %q failed (%s). Requeueing to merge %s and fix.", attempt, maxRetries, s.Check, s.Link, target)
		}
		return fmt.Sprintf("PR Steward (attempt %d/%d): check %q failed. Requeueing to merge %s and fix.", attempt, maxRetries, s.Check, target)
	case ship.StewardMergeConflict:
		if s.Detail != "" {
			return fmt.Sprintf("PR Steward (attempt %d/%d): merge conflict on pull request #%d (%s). Requeueing to merge %s and resolve conflicts.", attempt, maxRetries, number, s.Detail, target)
		}
		return fmt.Sprintf("PR Steward (attempt %d/%d): merge conflict on pull request #%d. Requeueing to merge %s and resolve conflicts.", attempt, maxRetries, number, target)
	default:
		return fmt.Sprintf("PR Steward (attempt %d/%d): %s. Requeueing to fix.", attempt, maxRetries, s.Detail)
	}
}

func stewardPrompt(repo string, number, attempt, maxRetries int, baseBranch string, s *ship.Steward) string {
	prURL := s.PRURL
	if prURL == "" {
		prURL = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	}
	baseRef := protocol.BaseRef(baseBranch)
	mergeStep := fmt.Sprintf("1. Fetch the latest default branch (`git fetch origin`) and merge `%s` into this branch (prefer merging over rebasing published commits so the pipeline's non-force push stays fast-forward).\n", baseRef)
	if baseBranch != "" {
		mergeStep = fmt.Sprintf("1. Fetch the latest target base branch (`git fetch origin`) and merge `%s` into this branch (prefer merging over rebasing published commits so the pipeline's non-force push stays fast-forward).\n", baseRef)
	}
	var b strings.Builder
	b.WriteString(stewardSummary(number, attempt, maxRetries, baseBranch, s))
	b.WriteString("\n\n")
	switch s.Reason {
	case ship.StewardCheckFailed:
		if s.Link != "" {
			fmt.Fprintf(&b, "Pull request #%d (%s) failed CI check %q (%s).\n\n", number, prURL, s.Check, s.Link)
		} else {
			fmt.Fprintf(&b, "Pull request #%d (%s) failed CI check %q.\n\n", number, prURL, s.Check)
		}
		b.WriteString("Follow these steps on this pull request branch to bring it back to green:\n")
		b.WriteString(mergeStep)
		b.WriteString("2. Resolve any merge conflicts cleanly without dropping either branch's intent.\n")
		fmt.Fprintf(&b, "3. Inspect and fix the failing check (%q), reproducing the failure locally.\n", s.Check)
		b.WriteString("4. Run the repository's tests, linter, and type checker locally and confirm they pass.\n")
		b.WriteString("5. Commit your fixes on this branch. Do not push, open a new pull request, or merge — the pipeline will push the updated branch and re-run review and merge-gate.")
	case ship.StewardMergeConflict:
		if baseBranch != "" {
			fmt.Fprintf(&b, "Pull request #%d (%s) has merge conflicts with base branch %q (%s).\n\n", number, prURL, baseBranch, s.Detail)
		} else {
			fmt.Fprintf(&b, "Pull request #%d (%s) has merge conflicts with the base branch (%s).\n\n", number, prURL, s.Detail)
		}
		b.WriteString("Follow these steps on this pull request branch to resolve the conflicts and bring it back to green:\n")
		b.WriteString(mergeStep)
		b.WriteString("2. Resolve all merge conflicts cleanly, preserving both the base branch changes and this pull request's intent.\n")
		step := "4. Commit the resolution on this branch."
		if s.Green != "" {
			fmt.Fprintf(&b, "3. CI already passed on %s and does not run in full again. Run the type checker, the linter and the tests of the files that had conflicts, and fix what fails.\n", ship.ShortSHA(s.Green))
			step = "4. Put the resolution and those fixes in the one merge commit (use `git commit --amend`), and change only files that had conflicts. Any other commit or file needs a full CI run again. If the checks still fail, say why and fail the run."
		} else {
			b.WriteString("3. Run the repository's tests, linter, and type checker locally to catch any semantic conflicts or regressions.\n")
		}
		b.WriteString(step + " Do not push, open a new pull request, or merge — the pipeline will push the updated branch and re-run review and merge-gate.")
	default:
		fmt.Fprintf(&b, "Pull request #%d (%s) needs attention: %s.\n\n", number, prURL, s.Detail)
		fmt.Fprintf(&b, "Fetch `origin`, merge `%s`, fix the issue, run the repository's checks locally, and commit your fixes on this branch.", baseRef)
	}
	return b.String()
}
