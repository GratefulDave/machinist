package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

const (
	autoRepo      = "owner/repo"
	autoIssuePath = "/repos/owner/repo/issues"
	autoIssueBody = "Replace the settings icon with the existing gear asset."
	autoDecision  = `{"tier":"simple","risk":"low","ready":true,"confidence":"high","reason":"Mechanical icon replacement"}`
)

func autoIssueKey(number int) string { return fmt.Sprintf("github:%s#%d", autoRepo, number) }

// The tracker talks to a real HTTP server. Return even unchanged and unlabelled
// issues from the list so the poller's own eligibility checks are exercised.
type autoIssueAPI struct {
	mu       sync.Mutex
	at       time.Time
	issues   map[int]autoIssue
	posts    map[int][]string
	comments []autoIssueComment
}

type autoIssueComment struct {
	ID        int64             `json:"id"`
	Body      string            `json:"body"`
	CreatedAt time.Time         `json:"created_at"`
	IssueURL  string            `json:"issue_url"`
	User      map[string]string `json:"user"`
}

type autoIssue struct {
	actor  string
	labels []string
}

func (api *autoIssueAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	api.mu.Lock()
	defer api.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer fixture-tracker" {
		http.Error(w, "unexpected tracker credential", http.StatusUnauthorized)
		return
	}
	issueJSON := func(number int, issue autoIssue) map[string]any {
		labels := make([]map[string]string, 0, len(issue.labels))
		for _, name := range issue.labels {
			labels = append(labels, map[string]string{"name": name})
		}
		return map[string]any{"number": number, "state": "open", "title": "Fix settings icon", "body": autoIssueBody, "updated_at": api.at, "labels": labels}
	}
	write := func(value any) { _ = json.NewEncoder(w).Encode(value) }
	if r.Method == http.MethodGet && r.URL.Path == autoIssuePath {
		var numbers []int
		for number := range api.issues {
			numbers = append(numbers, number)
		}
		slices.Sort(numbers)
		issues := make([]map[string]any, 0, len(numbers))
		for _, number := range numbers {
			issues = append(issues, issueJSON(number, api.issues[number]))
		}
		write(issues)
		return
	}
	if r.Method == http.MethodGet && r.URL.Path == autoIssuePath+"/comments" {
		comments := api.comments
		if comments == nil {
			comments = []autoIssueComment{}
		}
		write(comments)
		return
	}
	path := strings.TrimPrefix(r.URL.Path, autoIssuePath+"/")
	var number int
	if _, err := fmt.Sscanf(strings.SplitN(path, "/", 2)[0], "%d", &number); err != nil {
		http.NotFound(w, r)
		return
	}
	issue, ok := api.issues[number]
	if !ok {
		http.NotFound(w, r)
		return
	}
	switch endpoint := r.Method + " " + strings.TrimPrefix(path, fmt.Sprint(number)); endpoint {
	case "GET ", "PATCH ":
		write(issueJSON(number, issue))
	case "POST /labels":
		write([]string{})
	case "GET /timeline":
		write([]map[string]any{{"event": "labeled", "created_at": api.at, "label": map[string]string{"name": "machinist"}, "actor": map[string]string{"login": issue.actor, "type": "User"}}})
	case "POST /comments":
		var post struct{ Body string }
		if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
			http.Error(w, err.Error(), 400)
			return
		}
		api.posts[number] = append(api.posts[number], post.Body)
		write(post)
	default:
		http.NotFound(w, r)
	}
}

type autoRouteFixture struct {
	*system
	poller *sources.Poller
	api    *autoIssueAPI
}

func autoRouterYAML(targets string) string {
	return `description: Classify a request without repository access.
route_targets: [` + targets + `]
runs_on: [omp-luna]
timeout: 2m
steps:
  - name: triage
    run: machinist agent classify
    timeout: 1s
`
}

func startAutoRoute(t *testing.T, issues map[int]autoIssue) *autoRouteFixture {
	t.Helper()
	output := t.TempDir()
	s := startWith(t, options{manualRunner: true, defaultPreset: "auto", github: "  auto_merge: true\n", factory: func(t *testing.T, dir string) {
		setPipeline(t, dir, "auto", autoRouterYAML("simple, standard, complex, critical"))
		for _, tier := range []string{"standard", "complex", "critical"} {
			setPipeline(t, dir, tier, "description: Fixture execution tier\nsteps:\n  - name: implement\n    run: echo Executed "+tier+" > \"$MACHINIST_DIR/result.md\"\n")
		}
		setPipeline(t, dir, "astra-omp", `description: Existing explicit pipeline.
steps:
  - name: existing
    run: echo Explicit execution > "$MACHINIST_DIR/result.md"
`)
		setPipeline(t, dir, "simple", `description: Implement with Luna and independently review with Haiku.
required_labels: [omp-luna, claude-cloud]
steps:
  - name: checkout
    run: checkout.sh
  - name: implement
    agent: implement-luna
  - name: review
    agent: review-claude-haiku
  - name: revise
    run: auto-revise.sh
  - name: confidence
    run: machinist verdict
  - name: publish
    run: auto-publish.sh
  - name: merge
    run: machinist merge
`)
		agent := func(name, harness, model, program string) {
			writeFile(t, filepath.Join(dir, "agents", name+".md"), fmt.Sprintf("---\nharness: %s\nmodel: %s\ncommand: %s\n---\nFixture %s.\n", harness, model, program, name), 0o600)
		}
		agent("classify", "pi", "luna", "auto-classify.sh")
		agent("implement-luna", "pi", "luna", "auto-build.sh")
		agent("revise-luna", "pi", "luna", "auto-revise-luna.sh")
		agent("review-claude-haiku", "claude", "haiku", "auto-haiku.sh")
		script := func(name, body string) {
			writeFile(t, filepath.Join(dir, "scripts", name+".sh"), fmt.Sprintf("#!/bin/sh\nset -eu\noutput=%q\n", output)+body, 0o700)
		}
		script("auto-classify", `
# Credential presence, repository preflight and checkout are not allowed in triage.
test -z "${GH_TOKEN+x}${GITHUB_TOKEN+x}"
test "$MACHINIST_REPO" = owner/repo
test -z "$(ls -A)"
cat "$MACHINIST_DIR/prompt.md" > "$output/triage-prompt"
if [ -e "$output/timeout" ]; then exec sleep 20; fi
if [ -s "$output/decision" ]; then cp "$output/decision" "$MACHINIST_DIR/result.md"; fi
printf '%s\n' '{"type":"message_end","message":{"role":"assistant","content":[],"usage":{"input":4,"output":2}}}'
`)
		script("auto-build", `
cat "$MACHINIST_DIR/prompt.md" > "$output/implementation-prompt"
printf 'gear\n' > settings-icon.txt
git add settings-icon.txt
git commit -qm 'Use the settings gear icon'
printf '%s\n' '{"type":"agent_end"}'
`)
		script("auto-revise-luna", `
printf 'revised\n' > "$output/revised"
`)
		script("auto-haiku", `
cat >/dev/null
head=$(git rev-parse HEAD)
base=$(git rev-parse "$MACHINIST_BASE_REF")
verdict=accepted
if [ -e "$output/unresolved" ]; then verdict=revision_needed; fi
printf '%s\n' "$verdict" >> "$output/haiku-reviews"
printf '{"verdict":"%s","review_head_sha":"%s","review_base_sha":"%s","summary":"Fixture review","findings":[{"unambiguous":true,"addressed":false,"text":"Verify the gear icon at small sizes"}]}\n' "$verdict" "$head" "$base" > "$MACHINIST_DIR/review.json"
printf '%s\n' '{"type":"result","subtype":"success","num_turns":1,"duration_ms":1,"total_cost_usd":0.01,"usage":{"input_tokens":5,"output_tokens":2}}'
`)
		script("auto-revise", `
[ "$(machinist verdict)" = revision_needed ] || exit 0
machinist agent revise-luna
mv "$MACHINIST_DIR/review.json" "$MACHINIST_DIR/first-review.json"
machinist agent review-claude-haiku
`)
		script("auto-publish", `
machinist push
printf 'Icon update\n' > "$MACHINIST_DIR/pr-body.md"
url=$(gh pr create --repo "$MACHINIST_REPO" --head "$MACHINIST_BRANCH" --base "$MACHINIST_BASE_BRANCH" --title 'Update settings icon' --body-file "$MACHINIST_DIR/pr-body.md")
printf 'Opened: %s\n' "$url" > "$MACHINIST_DIR/result.md"
`)
	}})
	s.output = output
	git(t, s.remote, "branch", "release", "main")
	writeFile(t, filepath.Join(s.output, "decision"), autoDecision, 0o600)
	at := time.Now()
	api := &autoIssueAPI{at: at, issues: issues, posts: map[int][]string{}}
	httpServer := httptest.NewServer(api)
	t.Cleanup(httpServer.Close)
	poller := &sources.Poller{
		Tracker: &sources.GitHubIssues{Token: "fixture-tracker", Repositories: []string{autoRepo}, Endpoint: httpServer.URL, Client: httpServer.Client()},
		Rules:   sources.TrackerRules{AllowedUsers: []string{"maintainer"}, Preset: "auto", Base: "release", Repositories: []string{autoRepo}},
		Intake:  &sources.Intake{Store: s.store, DefaultPreset: "auto", Repositories: []string{autoRepo}, Presets: s.factory.Preset},
		Store:   s.store,
	}
	if err := s.store.SetCursor(t.Context(), "github", "", at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	fixture := &autoRouteFixture{system: s, poller: poller, api: api}
	fixture.pollIssues(t)
	return fixture
}

func (s *autoRouteFixture) pollIssues(t *testing.T) {
	t.Helper()
	if err := s.poller.Poll(t.Context()); err != nil {
		t.Fatal(err)
	}
}

func (s *autoRouteFixture) issueTicket(t *testing.T, number int) tickets.Ticket {
	t.Helper()
	ticket, err := s.store.TicketBySourceKey(t.Context(), autoIssueKey(number))
	if err != nil {
		t.Fatal(err)
	}
	return ticket
}

func (s *autoRouteFixture) readyRun(t *testing.T, id string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	ticker := time.NewTicker(15 * time.Millisecond)
	defer ticker.Stop()
	for {
		runs, err := s.store.Runs(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if len(runs) != 0 && runs[len(runs)-1].Status == tickets.RunQueued {
			return
		}
		ticket, err := s.store.Ticket(ctx, id)
		if err != nil {
			t.Fatal(err)
		}
		if ticket.State != tickets.StateWorking {
			t.Fatalf("expected another run on %s, got state %s, runs %+v", id, ticket.State, runs)
		}
		select {
		case <-ctx.Done():
			t.Fatalf("run for %s not queued: %s", id, s.log.String())
		case <-ticker.C:
		}
	}
}

func (s *autoRouteFixture) pollRunner(t *testing.T, want int, labels ...string) runner.RunRequest {
	t.Helper()
	status, data := s.call(t, "POST", "/api/v1/runners/poll", protocol.PollRequest{Harnesses: []string{"steps", "pi", "claude"}, Probed: true, Kind: "local", Slots: 1, Labels: labels})
	if status != want {
		t.Fatalf("runner with %v got HTTP %d, want %d: %s", labels, status, want, data)
	}
	var req runner.RunRequest
	if status == 200 {
		if err := json.Unmarshal(data, &req); err != nil || req.RunID == "" {
			t.Fatalf("runner assignment: %s (%v)", data, err)
		}
	}
	return req
}

func (s *autoRouteFixture) execute(t *testing.T, req runner.RunRequest) protocol.Completion {
	t.Helper()
	r := s.local.Execute(t.Context(), req)
	return protocol.Completion{State: string(r.State), Error: r.Error, Report: r.Report, Stages: r.Stages, Patch: r.Patch, Ship: r.Ship, Checkpoint: r.Checkpoint, FailedStep: r.FailedStep, GateStep: r.GateStep, GateDetails: r.GateDetails, Triggers: r.Triggers}
}

func (s *autoRouteFixture) complete(t *testing.T, req runner.RunRequest, completion protocol.Completion) {
	t.Helper()
	if status, body := s.call(t, "POST", "/api/v1/runs/"+req.RunID+"/complete", completion); status != 204 {
		t.Fatalf("complete %s: %d %s", req.RunID, status, body)
	}
}

func (s *autoRouteFixture) triage(t *testing.T, ticket tickets.Ticket) (runner.RunRequest, protocol.Completion) {
	t.Helper()
	s.readyRun(t, ticket.ID)
	s.pollRunner(t, 204, "claude-cloud")
	req := s.pollRunner(t, 200, "omp-luna")
	if req.Preset != "auto" || req.TicketID != ticket.ID || req.Repository != "" || req.Vars["repo"] != ticket.Repo || req.GitHubToken != "" || req.GitName != "" || req.GitEmail != "" || req.BaseBranch != ticket.BaseBranch || req.Branch != ticket.Branch() {
		t.Fatalf("unexpected classifier assignment: preset=%s job=%s repository=%q vars=%v credential=%t identity=%t base=%s branch=%s", req.Preset, req.TicketID, req.Repository, req.Vars, req.GitHubToken != "", req.GitName != "" || req.GitEmail != "", req.BaseBranch, req.Branch)
	}
	if len(req.Steps) != 1 || req.Steps[0].Name != "triage" {
		t.Fatalf("classifier steps: %+v", req.Steps)
	}
	return req, s.execute(t, req)
}

func TestAutoRouteIssueJourney(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
	initial := s.issueTicket(t, 1)
	if initial.Agent != "auto" || initial.BaseBranch != "release" {
		t.Fatalf("initial ticket = %+v", initial)
	}
	before := len(s.github.Calls())
	triage, decision := s.triage(t, initial)
	if decision.State != string(runner.StateSucceeded) || decision.Report == nil || decision.Report.Summary != autoDecision || !strings.Contains(triage.Prompt, autoIssueBody) {
		t.Fatalf("classifier returned %+v, prompt=%q", decision, triage.Prompt)
	}
	s.complete(t, triage, decision)
	// A lost HTTP acknowledgement can cause the runner to send the result again.
	if status, body := s.call(t, "POST", "/api/v1/runs/"+triage.RunID+"/complete", decision); status != 204 && status != 409 {
		t.Fatalf("replay completion: %d %s", status, body)
	}
	if calls := s.github.Calls()[before:]; len(calls) != 0 {
		t.Fatalf("triage contacted GitHub through the execution client: %v", calls)
	}
	if err := s.store.SetCursor(t.Context(), "github", "", s.api.at.Add(-time.Second)); err != nil {
		t.Fatal(err)
	}
	s.pollIssues(t) // Same issue is re-read even if a poller's cursor is replayed.
	s.readyRun(t, initial.ID)
	s.pollRunner(t, 204, "omp-luna")
	job := s.pollRunner(t, 200, "omp-luna", "claude-cloud")
	if job.Preset != "simple" || job.RunID == triage.RunID || job.TicketID != initial.ID || job.Repository != autoRepo || job.Prompt != triage.Prompt || job.BaseBranch != triage.BaseBranch || job.Branch != triage.Branch {
		t.Fatalf("unexpected execution assignment: preset=%s run=%s job=%s repo=%s base=%s branch=%s prompt=%q", job.Preset, job.RunID, job.TicketID, job.Repository, job.BaseBranch, job.Branch, job.Prompt)
	}
	if current := s.issueTicket(t, 1); current.ID != initial.ID || current.Agent != "simple" {
		t.Fatalf("routed ticket = %+v", current)
	}
	entries, err := s.store.Entries(t.Context(), initial.ID)
	if err != nil {
		t.Fatal(err)
	}
	found := slices.ContainsFunc(entries, func(e tickets.Entry) bool {
		return strings.Contains(e.Body, "Auto → simple: low risk; Mechanical icon replacement")
	})
	if !found {
		t.Fatalf("route not visible in ticket history: %+v", entries)
	}
	s.complete(t, job, s.execute(t, job))
	s.waitForState(t, initial.ID, tickets.StatePRReady) // Local review cannot authorize a merge.
	if got := git(t, s.remote, "show", job.Branch+":settings-icon.txt"); got != "gear" {
		t.Fatalf("pushed icon = %q", got)
	}
	if got := s.read(t, "haiku-reviews"); got != "accepted\n" {
		t.Fatalf("independent reviewer: %q", got)
	}
	if s.read(t, "implementation-prompt") != s.read(t, "triage-prompt") {
		t.Fatal("implementation lost the original prompt")
	}
	runs, err := s.store.Runs(t.Context(), initial.ID)
	if err != nil || len(runs) != 2 || runs[0].ID != triage.RunID || runs[1].ID != job.RunID || runs[0].Status != tickets.RunSucceeded || runs[1].Status != tickets.RunSucceeded || runs[0].Report == nil || runs[0].Report.Summary != autoDecision || stepStates(runs[0]) != "triage=succeeded" {
		t.Fatalf("stored runs: %+v (%v)", runs, err)
	}
	for _, stage := range runs[1].Stages {
		if (stage.Name == "confidence" || stage.Name == "publish") && len(stage.Agents) != 0 {
			t.Fatalf("deterministic stage invoked an agent: %+v", stage)
		}
	}
	jobs, err := s.store.ListTickets(t.Context(), tickets.TicketFilter{})
	if err != nil || len(jobs) != 1 {
		t.Fatalf("expected one ticket: %+v (%v)", jobs, err)
	}
}

func TestAutoRouteExplicitAndRejectedIntake(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{
		1: {"maintainer", []string{"machinist", "pipeline:astra-omp"}},
		2: {"maintainer", []string{"machinist", "preset:astra-omp"}},
		3: {"outsider", []string{"machinist"}},
		4: {"maintainer", nil},
		5: {"maintainer", []string{"machinist", "pipeline:astra-omp", "preset:simple"}},
	})
	ids := map[string]bool{}
	for _, number := range []int{1, 2} {
		ticket := s.issueTicket(t, number)
		if ticket.Agent != "astra-omp" {
			t.Fatalf("explicit label selected %s", ticket.Agent)
		}
		s.readyRun(t, ticket.ID)
		ids[ticket.ID] = true
	}
	for range 2 {
		job := s.pollRunner(t, 200) // No Luna label required.
		if !ids[job.TicketID] || job.Preset != "astra-omp" || len(job.Steps) != 1 || job.Steps[0].Name != "existing" {
			t.Fatalf("explicit execution: %s %s %+v", job.TicketID, job.Preset, job.Steps)
		}
		delete(ids, job.TicketID)
		s.complete(t, job, s.execute(t, job))
	}
	for _, number := range []int{3, 4, 5} {
		if job, err := s.store.TicketBySourceKey(t.Context(), autoIssueKey(number)); !errors.Is(err, tickets.ErrNotFound) {
			t.Fatalf("ineligible issue %d: %+v (%v)", number, job, err)
		}
	}
	s.pollRunner(t, 204, "omp-luna", "claude-cloud")
}

func TestAutoRouteAPIAndUIUseDefault(t *testing.T) {
	s := startAutoRoute(t, nil)
	status, body := s.call(t, "GET", "/api/v1/pipelines", nil)
	var view struct {
		Default   string
		Pipelines []struct{ Name string }
	}
	if err := json.Unmarshal(body, &view); status != 200 || err != nil || view.Default != "auto" || !slices.ContainsFunc(view.Pipelines, func(p struct{ Name string }) bool { return p.Name == view.Default }) {
		t.Fatalf("New Job pipeline options: %d %s (%v)", status, body, err)
	}
	status, body = s.call(t, "POST", "/machinist/run", sources.RunRequest{Key: "icon-api", Vars: map[string]string{"repo": autoRepo}, Prompt: autoIssueBody})
	if status != 201 {
		t.Fatalf("submit without pipeline: %d %s", status, body)
	}
	var submitted struct{ ID, Pipeline string }
	if err := json.Unmarshal(body, &submitted); err != nil || submitted.ID == "" || submitted.Pipeline != "auto" {
		t.Fatalf("API default: %s (%v)", body, err)
	}
	job, err := s.store.Ticket(t.Context(), submitted.ID)
	if err != nil {
		t.Fatal(err)
	}
	triage, result := s.triage(t, job)
	s.complete(t, triage, result)
	s.readyRun(t, job.ID)
	if got := s.pollRunner(t, 200, "omp-luna", "claude-cloud"); got.Preset != "simple" || got.TicketID != job.ID {
		t.Fatalf("API default did not route same job: %s %s", got.Preset, got.TicketID)
	}
}

func TestAutoRouteClassifierFailsClosed(t *testing.T) {
	scenarios := []struct {
		name, decision, question string
		timeout                  bool
	}{
		{name: "malformed", decision: `{"tier":`},
		{name: "multiple_objects", decision: autoDecision + "\n" + autoDecision},
		{name: "missing"},
		{name: "outside_allowlist", decision: strings.Replace(autoDecision, "simple", "astra-omp", 1)},
		{name: "missing_acceptance", decision: `{"tier":"simple","risk":"low","ready":false,"confidence":"high","reason":"Which icon should replace the current one?"}`, question: "Which icon should replace the current one?"},
		{name: "timeout", timeout: true},
	}
	for _, tc := range scenarios {
		t.Run(tc.name, func(t *testing.T) {
			s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
			initial := s.issueTicket(t, 1)
			writeFile(t, filepath.Join(s.output, "decision"), tc.decision, 0o600)
			if tc.timeout {
				writeFile(t, filepath.Join(s.output, "timeout"), "", 0o600)
			}
			req, completed := s.triage(t, initial)
			if tc.timeout && completed.State != string(runner.StateTimedOut) {
				t.Fatalf("classifier did not time out: %+v", completed)
			}
			if !tc.timeout && completed.State != string(runner.StateSucceeded) {
				t.Fatalf("test provider did not return its fixture response: %+v", completed)
			}
			s.complete(t, req, completed)
			failed := s.waitForState(t, initial.ID, tickets.StateFailed)
			if failed.Agent != "auto" || failed.PRNumber != 0 {
				t.Fatalf("failed classifier escaped Auto: %+v", failed)
			}
			s.pollRunner(t, 204, "omp-luna", "claude-cloud")
			if tc.question != "" {
				s.pollIssues(t)
				s.api.mu.Lock()
				posts := strings.Join(s.api.posts[1], "\n")
				s.api.mu.Unlock()
				if !strings.Contains(posts, tc.question) {
					t.Fatalf("missing reviewer question on issue: %s", posts)
				}
			}
		})
	}
}

func TestAutoRoutePolicyFloors(t *testing.T) {
	for _, tc := range []struct{ risk, confidence, want string }{
		{"medium", "high", "standard"}, {"low", "low", "complex"}, {"high", "low", "critical"},
	} {
		t.Run(tc.want, func(t *testing.T) {
			s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
			initial := s.issueTicket(t, 1)
			decision := fmt.Sprintf(`{"tier":"simple","risk":%q,"ready":true,"confidence":%q,"reason":"Fixture policy floor"}`, tc.risk, tc.confidence)
			writeFile(t, filepath.Join(s.output, "decision"), decision, 0o600)
			req, complete := s.triage(t, initial)
			s.complete(t, req, complete)
			s.readyRun(t, initial.ID)
			got := s.pollRunner(t, 200)
			if got.Preset != tc.want || got.TicketID != initial.ID {
				t.Fatalf("policy floor selected %s for %s; want %s on %s", got.Preset, got.TicketID, tc.want, initial.ID)
			}
		})
	}
}

func TestAutoRouteFreshInputSurvivesRestart(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
	initial := s.issueTicket(t, 1)
	first, proposed := s.triage(t, initial)
	const comment = "The icon also affects the account settings menu."
	s.api.mu.Lock()
	s.api.comments = []autoIssueComment{{
		ID: 11, Body: comment, CreatedAt: time.Now().Add(time.Second),
		IssueURL: "https://api.github.com" + autoIssuePath + "/1",
		User:     map[string]string{"login": "maintainer", "type": "User"},
	}}
	s.api.mu.Unlock()
	s.pollIssues(t)
	s.complete(t, first, proposed)
	s.restart(t)
	second, accepted := s.triage(t, initial)
	if second.RunID == first.RunID || !strings.Contains(second.Prompt, comment) || !strings.Contains(second.Prompt, autoIssueBody) {
		t.Fatalf("stale decision did not retry with all evidence: %s %q", second.RunID, second.Prompt)
	}
	s.complete(t, second, accepted)
	s.readyRun(t, initial.ID)
	job := s.pollRunner(t, 200, "omp-luna", "claude-cloud")
	if job.Preset != "simple" || job.Prompt != second.Prompt || job.TicketID != initial.ID {
		t.Fatalf("freshly classified execution %s %s: %q", job.Preset, job.TicketID, job.Prompt)
	}
}

func TestAutoRouteLateCompletionCannotUndoCancellation(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
	initial := s.issueTicket(t, 1)
	req, completed := s.triage(t, initial)
	if status, data := s.call(t, "POST", "/api/v1/tickets/"+initial.ID+"/cancel", nil); status != 200 {
		t.Fatalf("cancel ticket: %d %s", status, data)
	}
	s.complete(t, req, completed)
	if cancelled := s.waitForState(t, initial.ID, tickets.StateCancelled); cancelled.Agent != "auto" {
		t.Fatalf("late classifier restarted cancelled ticket: %+v", cancelled)
	}
	s.pollRunner(t, 204, "omp-luna", "claude-cloud")
}

func TestAutoRouteRemovedTargetFailsVisibly(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
	initial := s.issueTicket(t, 1)
	req, completed := s.triage(t, initial)
	s.complete(t, req, completed)
	s.readyRun(t, initial.ID)
	dir := filepath.Join(filepath.Dir(s.data), "factory")
	writeFile(t, filepath.Join(dir, factory.FactoryFileName), "schema_version: \"1\"\npipelines:\n  auto:\n    description: Classify a request.\n    route_targets: [standard]\n    steps:\n      - name: triage\n        run: machinist agent classify\n  standard:\n    description: Execute a standard request.\n    steps:\n      - name: implement\n        run: echo Unrelated\n", 0o600)
	// Queued runs deliberately keep their old config through a live reload.
	// A restart makes this target genuinely unavailable to the queued job.
	s.restart(t)
	s.pollRunner(t, 204, "omp-luna", "claude-cloud")
	if failed := s.waitForState(t, initial.ID, tickets.StateFailed); failed.Agent != "simple" {
		t.Fatalf("removed target changed ticket route: %+v", failed)
	}
	message, err := s.store.LatestMessage(t.Context(), initial.ID)
	if err != nil || !strings.Contains(message, "simple") {
		t.Fatalf("missing target did not produce a visible reason: %q (%v)", message, err)
	}
}

func TestAutoRouteUnresolvedIndependentReviewHolds(t *testing.T) {
	s := startAutoRoute(t, map[int]autoIssue{1: {"maintainer", []string{"machinist"}}})
	initial := s.issueTicket(t, 1)
	writeFile(t, filepath.Join(s.output, "unresolved"), "", 0o600)
	req, completed := s.triage(t, initial)
	s.complete(t, req, completed)
	s.readyRun(t, initial.ID)
	job := s.pollRunner(t, 200, "omp-luna", "claude-cloud")
	s.complete(t, job, s.execute(t, job))
	held := s.waitForState(t, initial.ID, tickets.StatePRReady)
	if held.PRNumber == 0 || held.PRState != tickets.PROpen || len(s.github.Merged()) != 0 {
		t.Fatalf("unresolved review was not held for a person: %+v", held)
	}
	if s.read(t, "revised") != "revised\n" || s.read(t, "haiku-reviews") != "revision_needed\nrevision_needed\n" {
		t.Fatal("expected one revision followed by one independent re-review")
	}
	if runs, err := s.store.Runs(t.Context(), initial.ID); err != nil || len(runs) != 2 || runs[1].Report == nil || !strings.HasPrefix(runs[1].Report.Summary, "Left open: the review still asks for changes") {
		t.Fatalf("missing unresolved review hold: %+v (%v)", runs, err)
	}
}
