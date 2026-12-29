package controlplane

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/maintenance"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/sources"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestFleetMaintenanceAllowsExistingRunToReport(t *testing.T) {
	cfg := testConfig()
	cfg.GitHub.Repositories = []string{"owner/repo"}
	fakegh.Install(t, cfg.GitHub.Handle)
	store := openTestStore(t)
	server, err := New(cfg, store, testFactory(), "test", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "maintenance")
	if err := server.SetMaintenanceFile(marker); err != nil {
		t.Fatal(err)
	}
	token, err := store.CreateToken(t.Context(), "operator-runner", tickets.RoleAll)
	if err != nil {
		t.Fatal(err)
	}
	web := httptest.NewServer(server.Handler())
	t.Cleanup(web.Close)
	f := &fixture{server: server, store: store, http: web, token: token}
	active := f.queueRun(t)
	check := func(method, path string, body any, want int) []byte {
		t.Helper()
		resp, raw := f.call(t, method, path, token, body)
		if resp.StatusCode != want {
			t.Fatalf("%s %s = %d: %s; want %d", method, path, resp.StatusCode, raw, want)
		}
		return raw
	}
	queued := sources.AssignRequest{RequestID: "queued", Repo: "owner/repo", Title: "Do next", Body: "Do next"}
	check(http.MethodPost, "/api/v1/tickets", queued, http.StatusCreated)
	if err := server.engine.Tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if r, _ := f.call(t, http.MethodGet, "/api/v1/maintenance", "", nil); r.StatusCode != http.StatusUnauthorized {
		t.Fatalf("unauthenticated maintenance status = %d", r.StatusCode)
	}
	var status maintenance.Status
	raw := check(http.MethodGet, "/api/v1/maintenance", nil, http.StatusOK)
	if err := json.Unmarshal(raw, &status); err != nil || status != (maintenance.Status{Configured: true, Fenced: true}) {
		t.Fatalf("maintenance status = %s: %v", raw, err)
	}
	blocked := queued
	blocked.RequestID = "blocked"
	check(http.MethodPost, "/api/v1/tickets", blocked, http.StatusServiceUnavailable)
	check(http.MethodPost, "/api/v1/automations/nightly/run", nil, http.StatusServiceUnavailable)
	mcp := map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]string{"name": "run_job"}}
	if raw := check(http.MethodPost, "/mcp", mcp, http.StatusOK); !strings.Contains(string(raw), maintenance.ErrFenced.Error()) {
		t.Fatalf("MCP run_job not blocked: %s", raw)
	}
	poll := protocol.PollRequest{Harnesses: []string{protocol.StepsHarness}}
	check(http.MethodPost, "/api/v1/runners/poll", poll, http.StatusNoContent)
	path := "/api/v1/runs/" + active.RunID
	var beat protocol.HeartbeatResponse
	raw = check(http.MethodPost, path+"/heartbeat", nil, http.StatusOK)
	if err := json.Unmarshal(raw, &beat); err != nil || beat.Cancel {
		t.Fatalf("active heartbeat = %s: %v", raw, err)
	}
	event := json.RawMessage(`{"sequence":1,"time":"2026-01-02T03:04:05Z","type":"step.started","message":"name=work"}`)
	check(http.MethodPost, path+"/events", protocol.RunEventBatch{Events: []json.RawMessage{event}}, http.StatusOK)
	check(http.MethodPost, path+"/complete", protocol.Completion{State: tickets.RunFailed, Error: "test failure"}, http.StatusNoContent)
	if run, err := store.Run(t.Context(), active.RunID); err != nil || run.Status != tickets.RunFailed {
		t.Fatalf("completion not persisted: %+v, %v", run, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	check(http.MethodPost, "/api/v1/runners/poll", poll, http.StatusOK)
	check(http.MethodPost, "/api/v1/tickets", blocked, http.StatusCreated)
}
