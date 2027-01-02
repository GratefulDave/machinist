// Package ghclient reads and writes GitHub through the installed gh command.
// It never uses a shell.
package ghclient

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"

	"github.com/owainlewis/machinist/internal/protocol"
)

const (
	commandTimeout           = 30 * time.Second
	commandWaitDelay         = 2 * time.Second
	maxConcurrentGHProcesses = 6
	maxErrorBytes            = 512
	maxOutputBytes           = 8 << 20

	StateOpen   = "OPEN"
	StateClosed = "CLOSED"
	StateMerged = "MERGED"

	ReviewChangesRequested = "CHANGES_REQUESTED"
)

var (
	secretPattern     = regexp.MustCompile(`(?i)(github_pat_[A-Za-z0-9_]+|gh[pousr]_[A-Za-z0-9_]+)`)
	httpStatusPattern = regexp.MustCompile(`(?i)\bhttp\s+([1-5][0-9]{2})\b`)
	commitSHAPattern  = regexp.MustCompile(`^[0-9a-fA-F]{40}$`)
)

type ErrorKind string

const (
	ErrorCommand   ErrorKind = "command"
	ErrorTimeout   ErrorKind = "timeout"
	ErrorAuth      ErrorKind = "authentication"
	ErrorRateLimit ErrorKind = "rate_limit"
	ErrorMalformed ErrorKind = "malformed_output"
)

// Error is a failed gh command, with secrets removed from its detail.
type Error struct {
	Kind      ErrorKind
	Operation string
	Detail    string
	Err       error
}

func (e *Error) Error() string {
	message := "gh " + e.Operation + " failed (" + string(e.Kind) + ")"
	if e.Detail != "" {
		message += ": " + e.Detail
	}
	return message
}

func (e *Error) Unwrap() error { return e.Err }

var ghProcessSem = make(chan struct{}, maxConcurrentGHProcesses)

// Client runs the gh executable found on PATH, which reads GH_TOKEN.
type Client struct {
	executable string
	timeout    time.Duration
	sem        chan struct{}
	mu         sync.RWMutex
	token      func(ctx context.Context, repository string) (string, error)
}

func New() *Client { return &Client{executable: "gh", timeout: commandTimeout, sem: ghProcessSem} }

// WithToken gives each command a token for the repository it works on, in
// place of the process's GH_TOKEN.
func (c *Client) WithToken(token func(ctx context.Context, repository string) (string, error)) *Client {
	c.mu.Lock()
	c.token = token
	c.mu.Unlock()
	return c
}

// environment is the process's own, with GH_TOKEN replaced by a token for
// repository when the client has a token source.
func (c *Client) environment(ctx context.Context, repository string) ([]string, error) {
	c.mu.RLock()
	tokenFn := c.token
	c.mu.RUnlock()
	if tokenFn == nil || repository == "" {
		return nil, nil
	}
	token, err := tokenFn(ctx, repository)
	if err != nil {
		return nil, &Error{Kind: ErrorAuth, Operation: "get a token for " + repository, Detail: sanitize([]byte(err.Error())), Err: err}
	}
	environment := []string{}
	for _, entry := range os.Environ() {
		if !strings.HasPrefix(entry, "GH_TOKEN=") && !strings.HasPrefix(entry, "GITHUB_TOKEN=") {
			environment = append(environment, entry)
		}
	}
	return append(environment, "GH_TOKEN="+token), nil
}

type limitedBuffer struct{ bytes.Buffer }

func (b *limitedBuffer) Write(p []byte) (int, error) {
	if b.Len()+len(p) > maxOutputBytes {
		return 0, errors.New("gh output exceeds 8 MiB")
	}
	return b.Buffer.Write(p)
}

const maxStderrBytes = 64 << 10

// cappedBuffer stores up to limit bytes and silently discards overflow so
// noisy command stderr cannot exhaust memory or abort subprocess writes.
type cappedBuffer struct {
	buf   bytes.Buffer
	limit int
}

func (b *cappedBuffer) Write(p []byte) (int, error) {
	if rem := b.limit - b.buf.Len(); rem > 0 {
		if len(p) > rem {
			_, _ = b.buf.Write(p[:rem])
		} else {
			_, _ = b.buf.Write(p)
		}
	}
	return len(p), nil
}

func (b *cappedBuffer) Bytes() []byte { return b.buf.Bytes() }

func (c *Client) run(ctx context.Context, repository, operation string, input []byte, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	sem := c.sem
	if sem == nil {
		sem = ghProcessSem
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, &Error{Kind: classify(ctx, nil, ctx.Err()), Operation: operation, Detail: sanitize([]byte(ctx.Err().Error())), Err: ctx.Err()}
	}
	environment, err := c.environment(ctx, repository)
	if err != nil {
		return nil, err
	}
	command := exec.CommandContext(ctx, c.executable, args...)
	command.WaitDelay = commandWaitDelay
	command.Env = environment
	if input != nil {
		command.Stdin = bytes.NewReader(input)
	}
	var stdout limitedBuffer
	stderr := cappedBuffer{limit: maxStderrBytes}
	command.Stdout, command.Stderr = &stdout, &stderr
	err = command.Run()
	if err == nil {
		return stdout.Bytes(), nil
	}
	detail := sanitize(stderr.Bytes())
	if detail == "" {
		detail = sanitize([]byte(err.Error()))
	}
	// Some commands print their answer and still exit non-zero, such as gh pr
	// checks while checks are pending, so stdout comes back with the error.
	return stdout.Bytes(), &Error{Kind: classify(ctx, stderr.Bytes(), err), Operation: operation, Detail: detail, Err: err}
}

func classify(ctx context.Context, stderr []byte, err error) ErrorKind {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded) {
		return ErrorTimeout
	}
	message := strings.ToLower(string(stderr) + " " + err.Error())
	if hasRateLimitMessage(message) {
		return ErrorRateLimit
	}
	if strings.Contains(message, "authentication") || strings.Contains(message, "not logged in") || strings.Contains(message, "bad credentials") || strings.Contains(message, "http 401") {
		return ErrorAuth
	}
	return ErrorCommand
}

func hasRateLimitMessage(message string) bool {
	return strings.Contains(message, "rate limit") ||
		strings.Contains(message, "secondary rate") ||
		strings.Contains(message, "abuse detection") ||
		strings.Contains(message, "too many requests") ||
		strings.Contains(message, "http 429")
}

func sanitize(output []byte) string {
	text := secretPattern.ReplaceAllString(strings.Join(strings.Fields(string(output)), " "), "[REDACTED]")
	if len(text) > maxErrorBytes {
		text = strings.ToValidUTF8(text[:maxErrorBytes], "") + "..."
	}
	return text
}

func decode(operation string, output []byte, target any) error {
	if err := json.Unmarshal(output, target); err != nil {
		return &Error{Kind: ErrorMalformed, Operation: operation, Detail: err.Error(), Err: err}
	}
	return nil
}

func validRepository(repository string) error {
	if !githubauth.ValidRepositoryName(repository) {
		return fmt.Errorf("invalid GitHub repository %q", repository)
	}
	return nil
}

// IsNotFound reports whether GitHub said the thing does not exist.
func IsNotFound(err error) bool {
	var failure *Error
	return errors.As(err, &failure) && failure.Kind == ErrorCommand && strings.Contains(strings.ToLower(failure.Detail), "http 404")
}

// HTTPStatus extracts an HTTP status code reported by gh (such as "HTTP 404"),
// or 0 when the error does not carry one.
func HTTPStatus(err error) int {
	if err == nil {
		return 0
	}
	text := err.Error()
	var failure *Error
	if errors.As(err, &failure) && failure.Detail != "" {
		text = failure.Detail
	}
	match := httpStatusPattern.FindStringSubmatch(text)
	if len(match) != 2 {
		return 0
	}
	code, convErr := strconv.Atoi(match[1])
	if convErr != nil {
		return 0
	}
	return code
}

// IsRateLimit reports whether err indicates a GitHub rate limit.
func IsRateLimit(err error) bool {
	if err == nil {
		return false
	}
	var failure *Error
	if errors.As(err, &failure) && failure.Kind == ErrorRateLimit {
		return true
	}
	return hasRateLimitMessage(strings.ToLower(err.Error()))
}

// IsPermanentClientError reports whether err is a permanent GitHub 4xx client
// error that will not succeed on retry. Rate limits (429 and 403 rate limits),
// timeouts (408) and authentication failures (401) are treated as retryable.
func IsPermanentClientError(err error) bool {
	if err == nil || IsRateLimit(err) {
		return false
	}
	var failure *Error
	if errors.As(err, &failure) && failure.Kind != ErrorCommand {
		return false
	}
	status := HTTPStatus(err)
	return status >= 400 && status < 500 &&
		status != http.StatusUnauthorized &&
		status != http.StatusRequestTimeout &&
		status != http.StatusTooManyRequests
}

// IsTransient reports whether err is a temporary failure (timeout, rate limit,
// authentication error, GitHub 5xx, or network failure) that may succeed on
// retry rather than a refusal from GitHub.
func IsTransient(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return true
	}
	if IsRateLimit(err) {
		return true
	}
	var failure *Error
	if errors.As(err, &failure) {
		switch failure.Kind {
		case ErrorTimeout, ErrorRateLimit, ErrorAuth:
			return true
		}
	}
	status := HTTPStatus(err)
	if status >= 500 || status == http.StatusRequestTimeout || status == http.StatusTooManyRequests {
		return true
	}
	if status == 0 {
		return hasTransientTransportMessage(strings.ToLower(err.Error()))
	}
	return false
}

func hasTransientTransportMessage(message string) bool {
	for _, needle := range []string{
		"connection reset",
		"connection refused",
		"i/o timeout",
		"tls handshake timeout",
		"no such host",
		"network is unreachable",
		"unexpected eof",
		"server closed idle connection",
		"error connecting to api.github.com",
		"temporary failure in name resolution",
	} {
		if strings.Contains(message, needle) {
			return true
		}
	}
	return false
}

type Issue struct {
	Title       string          `json:"title"`
	Body        string          `json:"body"`
	PullRequest json.RawMessage `json:"pull_request"`
	// Labels is nil when GitHub did not list them.
	Labels []Label `json:"labels"`
}

// Label is a label on an issue or PR.
type Label struct {
	Name string `json:"name"`
}

// IsPR reports whether the number belongs to a PR. GitHub lists PRs as issues.
func (i Issue) IsPR() bool { return len(i.PullRequest) > 0 && string(i.PullRequest) != "null" }

// Issue reads the title and text of an issue.
func (c *Client) Issue(ctx context.Context, repository string, number int) (Issue, error) {
	var issue Issue
	if err := validRepository(repository); err != nil {
		return issue, err
	}
	output, err := c.run(ctx, repository, "read issue", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/issues/%d", repository, number))
	if err != nil {
		return issue, err
	}
	return issue, decode("read issue", output, &issue)
}

// RemoveLabel takes a label off an issue or PR. A label that is not there is
// fine.
func (c *Client) RemoveLabel(ctx context.Context, repository string, number int, label string) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	_, err := c.run(ctx, repository, "remove label", nil, "api", "--method", "DELETE", fmt.Sprintf("repos/%s/issues/%d/labels/%s", repository, number, url.PathEscape(label)))
	if IsNotFound(err) {
		return nil
	}
	return err
}

// PRText is a pull request's text and when it last changed.
type PRText struct {
	Body      string    `json:"body"`
	UpdatedAt time.Time `json:"updated_at"`
}

// PRText reads the text of a PR.
func (c *Client) PRText(ctx context.Context, repository string, number int) (PRText, error) {
	var text PRText
	if err := validRepository(repository); err != nil {
		return text, err
	}
	output, err := c.run(ctx, repository, "read pull request text", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/pulls/%d", repository, number))
	if err != nil {
		return text, err
	}
	return text, decode("read pull request text", output, &text)
}

// PRBody reads the text of a PR.
func (c *Client) PRBody(ctx context.Context, repository string, number int) (string, error) {
	text, err := c.PRText(ctx, repository, number)
	return text.Body, err
}

// SetPRBody replaces the text of a PR.
func (c *Client) SetPRBody(ctx context.Context, repository string, number int, body string) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	input, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return err
	}
	_, err = c.run(ctx, repository, "write pull request text", input, "api", "--method", "PATCH", fmt.Sprintf("repos/%s/pulls/%d", repository, number), "--input", "-")
	return err
}

// PostComment adds a comment to an issue or PR.
func (c *Client) PostComment(ctx context.Context, repository string, number int, body string) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	input, err := json.Marshal(map[string]string{"body": body})
	if err != nil {
		return err
	}
	_, err = c.run(ctx, repository, "post comment", input, "api", "--method", "POST", fmt.Sprintf("repos/%s/issues/%d/comments", repository, number), "--input", "-")
	return err
}

// PRRef is the PR found for a branch.
type PRRef struct {
	Number int
	State  string
	// MergedAt and ClosedAt are zero until the PR merges or closes.
	MergedAt  time.Time
	ClosedAt  time.Time
	CreatedAt time.Time
	// MergeSHA is the commit SHA landed on the base branch when State is StateMerged.
	MergeSHA string
	Head     string
	// CI is set for an open PR whose checks the token may read.
	CI *protocol.CI
}

// FindPR returns the open PR for a branch, or otherwise the newest. PRs from
// forks are ignored, because anyone can name a fork's branch the same way.
func (c *Client) FindPR(ctx context.Context, repository, branch string) (*PRRef, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	const fields = "number,state,isCrossRepository,mergedAt,closedAt,createdAt,mergeCommit,headRefOid"
	list := func(operation, fields string) ([]byte, error) {
		return c.run(ctx, repository, operation, nil, "pr", "list", "--repo", repository, "--head", branch, "--state", "all", "--limit", "100", "--json", fields)
	}
	// The checks come with the list, so that they cost no request of their own.
	// A token that may not read them still finds the pull request.
	output, err := list("read checks", fields+",isDraft,statusCheckRollup")
	checks := true
	if IsCheckAccessDenied(err) {
		checks = false
		output, err = list("find PR", fields)
	}
	if err != nil {
		return nil, err
	}
	var candidates []struct {
		Number            int        `json:"number"`
		State             string     `json:"state"`
		IsCrossRepository bool       `json:"isCrossRepository"`
		MergedAt          *time.Time `json:"mergedAt"`
		ClosedAt          *time.Time `json:"closedAt"`
		CreatedAt         *time.Time `json:"createdAt"`
		Head              string     `json:"headRefOid"`
		IsDraft           bool       `json:"isDraft"`
		// Rollup is null when the head commit has no checks.
		Rollup      []rollupCheck `json:"statusCheckRollup"`
		MergeCommit *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if err := decode("find PR", output, &candidates); err != nil {
		return nil, err
	}
	var found *PRRef
	for _, candidate := range candidates {
		if candidate.IsCrossRepository {
			continue
		}
		reference := &PRRef{Number: candidate.Number, State: candidate.State, Head: candidate.Head}
		if candidate.MergedAt != nil {
			reference.MergedAt = *candidate.MergedAt
		}
		if candidate.ClosedAt != nil {
			reference.ClosedAt = *candidate.ClosedAt
		}
		if candidate.CreatedAt != nil {
			reference.CreatedAt = *candidate.CreatedAt
		}
		if reference.State == StateMerged && candidate.MergeCommit != nil {
			reference.MergeSHA = strings.TrimSpace(candidate.MergeCommit.OID)
		}
		if reference.State == StateOpen {
			if checks {
				reference.CI = summarizeCI(candidate.Rollup, candidate.IsDraft)
				c.confirmPassed(ctx, repository, reference)
			}
			return reference, nil
		}
		if found == nil || reference.Number > found.Number {
			found = reference
		}
	}
	return found, nil
}

// confirmPassed checks a pass against the workflow runs, since the check list
// leaves out a run that has not listed its jobs. It costs a request, so only a
// pass pays it. Without an answer it says nothing rather than "passed".
func (c *Client) confirmPassed(ctx context.Context, repository string, reference *PRRef) {
	if reference.CI.State != "passed" {
		return
	}
	runs, err := c.UnsuccessfulRuns(ctx, repository, reference.Head)
	if err != nil {
		reference.CI = nil
		return
	}
	for _, run := range runs {
		if run.Bucket != "pending" {
			reference.CI.State, reference.CI.Failed, reference.CI.URL = "failed", run.Name, run.Link
			if run.Bucket == "cancel" {
				reference.CI.State = "cancelled"
			}
			return
		}
		reference.CI.State = "waiting in line"
	}
}

// Updated says when each branch's pull requests were last changed, for the 100
// changed last, in one request.
func (c *Client) Updated(ctx context.Context, repository string) (map[string]time.Time, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "list pull requests", nil, "api", "--method", "GET", "repos/"+repository+"/pulls?state=all&sort=updated&direction=desc&per_page=100")
	if err != nil {
		return nil, err
	}
	var list []struct {
		UpdatedAt time.Time `json:"updated_at"`
		Head      struct {
			Ref string `json:"ref"`
		} `json:"head"`
	}
	if err := decode("list pull requests", output, &list); err != nil {
		return nil, err
	}
	updated := map[string]time.Time{}
	for _, pr := range list {
		if pr.UpdatedAt.After(updated[pr.Head.Ref]) {
			updated[pr.Head.Ref] = pr.UpdatedAt
		}
	}
	return updated, nil
}

// PullRequest is one pull request as gh pr view reports it.
type PullRequest struct {
	Number           int       `json:"number"`
	URL              string    `json:"url"`
	State            string    `json:"state"`
	MergeStateStatus string    `json:"mergeStateStatus"`
	HeadRefOid       string    `json:"headRefOid"`
	BaseRefName      string    `json:"baseRefName"`
	IsDraft          bool      `json:"isDraft"`
	Body             string    `json:"body"`
	UpdatedAt        time.Time `json:"updatedAt"`
	// ReviewDecision is CHANGES_REQUESTED while any reviewer's request for
	// changes stands, even where GitHub does not require a review.
	ReviewDecision string `json:"reviewDecision"`
}

// PullRequest reads a pull request's state, whether its branch is behind and
// its head commit.
func (c *Client) PullRequest(ctx context.Context, repository string, number int) (PullRequest, error) {
	var pr struct {
		PullRequest
		Reviews []struct {
			Author struct {
				Login string `json:"login"`
			} `json:"author"`
			State string `json:"state"`
		} `json:"reviews"`
	}
	if err := validRepository(repository); err != nil {
		return pr.PullRequest, err
	}
	output, err := c.run(ctx, repository, "read pull request", nil, "pr", "view", strconv.Itoa(number), "--repo", repository, "--json", "number,url,state,mergeStateStatus,headRefOid,baseRefName,isDraft,body,updatedAt,reviewDecision,reviews")
	if err != nil {
		return pr.PullRequest, err
	}
	if err := decode("read pull request", output, &pr); err != nil {
		return pr.PullRequest, err
	}
	// Oldest first. A comment does not withdraw a request for changes.
	verdicts := map[string]string{}
	for _, review := range pr.Reviews {
		if review.State != "COMMENTED" && review.State != "PENDING" {
			verdicts[review.Author.Login] = review.State
		}
	}
	for _, verdict := range verdicts {
		if verdict == ReviewChangesRequested {
			pr.ReviewDecision = ReviewChangesRequested
		}
	}
	return pr.PullRequest, nil
}

// Check is one check on a pull request's head commit. Bucket is pass, fail,
// pending, skipping or cancel.
type Check struct {
	Name   string `json:"name"`
	Bucket string `json:"bucket"`
	Link   string `json:"link"`
	// Workflow is the workflow the check belongs to, if any.
	Workflow string `json:"workflow"`
	// NeedsApproval marks a pending workflow run that a person must approve.
	NeedsApproval bool `json:"-"`
}

// IsCheckAccessDenied reports a permanent permission failure in reading CI
// checks. GraphQL may report the denial without an HTTP status. Rate limits,
// timeouts and other retryable errors must not be treated as permission holds.
func IsCheckAccessDenied(err error) bool {
	var failure *Error
	if IsTransient(err) || !errors.As(err, &failure) || failure.Operation != "read checks" {
		return false
	}
	detail := strings.ToLower(failure.Detail)
	return HTTPStatus(err) == http.StatusForbidden ||
		strings.Contains(detail, "resource not accessible by personal access token") ||
		strings.Contains(detail, "resource not accessible by integration")
}

// Checks lists the checks on a pull request's head commit. A pull request
// with none has an empty list.
func (c *Client) Checks(ctx context.Context, repository string, number int) ([]Check, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "read checks", nil, "pr", "checks", strconv.Itoa(number), "--repo", repository, "--json", "name,bucket,link,workflow")
	// A failing API request can include incomplete JSON. Never interpret that
	// as a complete list of CI checks, even if the visible checks passed.
	if IsCheckAccessDenied(err) || IsTransient(err) {
		return nil, err
	}
	var checks []Check
	if json.Unmarshal(output, &checks) == nil && checks != nil {
		pending, failed, valid := false, false, true
		for _, check := range checks {
			switch check.Bucket {
			case "pass", "skipping":
			case "pending":
				pending = true
			case "fail", "cancel":
				failed = true
			default:
				valid = false
			}
		}
		if valid && (err == nil || expectedCheckExit(err, pending, failed)) {
			return checks, nil
		}
	}
	var failure *Error
	if len(bytes.TrimSpace(output)) == 0 && errors.As(err, &failure) &&
		strings.HasPrefix(failure.Detail, "no checks reported on the ") && strings.HasSuffix(failure.Detail, " branch") {
		return nil, nil
	}
	if err == nil {
		err = &Error{Kind: ErrorMalformed, Operation: "read checks", Detail: "gh printed an invalid check list"}
	}
	return nil, err
}

// workflowRun is one run of a workflow on a commit.
type workflowRun struct {
	ID         int64     `json:"id"`
	Name       string    `json:"name"`
	WorkflowID int64     `json:"workflow_id"`
	Event      string    `json:"event"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	URL        string    `json:"html_url"`
	HeadSHA    string    `json:"head_sha"`
	Attempt    int       `json:"run_attempt"`
	HeadBranch string    `json:"head_branch"`
	CreatedAt  time.Time `json:"created_at"`
}

// runs lists the workflow runs on head, newest first.
func (c *Client) runs(ctx context.Context, repository, head string) ([]workflowRun, error) {
	return c.findRuns(ctx, repository, "head_sha="+url.QueryEscape(head))
}

func (c *Client) findRuns(ctx context.Context, repository, filter string) ([]workflowRun, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "read checks", nil, "api", "--method", "GET", "repos/"+repository+"/actions/runs?per_page=100&"+filter)
	if err != nil {
		return nil, err
	}
	var found struct {
		Runs []workflowRun `json:"workflow_runs"`
	}
	return found.Runs, decode("read checks", output, &found)
}

// DefaultBranch names the repository's default branch.
func (c *Client) DefaultBranch(ctx context.Context, repository string) (string, error) {
	if err := validRepository(repository); err != nil {
		return "", err
	}
	output, err := c.run(ctx, repository, "read repository", nil, "api", "--method", "GET", "repos/"+repository)
	if err != nil {
		return "", err
	}
	var found struct {
		DefaultBranch string `json:"default_branch"`
	}
	if err := decode("read repository", output, &found); err != nil {
		return "", err
	}
	if found.DefaultBranch == "" {
		return "", &Error{Kind: ErrorMalformed, Operation: "read repository", Detail: "GitHub did not name the default branch"}
	}
	return found.DefaultBranch, nil
}

// HadRuns says whether any workflow ever ran on head.
func (c *Client) HadRuns(ctx context.Context, repository, head string) (bool, error) {
	found, err := c.runs(ctx, repository, head)
	return len(found) > 0, err
}

// UnsuccessfulRuns lists the workflow runs on head that did not succeed, whose
// checks GitHub may not have listed: a run held by a concurrency group or
// waiting for approval has none yet, one with staged jobs lists each only when
// the job before it ends, and one that never started has none at all. A run
// that ended counts only when it is the newest of its workflow and event.
func (c *Client) UnsuccessfulRuns(ctx context.Context, repository, head string) ([]Check, error) {
	found, err := c.runs(ctx, repository, head)
	if err != nil {
		return nil, err
	}
	type workflow struct {
		id    int64
		event string
	}
	seen := map[workflow]bool{}
	var unsuccessful []Check
	for _, run := range found {
		key := workflow{run.WorkflowID, run.Event}
		check := Check{Name: run.Name, Bucket: "pending", Link: run.URL}
		check.NeedsApproval = run.Status == "waiting" || run.Conclusion == "action_required"
		older := seen[key]
		seen[key] = true
		if run.Status == "completed" && !check.NeedsApproval {
			switch run.Conclusion {
			case "success", "skipped", "neutral":
				continue
			case "cancelled":
				check.Bucket = "cancel"
			default:
				check.Bucket = "fail"
			}
		}
		if older && (run.Status == "completed" || check.NeedsApproval) {
			continue
		}
		unsuccessful = append(unsuccessful, check)
	}
	return unsuccessful, nil
}

// BrokenBase says which workflow failed on the base branch, or "" when none did.
// Only the newest finished run of each workflow that also ran on checked counts,
// so a failed deployment does not. A failure that checked contains does not
// count either, because CI passed on checked with it. A run that deferred its
// tests does not count as a success.
func (c *Client) BrokenBase(ctx context.Context, repository, base, checked string) (string, error) {
	own, err := c.runs(ctx, repository, checked)
	if err != nil || len(own) == 0 {
		return "", err
	}
	open := map[int64]bool{}
	for _, run := range own {
		open[run.WorkflowID] = true
	}
	found, err := c.findRuns(ctx, repository, "event=push&branch="+url.QueryEscape(base))
	if err != nil {
		return "", err
	}
	for _, run := range found {
		if !open[run.WorkflowID] || run.Status != "completed" {
			continue
		}
		switch run.Conclusion {
		case "success":
			jobs, err := c.jobs(ctx, repository, run.ID)
			if err != nil {
				return "", err
			}
			open[run.WorkflowID] = Deferred(jobs)
		case "failure", "timed_out", "startup_failure":
			open[run.WorkflowID] = false
			since, err := c.compare(ctx, repository, run.HeadSHA, checked)
			if err != nil {
				return "", err
			}
			if since.Status != "ahead" && since.Status != "identical" {
				return fmt.Sprintf("%s failed on %s: %s", run.Name, base, run.URL), nil
			}
		}
	}
	return "", nil
}

// jobs lists the jobs of a workflow run that succeeded.
func (c *Client) jobs(ctx context.Context, repository string, run int64) ([]Check, error) {
	output, err := c.run(ctx, repository, "read jobs", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/actions/runs/%d/jobs?per_page=100", repository, run))
	if err != nil {
		return nil, err
	}
	var found struct {
		Jobs []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := decode("read jobs", output, &found); err != nil {
		return nil, err
	}
	var checks []Check
	for _, job := range found.Jobs {
		check := Check{Name: job.Name, Bucket: "skipping"}
		if job.Conclusion == "success" {
			check.Bucket = "pass"
		}
		checks = append(checks, check)
	}
	return checks, nil
}

// maxBaseMerges is how many merges of the base branch NotBaseUpdate follows.
const maxBaseMerges = 10

// NotBaseUpdate says why head is more than reviewed with its base branch
// merged in, or "" when it is not. Every commit from head back to reviewed must
// merge a commit on base, and together they must leave the pull request's own
// change as it was.
func (c *Client) NotBaseUpdate(ctx context.Context, repository, base, reviewed, head string) (string, error) {
	return c.notBaseUpdate(ctx, repository, base, reviewed, head, false)
}

// NotConflictFix is NotBaseUpdate, but allows another change to files that the
// base branch changed too, as resolving a conflict makes.
func (c *Client) NotConflictFix(ctx context.Context, repository, base, checked, head string) (string, error) {
	return c.notBaseUpdate(ctx, repository, base, checked, head, true)
}

func (c *Client) notBaseUpdate(ctx context.Context, repository, base, reviewed, head string, fixes bool) (string, error) {
	const pushed = "the branch has commits pushed after the review"
	var merged string
	for commit, merges := strings.ToLower(head), 0; commit != strings.ToLower(reviewed); merges++ {
		if merges == maxBaseMerges {
			return pushed, nil
		}
		found, err := c.Commit(ctx, repository, commit)
		if err != nil {
			return "", err
		}
		if len(found.Parents) != 2 {
			return pushed, nil
		}
		commit = found.Parents[0].SHA
		onBase, err := c.compare(ctx, repository, url.PathEscape(base), found.Parents[1].SHA)
		if err != nil {
			return "", err
		}
		if onBase.Status != "behind" && onBase.Status != "identical" {
			return "a merge pushed after the review brought in commits that are not on the base branch", nil
		}
		if merged == "" {
			merged = found.Parents[1].SHA
		}
	}
	if merged == "" {
		return "", nil
	}
	before, err := c.compare(ctx, repository, merged, reviewed)
	if err != nil {
		return "", err
	}
	after, err := c.compare(ctx, repository, merged, head)
	if err != nil {
		return "", err
	}
	if len(before.Files) >= maxComparedFiles || len(after.Files) >= maxComparedFiles {
		return "it changes too many files to check the base branch merge pushed after the review", nil
	}
	changed := changedFiles(before, after)
	var theirs comparison
	if fixes && len(changed) > 0 {
		if theirs, err = c.compare(ctx, repository, reviewed, merged); err != nil {
			return "", err
		}
	}
	for _, file := range changed {
		named := func(f comparedFile) bool { return f.Filename == file }
		if slices.ContainsFunc(before.Files, named) && slices.ContainsFunc(theirs.Files, named) {
			continue
		}
		if isChangelog(file) {
			same, err := c.sameChangelogChange(ctx, repository, file, before, reviewed, merged, head)
			if err != nil {
				return "", err
			}
			if same {
				continue
			}
		}
		return fmt.Sprintf("the base branch merge pushed after the review altered the pull request's change to %s", file), nil
	}
	return "", nil
}

// changedFiles names the files whose change differs between two comparisons.
func changedFiles(before, after comparison) []string {
	changes := map[string][]string{}
	for _, file := range before.Files {
		changes[file.Filename] = file.change()
	}
	var changed []string
	for _, file := range after.Files {
		if !slices.Equal(changes[file.Filename], file.change()) {
			changed = append(changed, file.Filename)
		}
		delete(changes, file.Filename)
	}
	for name := range changes {
		changed = append(changed, name)
	}
	return changed
}

// maxComparedFiles is how many files GitHub lists in a comparison at most.
const maxComparedFiles = 300

type comparison struct {
	Status    string         `json:"status"`
	Files     []comparedFile `json:"files"`
	MergeBase struct {
		SHA string `json:"sha"`
	} `json:"merge_base_commit"`
}

type comparedFile struct {
	CommitFile
	SHA string `json:"sha"`
}

// change is the file's patch without its line numbers, which move when the base
// does. The context shows where each line goes. A file GitHub shows no patch for
// is known by its content.
func (f comparedFile) change() []string {
	change := []string{f.Status, f.PreviousFilename}
	if f.Patch == "" {
		return append(change, f.SHA)
	}
	for line := range strings.SplitSeq(f.Patch, "\n") {
		if hunk, ok := strings.CutPrefix(line, "@@ "); ok {
			_, section, _ := strings.Cut(hunk, "@@")
			line = "@@" + section
		}
		change = append(change, line)
	}
	return change
}

func (c *Client) compare(ctx context.Context, repository, base, head string) (comparison, error) {
	var found comparison
	output, err := c.run(ctx, repository, "compare commits", nil, "api", "--method", "GET", "repos/"+repository+"/compare/"+base+"..."+head)
	if err != nil {
		return found, err
	}
	return found, decode("compare commits", output, &found)
}

// Modern gh JSON mode exits zero for a complete check list. Retain support for
// the documented pending/failure exits only when the list agrees and stderr
// was empty (run then uses the process error itself as the detail). An API error
// must never turn partial JSON into evidence that every check passed.
func expectedCheckExit(err error, pending, failed bool) bool {
	var failure *Error
	var exit *exec.ExitError
	return errors.As(err, &failure) && errors.As(err, &exit) && failure.Detail == exit.Error() &&
		(exit.ExitCode() == 8 && pending || exit.ExitCode() == 1 && failed)
}

// MergePR merges a pull request and deletes its branch, only if its head is
// still head. It uses the first of a squash, a merge commit and a rebase that
// the repository allows, or a squash when the settings cannot be read,
// so GitHub's answer says what is wrong. It returns the commit SHA landed on
// the base branch when GitHub reports it.
func (c *Client) MergePR(ctx context.Context, repository string, number int, head string) (string, error) {
	if err := validRepository(repository); err != nil {
		return "", err
	}
	_, err := c.run(ctx, repository, "merge pull request", nil, "pr", "merge", strconv.Itoa(number), "--repo", repository, "--"+c.mergeMethod(ctx, repository), "--delete-branch", "--match-head-commit", head)
	if err != nil {
		return "", err
	}
	return c.mergeCommitSHA(ctx, repository, number), nil
}

func (c *Client) mergeCommitSHA(ctx context.Context, repository string, number int) string {
	output, err := c.run(ctx, repository, "read merge commit", nil, "pr", "view", strconv.Itoa(number), "--repo", repository, "--json", "mergeCommit")
	if err != nil {
		return ""
	}
	var pr struct {
		MergeCommit *struct {
			OID string `json:"oid"`
		} `json:"mergeCommit"`
	}
	if json.Unmarshal(output, &pr) != nil || pr.MergeCommit == nil {
		return ""
	}
	return strings.TrimSpace(pr.MergeCommit.OID)
}

func (c *Client) mergeMethod(ctx context.Context, repository string) string {
	const fallback = "squash"
	output, err := c.run(ctx, repository, "read merge settings", nil, "api", "--method", "GET", "repos/"+repository)
	if err != nil {
		return fallback
	}
	var settings struct {
		AllowMergeCommit *bool `json:"allow_merge_commit"`
		AllowSquashMerge *bool `json:"allow_squash_merge"`
		AllowRebaseMerge *bool `json:"allow_rebase_merge"`
	}
	if json.Unmarshal(output, &settings) != nil {
		return fallback
	}
	for _, method := range []struct {
		name    string
		allowed *bool
	}{
		{"squash", settings.AllowSquashMerge},
		{"merge", settings.AllowMergeCommit},
		{"rebase", settings.AllowRebaseMerge},
	} {
		if method.allowed != nil && *method.allowed {
			return method.name
		}
	}
	return fallback
}

// UpdateBranch brings a pull request's branch up to date with its base.
func (c *Client) UpdateBranch(ctx context.Context, repository string, number int) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	_, err := c.run(ctx, repository, "update branch", nil, "pr", "update-branch", strconv.Itoa(number), "--repo", repository)
	return err
}

// MarkReady marks a draft pull request ready for review using GitHub's GraphQL
// markPullRequestReadyForReview mutation. It is a no-op if the pull request is
// already ready for review.
func (c *Client) MarkReady(ctx context.Context, repository string, number int) error {
	if err := validRepository(repository); err != nil {
		return err
	}
	owner, name, ok := strings.Cut(repository, "/")
	if !ok {
		return fmt.Errorf("invalid repository %q", repository)
	}
	queryBody, err := json.Marshal(map[string]any{
		"query": "query($owner:String!,$name:String!,$number:Int!){repository(owner:$owner,name:$name){pullRequest(number:$number){id isDraft}}}",
		"variables": map[string]any{
			"owner":  owner,
			"name":   name,
			"number": number,
		},
	})
	if err != nil {
		return err
	}
	output, err := c.run(ctx, repository, "read pull request id", queryBody, "api", "--method", "POST", "graphql", "--input", "-")
	if err != nil {
		return err
	}
	var lookup struct {
		Data struct {
			Repository *struct {
				PullRequest *struct {
					ID      string `json:"id"`
					IsDraft bool   `json:"isDraft"`
				} `json:"pullRequest"`
			} `json:"repository"`
		} `json:"data"`
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := decode("read pull request id", output, &lookup); err != nil {
		return err
	}
	if len(lookup.Errors) > 0 {
		return &Error{Kind: ErrorCommand, Operation: "read pull request id", Detail: lookup.Errors[0].Message}
	}
	if lookup.Data.Repository == nil || lookup.Data.Repository.PullRequest == nil || lookup.Data.Repository.PullRequest.ID == "" {
		return &Error{Kind: ErrorMalformed, Operation: "read pull request id", Detail: "GitHub did not return the pull request id"}
	}
	if !lookup.Data.Repository.PullRequest.IsDraft {
		return nil
	}
	mutationBody, err := json.Marshal(map[string]any{
		"query": "mutation($id:ID!){markPullRequestReadyForReview(input:{pullRequestId:$id}){pullRequest{isDraft}}}",
		"variables": map[string]any{
			"id": lookup.Data.Repository.PullRequest.ID,
		},
	})
	if err != nil {
		return err
	}
	output, err = c.run(ctx, repository, "mark pull request ready", mutationBody, "api", "--method", "POST", "graphql", "--input", "-")
	if err != nil {
		return err
	}
	var result struct {
		Errors []struct {
			Message string `json:"message"`
		} `json:"errors"`
	}
	if err := decode("mark pull request ready", output, &result); err != nil {
		return err
	}
	if len(result.Errors) > 0 {
		return &Error{Kind: ErrorCommand, Operation: "mark pull request ready", Detail: result.Errors[0].Message}
	}
	return nil
}

// Review is one submitted review of a PR.
type Review struct {
	Login       string
	Bot         bool
	SubmittedAt time.Time
}

// Reviews lists a PR's submitted reviews, oldest first. Pending reviews,
// which only their author can see, are left out.
func (c *Client) Reviews(ctx context.Context, repository string, number int) ([]Review, error) {
	if err := validRepository(repository); err != nil {
		return nil, err
	}
	output, err := c.run(ctx, repository, "list reviews", nil, "api", "--method", "GET", "--paginate", "--slurp", fmt.Sprintf("repos/%s/pulls/%d/reviews?per_page=100", repository, number))
	if err != nil {
		return nil, err
	}
	var pages [][]struct {
		User *struct {
			Login string `json:"login"`
			Type  string `json:"type"`
		} `json:"user"`
		State       string     `json:"state"`
		SubmittedAt *time.Time `json:"submitted_at"`
	}
	if err := decode("list reviews", output, &pages); err != nil {
		return nil, err
	}
	reviews := []Review{}
	for _, page := range pages {
		for _, review := range page {
			if review.State == "PENDING" || review.SubmittedAt == nil {
				continue
			}
			found := Review{SubmittedAt: *review.SubmittedAt}
			if review.User != nil {
				found.Login = review.User.Login
				found.Bot = review.User.Type == "Bot" || strings.HasSuffix(review.User.Login, "[bot]")
			}
			reviews = append(reviews, found)
		}
	}
	slices.SortStableFunc(reviews, func(a, b Review) int { return a.SubmittedAt.Compare(b.SubmittedAt) })
	return reviews, nil
}

// TokenScopes returns the classic token scopes reported by GitHub. Fine-grained
// tokens do not report scopes.
func (c *Client) TokenScopes(ctx context.Context) ([]string, error) {
	output, err := c.run(ctx, "", "read token scopes", nil, "api", "--method", "GET", "--include", "user")
	if err != nil {
		return nil, err
	}
	response, err := http.ReadResponse(bufio.NewReader(bytes.NewReader(output)), nil)
	if err != nil {
		return nil, &Error{Kind: ErrorMalformed, Operation: "read token scopes", Detail: "invalid response headers"}
	}
	defer response.Body.Close()
	var scopes []string
	for _, value := range response.Header.Values("X-OAuth-Scopes") {
		for _, scope := range strings.Split(value, ",") {
			if scope = strings.TrimSpace(scope); scope != "" {
				scopes = append(scopes, scope)
			}
		}
	}
	return scopes, nil
}

// Access is what a login may do on a repository and whether its default
// branch is protected.
type Access struct {
	DefaultBranch string
	Protected     bool
	// Admin is true when the login can change settings, and so get around
	// branch protection.
	Admin bool
}

// RepositoryAccess reads a repository's default branch, whether that branch
// is protected and whether the login is an admin there.
func (c *Client) RepositoryAccess(ctx context.Context, repository string) (Access, error) {
	var access Access
	if err := validRepository(repository); err != nil {
		return access, err
	}
	output, err := c.run(ctx, repository, "read repository", nil, "api", "--method", "GET", "repos/"+repository)
	if err != nil {
		return access, err
	}
	var found struct {
		DefaultBranch string `json:"default_branch"`
		Permissions   struct {
			Admin bool `json:"admin"`
		} `json:"permissions"`
	}
	if err := decode("read repository", output, &found); err != nil {
		return access, err
	}
	access.DefaultBranch, access.Admin = found.DefaultBranch, found.Permissions.Admin
	if access.DefaultBranch == "" {
		return access, &Error{Kind: ErrorMalformed, Operation: "read repository", Detail: "no default branch"}
	}
	output, err = c.run(ctx, repository, "read branch", nil, "api", "--method", "GET", "repos/"+repository+"/branches/"+url.PathEscape(access.DefaultBranch))
	if err != nil {
		return access, err
	}
	var branch struct {
		Protected bool `json:"protected"`
	}
	if err := decode("read branch", output, &branch); err != nil {
		return access, err
	}
	access.Protected = branch.Protected
	return access, nil
}

// CommitParent is one parent commit listed on a GitHub commit object.
type CommitParent struct {
	SHA string `json:"sha"`
}

// CommitFile is one changed file entry from GitHub's commit API.
type CommitFile struct {
	Filename         string `json:"filename"`
	PreviousFilename string `json:"previous_filename,omitempty"`
	Status           string `json:"status"`
	Additions        int    `json:"additions"`
	Deletions        int    `json:"deletions"`
	Changes          int    `json:"changes"`
	Patch            string `json:"patch,omitempty"`
}

// Commit is a commit's metadata and file patches from GitHub's REST API.
type Commit struct {
	SHA     string         `json:"sha"`
	Parents []CommitParent `json:"parents"`
	Files   []CommitFile   `json:"files"`
}

// Commit reads a commit's parents and file patches by full 40-character hex SHA.
func (c *Client) Commit(ctx context.Context, repository, sha string) (Commit, error) {
	var commit Commit
	if err := validRepository(repository); err != nil {
		return commit, err
	}
	sha = strings.TrimSpace(sha)
	if !commitSHAPattern.MatchString(sha) {
		return commit, fmt.Errorf("invalid commit SHA %q", sha)
	}
	sha = strings.ToLower(sha)
	output, err := c.run(ctx, repository, "read commit", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/commits/%s", repository, sha))
	if err != nil {
		return commit, err
	}
	if err := decode("read commit", output, &commit); err != nil {
		return commit, err
	}
	commit.SHA = strings.ToLower(strings.TrimSpace(commit.SHA))
	for i := range commit.Parents {
		commit.Parents[i].SHA = strings.ToLower(strings.TrimSpace(commit.Parents[i].SHA))
	}
	return commit, nil
}
