package controlplane

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestRerunFromStepHTTP(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{
			"default": {
				Name: "default",
				Steps: []runner.Step{
					{Name: "checkout", Run: "true"},
					{Name: "implement", Run: "true"},
					{Name: "review", Run: "true"},
					{Name: "publish", Run: "true"},
				},
			},
		},
		Files: map[string]string{},
	}
	f.server.factory = loaded
	f.server.engine.Factory = loaded

	ticket := f.assign(t, "resume-1")
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run1, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run1 == nil {
		t.Fatalf("run1 = %+v, err = %v", run1, err)
	}

	// Complete run1 as failed at review with a checkpoint.
	completion := protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step review: exit 1",
		FailedStep: "review",
		Checkpoint: &protocol.Checkpoint{
			FailedStep: "review",
			HeadSHA:    "1111111",
			Patch:      []byte("patch-data"),
			ControlFiles: map[string]string{
				"assumptions.md": "private checkpoint notes",
				"review.json":    `{"verdict":"revision_needed","summary":"Missing coverage","extra":"private data","findings":[{"file":"run.go","line":12,"text":"Cover retries"},{"text":"already fixed","addressed":true}]}`,
			},
		},
		Stages: []protocol.StageResult{
			{Name: "checkout", Kind: "step", State: "succeeded"},
			{Name: "implement", Kind: "step", State: "succeeded"},
			{Name: "review", Kind: "step", State: "failed", Error: "exit 1"},
			{Name: "publish", Kind: "step", State: protocol.StageSkipped},
		},
	}
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run1.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
	}

	// Ticket detail exposes failed_step and checkpoint=true on the run.
	resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("get ticket status = %d: %s", resp.StatusCode, body)
	}
	var detail struct {
		Runs []tickets.Run `json:"runs"`
	}
	if err := json.Unmarshal(body, &detail); err != nil {
		t.Fatal(err)
	}
	if len(detail.Runs) != 1 || detail.Runs[0].FailedStep != "review" || !detail.Runs[0].Checkpoint {
		t.Fatalf("runs = %+v", detail.Runs)
	}

	for _, want := range []string{`"verdict":"revision_needed"`, "Missing coverage", "Cover retries", "run.go"} {
		if !strings.Contains(string(body), want) {
			t.Fatalf("missing review %q in %s", want, body)
		}
	}
	for _, private := range []string{"private checkpoint notes", "patch-data", "private data", "already fixed"} {
		if strings.Contains(string(body), private) {
			t.Fatalf("unexpected checkpoint field %q", private)
		}
	}
	// Existing authenticated job readers can see eligible review feedback.
	readToken, err := f.store.CreateScopedToken(t.Context(), "review-reader", tickets.RoleOperator, tickets.ScopeRead)
	if err != nil {
		t.Fatal(err)
	}
	runToken, err := f.store.CreateScopedToken(t.Context(), "review-operator", tickets.RoleOperator, tickets.ScopeRun)
	if err != nil {
		t.Fatal(err)
	}
	runnerToken, err := f.store.CreateToken(t.Context(), "review-runner", tickets.RoleRunner)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		token string
		want  int
		show  bool
	}{{readToken, http.StatusOK, true}, {runToken, http.StatusOK, true}, {runnerToken, http.StatusForbidden, false}, {"", http.StatusUnauthorized, false}} {
		resp, body := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, tc.token, nil)
		if resp.StatusCode != tc.want || strings.Contains(string(body), "Missing coverage") != tc.show {
			t.Fatalf("review scope status=%d want=%d", resp.StatusCode, tc.want)
		}
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"

	// Invalid from_step values return 400 Bad Request.
	for _, tc := range []struct {
		step string
		want string
	}{
		{"checkout", "cannot resume from step"},
		{"implement", "invalid resume step"},
		{"nonexistent", "is not in pipeline"},
		{"publish", "after failed step"},
	} {
		resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": tc.step, "observed_checkpoint_run_id": run1.RunID, "comment": "must not be added"})
		if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), tc.want) {
			t.Fatalf("from_step=%q: status=%d body=%s", tc.step, resp.StatusCode, body)
		}
	}

	// A PR reference cannot bypass its validation by requesting a checkpoint.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]any{"from_step": "review", "pr_number": 123, "comment": "must not be added"})
	if resp.StatusCode != http.StatusBadRequest {
		t.Fatalf("checkpoint with PR reference = %d: %s", resp.StatusCode, body)
	}

	for _, request := range []map[string]string{
		{"from_step": "review", "comment": "missing checkpoint ID"},
		{"from_step": "review", "comment": "blank checkpoint ID", "observed_checkpoint_run_id": " "},
		{"observed_checkpoint_run_id": run1.RunID, "comment": "missing step"},
	} {
		resp, body := f.call(t, http.MethodPost, rerunPath, runToken, request)
		if resp.StatusCode != http.StatusBadRequest {
			t.Fatalf("invalid checkpoint request %v = %d: %s", request, resp.StatusCode, body)
		}
	}
	_, unchanged := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, runToken, nil)
	for _, text := range []string{"missing checkpoint ID", "blank checkpoint ID", "missing step"} {
		if strings.Contains(string(unchanged), text) {
			t.Fatalf("rejected instruction %q was recorded", text)
		}
	}

	// Valid from_step="review" succeeds and queues a resumed run carrying the checkpoint.
	resp, body = f.call(t, http.MethodPost, rerunPath, runToken, map[string]string{"from_step": "review", "observed_checkpoint_run_id": run1.RunID, "comment": "Check the tests.\nKeep the checkpoint."})
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("rerun from_step status = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	_, fresh := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if strings.Contains(string(fresh), "Missing coverage") {
		t.Fatal("stale review after rerun")
	}
	run2, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run2 == nil {
		t.Fatalf("run2 = %+v, err = %v", run2, err)
	}
	if run2.ResumeFromStep != "review" || run2.Checkpoint == nil || string(run2.Checkpoint.Patch) != "patch-data" {
		t.Fatalf("run2 = %+v", run2)
	}
	if !strings.Contains(run2.Prompt, "Check the tests.\nKeep the checkpoint.") || strings.Contains(run2.Prompt, "must not be added") {
		t.Fatalf("unexpected resumed prompt: %s", run2.Prompt)
	}

	// A replacement checkpoint at the same step must not accept the old page's instructions.
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run2.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete replacement checkpoint = %d: %s", resp.StatusCode, body)
	}
	resp, body = f.call(t, http.MethodPost, rerunPath, runToken, map[string]string{"from_step": "review", "observed_checkpoint_run_id": run1.RunID, "comment": "stale instruction"})
	if resp.StatusCode != http.StatusConflict {
		t.Fatalf("stale checkpoint = %d: %s", resp.StatusCode, body)
	}
	_, fresh = f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, f.token, nil)
	if strings.Contains(string(fresh), "stale instruction") {
		t.Fatal("stale instruction was recorded")
	}
	resp, body = f.call(t, http.MethodPost, rerunPath, runToken, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("replacement checkpoint retry = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run2, err = f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run2 == nil {
		t.Fatalf("replacement assignment = %+v, err = %v", run2, err)
	}

	// Complete run2 as failed WITHOUT a checkpoint (e.g. checkout failed).
	if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run2.RunID+"/complete", f.token, protocol.Completion{
		State:      tickets.RunFailed,
		Error:      "step checkout: exit 1",
		FailedStep: "checkout",
	}); resp.StatusCode != http.StatusNoContent {
		t.Fatalf("complete run2 status = %d: %s", resp.StatusCode, body)
	}

	_, latest := f.call(t, http.MethodGet, "/api/v1/tickets/"+ticket.ID, runToken, nil)
	if strings.Contains(string(latest), "Missing coverage") {
		t.Fatal("old review after newer failed run without checkpoint")
	}

	// Asking for from_step when no checkpoint exists returns 400.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "review"})
	if resp.StatusCode != http.StatusBadRequest || !strings.Contains(string(body), "checkpoint") {
		t.Fatalf("expected 400 without checkpoint, got %d: %s", resp.StatusCode, body)
	}

	// Calling POST /rerun with NO body preserves full-from-start rerun behavior.
	resp, body = f.call(t, http.MethodPost, rerunPath, f.token, nil)
	if resp.StatusCode != http.StatusOK || decodeTicket(t, body).State != tickets.StateWorking {
		t.Fatalf("full rerun status = %d: %s", resp.StatusCode, body)
	}
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	run3, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
	if err != nil || run3 == nil {
		t.Fatalf("run3 = %+v, err = %v", run3, err)
	}
	if run3.ResumeFromStep != "" || run3.Checkpoint != nil {
		t.Fatalf("expected full rerun without resume state, got %+v", run3)
	}
}

func TestRerunWhileWaitingReturnsConflict(t *testing.T) {
	f := newFixture(t)
	ticket := f.assign(t, "waiting-rerun")
	if _, _, err := f.store.Apply(t.Context(), ticket.ID, tickets.StateWorking, tickets.Transition{
		State: tickets.StateWaiting,
		Gate:  &tickets.Gate{Step: "approve", Message: "Proceed?"},
	}); err != nil {
		t.Fatal(err)
	}

	rerunPath := "/api/v1/tickets/" + ticket.ID + "/rerun"
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, nil); resp.StatusCode != http.StatusConflict {
		t.Fatalf("full rerun while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
	if resp, body := f.call(t, http.MethodPost, rerunPath, f.token, map[string]string{"from_step": "implement"}); resp.StatusCode != http.StatusConflict {
		t.Fatalf("rerun from_step while waiting: status=%d body=%s, want 409", resp.StatusCode, body)
	}
}

func TestResumedFailureSuppressesInheritedReview(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{{Name: "checkout", Run: "true"}, {Name: "review", Run: "true"}}}}, Files: map[string]string{}}
	f.server.factory = loaded
	f.server.engine.Factory = loaded
	ticket := f.assign(t, "resume-inherited-review")
	path := "/api/v1/tickets/" + ticket.ID
	old := `{"verdict":"revision_needed","summary":"Old review"}`
	changed := `{"verdict":"revision_needed","summary":"Fresh review"}`
	var priorRunID string
	for i, tc := range []struct {
		raw, want string
		resume    bool
	}{{old, "Old review", false}, {old, "", true}, {changed, "", true}, {changed, "Fresh review", false}, {changed, "", true}} {
		if i > 0 {
			var request any
			if tc.resume {
				request = map[string]string{"from_step": "review"}
			}
			if resp, body := f.call(t, http.MethodPost, path+"/rerun", f.token, request); resp.StatusCode != http.StatusOK {
				t.Fatalf("rerun %d status=%d %s", i, resp.StatusCode, body)
			}
		}
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		run, err := f.server.engine.Assign(t.Context(), "runner-1", []string{protocol.StepsHarness}, nil, false)
		if err != nil || run == nil {
			t.Fatalf("run %d %+v %v", i, run, err)
		}
		if tc.resume != (run.Checkpoint != nil) {
			t.Fatal("unexpected restored source checkpoint")
		}
		completion := protocol.Completion{State: tickets.RunFailed, Error: "review exit 1", FailedStep: "review", Checkpoint: &protocol.Checkpoint{FailedStep: "review", HeadSHA: "1111111", ControlFiles: map[string]string{"review.json": tc.raw}}}
		if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete %d status=%d %s", i, resp.StatusCode, body)
		}
		// The existing retention policy drops old checkpoints at completion,
		// so even changed bytes after resume cannot prove a fresh review.
		if tc.resume {
			if _, err := f.store.CheckpointControlFile(t.Context(), priorRunID, "review.json"); err != tickets.ErrNotFound {
				t.Fatalf("source retained unexpectedly: %v", err)
			}
		}
		priorRunID = run.RunID
		resp, body := f.call(t, http.MethodGet, path, f.token, nil)
		if resp.StatusCode != http.StatusOK {
			t.Fatalf("detail status=%d", resp.StatusCode)
		}
		var detail struct {
			Review *struct {
				Summary string `json:"summary"`
			} `json:"review"`
		}
		if err := json.Unmarshal(body, &detail); err != nil {
			t.Fatal(err)
		}
		got := ""
		if detail.Review != nil {
			got = detail.Review.Summary
		}
		if got != tc.want {
			t.Fatalf("run %d review=%q want=%q", i, got, tc.want)
		}
	}
}

func TestOnlyASignedInPersonCanAmendAuthoredTestsForOneRetry(t *testing.T) {
	f := newFixture(t)
	loaded := &factory.Factory{
		Presets: map[string]factory.Preset{"default": {Name: "default", Steps: []runner.Step{
			{Name: "checkout", Run: "true"}, {Name: "implement", Run: "true"},
		}}},
		Files: map[string]string{},
	}
	f.server.factory = loaded
	f.server.engine.Factory = loaded
	ticket := f.assign(t, "amend-1")
	path := "/api/v1/tickets/" + ticket.ID + "/rerun"
	old := []string{protocol.StepsHarness, protocol.MaxTokensCapability}
	next := func() *runner.RunRequest {
		t.Helper()
		if err := f.server.engine.Tick(t.Context()); err != nil {
			t.Fatal(err)
		}
		run, err := f.server.engine.Assign(t.Context(), "runner-1", append(slices.Clone(old), protocol.TestAmendmentCapability), nil, false)
		if err != nil || run == nil {
			t.Fatalf("run = %+v, err = %v", run, err)
		}
		return run
	}
	fail := func(run *runner.RunRequest, checkpoint *protocol.Checkpoint) {
		t.Helper()
		completion := protocol.Completion{State: tickets.RunFailed, Error: "step implement: exit 1", FailedStep: "implement", Checkpoint: checkpoint}
		if resp, body := f.call(t, http.MethodPost, "/api/v1/runs/"+run.RunID+"/complete", f.token, completion); resp.StatusCode != http.StatusNoContent {
			t.Fatalf("complete status = %d: %s", resp.StatusCode, body)
		}
	}
	cookie := f.signInCookie(t, f.token)
	person := func(body map[string]any) int {
		t.Helper()
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		request, err := http.NewRequest(http.MethodPost, f.http.URL+path, bytes.NewReader(encoded))
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Content-Type", "application/json")
		request.Header.Set("Origin", f.http.URL)
		request.AddCookie(cookie)
		response, err := f.http.Client().Do(request)
		if err != nil {
			t.Fatal(err)
		}
		response.Body.Close()
		return response.StatusCode
	}

	const statement = "test_zero should be 0.0"
	longStatement := statement + " " + strings.Repeat("a", maxGateReasonBytes-len(statement)-1)
	exact := func() *protocol.Checkpoint {
		return &protocol.Checkpoint{FailedStep: "implement", Exact: true, HeadSHA: "1111111", BaseSHA: "1111111"}
	}
	first := next()
	if first.OwnerTestAmendment != "" {
		t.Fatalf("first run carries an amendment: %+v", first)
	}
	fail(first, exact())
	amend := func(run *runner.RunRequest, comment string) map[string]any {
		return map[string]any{"from_step": "implement", "observed_checkpoint_run_id": run.RunID, "comment": comment, "amend_tests": true}
	}

	// A token is what an agent or a script can hold, so even a full one is refused.
	if resp, body := f.call(t, http.MethodPost, path, f.token, amend(first, statement)); resp.StatusCode != http.StatusForbidden {
		t.Fatalf("token amendment = %d: %s", resp.StatusCode, body)
	}
	for name, body := range map[string]map[string]any{
		"no statement":  amend(first, " "),
		"too long":      amend(first, strings.Repeat("x", maxGateReasonBytes+1)),
		"NUL":           amend(first, "test_zero\x00"),
		"no checkpoint": {"from_step": "implement", "comment": statement, "amend_tests": true},
		"no step":       {"comment": statement, "amend_tests": true},
	} {
		if status := person(body); status != http.StatusBadRequest {
			t.Fatalf("%s: status = %d", name, status)
		}
	}

	// The same words sent as ordinary instructions reach the prompt only.
	if resp, body := f.call(t, http.MethodPost, path, f.token, map[string]any{"from_step": "implement", "observed_checkpoint_run_id": first.RunID, "comment": statement}); resp.StatusCode != http.StatusOK {
		t.Fatalf("instructions = %d: %s", resp.StatusCode, body)
	}
	second := next()
	if second.OwnerTestAmendment != "" || !strings.Contains(second.Prompt, statement) {
		t.Fatalf("instructions became an amendment: %+v", second)
	}
	fail(second, exact())

	if status := person(amend(second, longStatement)); status != http.StatusOK {
		t.Fatalf("amendment status = %d", status)
	}
	// A runner from before test amendments would drop the statement and spend the
	// checkpoint, so it never gets the retry, and the job says what it waits for.
	if err := f.server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	for _, probed := range []bool{false, true} {
		if run, err := f.server.engine.Assign(t.Context(), "old", old, nil, probed); err != nil || run != nil {
			t.Fatalf("probed %v: an old runner got %+v, %v", probed, run, err)
		}
	}
	waits := func(offers []string, want bool) {
		t.Helper()
		if err := f.store.RecordRunner(t.Context(), "old", "local", offers, nil, 1, false); err != nil {
			t.Fatal(err)
		}
		for page, text := range map[string]string{"/api/v1/tickets/" + ticket.ID: `"waiting_for":["test_amendment"]`, "/api/v1/runners": `"harnesses":["test_amendment"]`} {
			if _, body := f.call(t, http.MethodGet, page, f.token, nil); strings.Contains(string(body), text) != want {
				t.Fatalf("%s with %v: want %s %v in %s", page, offers, text, want, body)
			}
		}
	}
	waits(old, true)
	waits(append(slices.Clone(old), protocol.TestAmendmentCapability), false)
	amended := next()
	if amended.OwnerTestAmendment != longStatement || amended.ResumeFromStep != "implement" || !strings.Contains(amended.Prompt, longStatement) {
		t.Fatalf("amended run len(amendment)=%d want=%d resume=%q prompt_contains=%v", len(amended.OwnerTestAmendment), len(longStatement), amended.ResumeFromStep, strings.Contains(amended.Prompt, longStatement))
	}
	fail(amended, exact())
	if resp, body := f.call(t, http.MethodPost, path, f.token, map[string]any{"from_step": "implement"}); resp.StatusCode != http.StatusOK {
		t.Fatalf("plain retry = %d: %s", resp.StatusCode, body)
	}
	plain := next()
	if plain.OwnerTestAmendment != "" {
		t.Fatalf("an earlier amendment outlived its retry: %+v", plain)
	}

	// A checkpoint that is not exact never reaches the step as a trusted retry, so nothing may be lost silently.
	inexact := exact()
	inexact.Exact = false
	fail(plain, inexact)
	if status := person(amend(plain, statement)); status == http.StatusOK {
		t.Fatal("an inexact checkpoint accepted an amendment")
	}
}
