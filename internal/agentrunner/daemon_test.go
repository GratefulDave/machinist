package agentrunner

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

const fixtureRun = "run_0123456789abcdef01234567"

type fakeControlPlane struct {
	mu          sync.Mutex
	queue       []string
	polls       atomic.Int64
	poll        protocol.PollRequest
	token       string
	heartbeat   func() (int, protocol.HeartbeatResponse)
	completeErr atomic.Int64
	completions map[string]protocol.Completion
	done        chan string
	// githubToken, when set, goes with each run, as from a GitHub App.
	githubToken string
}

func newFakeControlPlane(queue ...string) *fakeControlPlane {
	return &fakeControlPlane{queue: queue, completions: map[string]protocol.Completion{}, done: make(chan string, 16), heartbeat: func() (int, protocol.HeartbeatResponse) { return http.StatusOK, protocol.HeartbeatResponse{} }}
}

func (f *fakeControlPlane) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.token = r.Header.Get("Authorization")
	f.mu.Unlock()
	switch {
	case strings.HasSuffix(r.URL.Path, "/runners/poll"):
		f.polls.Add(1)
		var request protocol.PollRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		f.mu.Lock()
		defer f.mu.Unlock()
		f.poll = request
		if len(f.queue) == 0 {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		id := f.queue[0]
		f.queue = f.queue[1:]
		_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default", GitHubToken: f.githubToken})
	case strings.HasSuffix(r.URL.Path, "/github-token"):
		_ = json.NewEncoder(w).Encode(protocol.GitHubToken{Token: "fresh-for-" + strings.Split(r.URL.Path, "/")[4]})
	case strings.HasSuffix(r.URL.Path, "/heartbeat"):
		status, body := f.heartbeat()
		w.WriteHeader(status)
		_ = json.NewEncoder(w).Encode(body)
	case strings.HasSuffix(r.URL.Path, "/events"):
		_ = json.NewEncoder(w).Encode(protocol.RunEventPage{})
	case strings.HasSuffix(r.URL.Path, "/complete"):
		if f.completeErr.Add(-1) >= 0 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		var completion protocol.Completion
		_ = json.NewDecoder(r.Body).Decode(&completion)
		id := strings.Split(r.URL.Path, "/")[4]
		f.mu.Lock()
		f.completions[id] = completion
		f.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
		f.done <- id
	}
}

func (f *fakeControlPlane) completion(id string) protocol.Completion {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.completions[id]
}

type executorFunc func(context.Context, runner.RunRequest) runner.RunResult

func (e executorFunc) Execute(ctx context.Context, request runner.RunRequest) runner.RunResult {
	return e(ctx, request)
}

func startDaemon(t *testing.T, plane *fakeControlPlane, slots int, executor Executor) (*Daemon, context.CancelFunc) {
	t.Helper()
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	daemon := &Daemon{
		config:            config.Runner{DataDirectory: t.TempDir(), Slots: slots},
		client:            NewClient(server.URL, "runner-token"),
		executor:          executor,
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() {
		cancel()
		select {
		case <-finished:
		case <-time.After(10 * time.Second):
			t.Error("daemon did not stop")
		}
	})
	return daemon, cancel
}

func waitDone(t *testing.T, plane *fakeControlPlane) string {
	t.Helper()
	select {
	case id := <-plane.done:
		return id
	case <-time.After(10 * time.Second):
		t.Fatal("run did not complete")
		return ""
	}
}

func serveFleetSocket(t *testing.T, handler func(http.ResponseWriter, string, capacityClaim)) string {
	t.Helper()
	// Darwin Unix paths are shorter than t.TempDir paths for these tests.
	directory, err := os.MkdirTemp("/tmp", "mch-cap-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(directory) })
	path := filepath.Join(directory, "s")
	listener, err := net.Listen("unix", path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	server := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var claim capacityClaim
		if err := json.NewDecoder(r.Body).Decode(&claim); err != nil {
			t.Errorf("invalid capacity request: %v", err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		operation, ok := strings.CutPrefix(r.URL.Path, "/v1/agent/")
		if !ok || r.Method != http.MethodPost || r.Header.Get("Authorization") != "" {
			t.Errorf("unexpected capacity request %s %s or control-plane credentials", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		handler(w, operation, claim)
	})}
	go func() { _ = server.Serve(listener) }()
	t.Cleanup(func() { _ = server.Close() })
	return path
}

func fleetDaemon(t *testing.T, directory, socket string, plane http.Handler, executor Executor) *Daemon {
	t.Helper()
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	return &Daemon{
		config:            config.Runner{DataDirectory: directory, CapacitySocket: socket, Slots: 1},
		client:            NewClient(server.URL, "runner-token"),
		executor:          executor,
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
}

func runFleetDaemon(t *testing.T, daemon *Daemon) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := daemon.Run(ctx); err != nil {
			t.Errorf("runner stopped: %v", err)
		}
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("runner did not stop")
		}
	}
	t.Cleanup(stop)
	return stop
}

func awaitFleet[T any](t *testing.T, channel <-chan T) T {
	t.Helper()
	select {
	case event := <-channel:
		return event
	case <-time.After(5 * time.Second):
		t.Fatal("timed out waiting for fleet event")
		var zero T
		return zero
	}
}

func fleetLease(w http.ResponseWriter) {
	_ = json.NewEncoder(w).Encode(map[string]string{"lease_id": "lease-one"})
}

func TestFleetCapacityNoWorkReleasesBeforeNextPoll(t *testing.T) {
	plane := newFakeControlPlane()
	released := make(chan capacityClaim, 1)
	denied := make(chan struct{}, 1)
	var admissions atomic.Int64
	var original capacityClaim
	var mu sync.Mutex
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		mu.Lock()
		defer mu.Unlock()
		switch operation {
		case "claim":
			attempt := admissions.Add(1)
			if attempt > 1 {
				if claim.Nonce == original.Nonce || claim.Runner != original.Runner || claim.Slot != original.Slot {
					t.Errorf("second claim reused wrong identity: %+v", claim)
				}
				if attempt == 4 {
					denied <- struct{}{}
				}
				w.WriteHeader(http.StatusConflict)
				return
			}
			original = claim
		case "release":
			if claim.Runner != original.Runner || claim.Nonce != original.Nonce || claim.Slot != 0 || claim.LeaseID != "lease-one" || claim.RunID != "" || plane.polls.Load() != 1 {
				t.Errorf("release did not follow the same empty poll: %+v (%d polls)", claim, plane.polls.Load())
			}
			released <- claim
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
		fleetLease(w)
	})
	stop := runFleetDaemon(t, fleetDaemon(t, t.TempDir(), socket, plane, nil))
	claim := awaitFleet(t, released)
	awaitFleet(t, denied)
	stop()
	if claim.Runner == "" || claim.Nonce == "" || plane.polls.Load() != 1 {
		t.Fatalf("claim %+v, polls %d", claim, plane.polls.Load())
	}
}

func TestFleetCapacityDrainDoesNotStopRunningWork(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun, "run_123456789abcdef012345678")
	var draining atomic.Bool
	var denials atomic.Int64
	denied := make(chan struct{}, 1)
	started := make(chan struct{}, 1)
	exited := make(chan struct{})
	bound := make(chan capacityClaim, 1)
	released := make(chan capacityClaim, 1)
	beats := make(chan struct{}, 1)
	plane.heartbeat = func() (int, protocol.HeartbeatResponse) {
		if draining.Load() {
			select {
			case beats <- struct{}{}:
			default:
			}
		}
		return http.StatusOK, protocol.HeartbeatResponse{}
	}
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			if draining.Load() {
				if denials.Add(1) == 3 {
					denied <- struct{}{}
				}
				w.WriteHeader(http.StatusConflict)
				return
			}
		case "bind":
			bound <- claim
		case "release":
			if completion := plane.completion(fixtureRun); completion.State != string(runner.StateSucceeded) {
				t.Errorf("released before successful completion: %+v", completion)
			}
			released <- claim
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
		fleetLease(w)
	})
	executor := executorFunc(func(ctx context.Context, request runner.RunRequest) runner.RunResult {
		if request.RunID != fixtureRun {
			t.Errorf("draining runner started another run: %s", request.RunID)
			return runner.RunResult{State: runner.StateFailed}
		}
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return runner.RunResult{State: runner.StateCancelled}
		case <-exited:
			return runner.RunResult{State: runner.StateSucceeded}
		}
	})
	stop := runFleetDaemon(t, fleetDaemon(t, t.TempDir(), socket, plane, executor))
	initial := awaitFleet(t, bound)
	awaitFleet(t, started)
	draining.Store(true)
	awaitFleet(t, beats)
	close(exited)
	if final := awaitFleet(t, released); initial != final || final.RunID != fixtureRun || final.LeaseID != "lease-one" {
		t.Fatalf("released wrong reservation: bind=%+v release=%+v", initial, final)
	}
	awaitFleet(t, denied)
	stop()
	if plane.polls.Load() != 1 {
		t.Fatalf("draining runner polled %d times", plane.polls.Load())
	}
}

func TestFleetCapacityMissingSocketDoesNotPoll(t *testing.T) {
	plane := newFakeControlPlane()
	directory := t.TempDir()
	daemon := fleetDaemon(t, directory, filepath.Join(directory, "missing.sock"), plane, nil)
	ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
	defer cancel()
	if err := daemon.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if plane.polls.Load() != 0 {
		t.Fatalf("runner polled without a socket")
	}
}

func TestFleetCapacityAmbiguousPollQuarantinesOriginalLease(t *testing.T) {
	var polls atomic.Int64
	plane := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		// The control plane might have assigned work but lost the response.
		_, _ = io.WriteString(w, `{"run_id":`)
	})
	var claims atomic.Int64
	claimed := make(chan capacityClaim, 1)
	quarantined := make(chan capacityClaim, 1)
	denied := make(chan struct{}, 1)
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			count := claims.Add(1)
			if count > 1 {
				if count == 3 {
					denied <- struct{}{}
				}
				w.WriteHeader(http.StatusConflict)
				return
			}
			claimed <- claim
		case "uncertain":
			quarantined <- claim
		default:
			t.Errorf("ambiguous poll must not send %s", operation)
		}
		fleetLease(w)
	})
	stop := runFleetDaemon(t, fleetDaemon(t, t.TempDir(), socket, plane, nil))
	original := awaitFleet(t, claimed)
	uncertain := awaitFleet(t, quarantined)
	original.LeaseID = "lease-one"
	if uncertain != original {
		t.Fatalf("quarantined %+v instead of %+v", uncertain, original)
	}
	awaitFleet(t, denied)
	stop()
	if polls.Load() != 1 {
		t.Fatalf("ambiguous poll was repeated: %d polls", polls.Load())
	}
}

func TestFleetCapacityLostClaimReplyReleasesByOriginalNonce(t *testing.T) {
	plane := newFakeControlPlane()
	claims := make(chan capacityClaim, 1)
	releases := make(chan capacityClaim, 1)
	var admissions atomic.Int64
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			if admissions.Add(1) > 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
			claims <- claim
			// Returning truncated JSON is indistinguishable from a lost
			// response after the capacity service reserved the slot.
			_, _ = io.WriteString(w, `{"lease_id":`)
		case "release":
			releases <- claim
			fleetLease(w)
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
	})
	stop := runFleetDaemon(t, fleetDaemon(t, t.TempDir(), socket, plane, nil))
	original := awaitFleet(t, claims)
	if released := awaitFleet(t, releases); released != original || released.LeaseID != "" {
		t.Fatalf("reconciled wrong claim: original=%+v release=%+v", original, released)
	}
	stop()
	if plane.polls.Load() != 0 {
		t.Fatalf("runner polled without a confirmed capacity claim")
	}
}

func TestFleetCapacitySocketLossDoesNotInterruptWork(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun, "run_123456789abcdef012345678")
	started := make(chan struct{}, 1)
	exit := make(chan struct{})
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, _ capacityClaim) {
		fleetLease(w)
	})
	executor := executorFunc(func(ctx context.Context, request runner.RunRequest) runner.RunResult {
		started <- struct{}{}
		select {
		case <-ctx.Done():
			return runner.RunResult{State: runner.StateCancelled}
		case <-exit:
			return runner.RunResult{State: runner.StateSucceeded}
		}
	})
	directory := t.TempDir()
	stop := runFleetDaemon(t, fleetDaemon(t, directory, socket, plane, executor))
	awaitFleet(t, started)
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	close(exit)
	if id := awaitFleet(t, plane.done); id != fixtureRun {
		t.Fatalf("unexpected completion: %s", id)
	}
	stop()
	if completion := plane.completion(fixtureRun); completion.State != string(runner.StateSucceeded) || plane.polls.Load() != 1 {
		t.Fatalf("socket loss: completion=%+v polls=%d", completion, plane.polls.Load())
	}
	record, err := os.ReadFile(filepath.Join(directory, "capacity-slot-0.json"))
	if err != nil {
		t.Fatal(err)
	}
	var pending capacityRecord
	if err := json.Unmarshal(record, &pending); err != nil || pending.Next != "release" || pending.Claim.RunID != fixtureRun || pending.Claim.LeaseID != "lease-one" {
		t.Fatalf("lost release after socket removal: %+v, err=%v", pending, err)
	}
}

func TestFleetCapacityAmbiguousBindHoldsUntilRunExits(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	uncertain := make(chan capacityClaim, 1)
	released := make(chan capacityClaim, 1)
	var claims atomic.Int64
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			if claims.Add(1) > 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
		case "bind":
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case "uncertain":
			uncertain <- claim
		case "release":
			if completion := plane.completion(fixtureRun); completion.State != string(runner.StateSucceeded) {
				t.Errorf("released before run completion: %+v", completion)
			}
			released <- claim
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
		fleetLease(w)
	})
	executor := executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		return runner.RunResult{State: runner.StateSucceeded}
	})
	stop := runFleetDaemon(t, fleetDaemon(t, t.TempDir(), socket, plane, executor))
	known := awaitFleet(t, uncertain)
	after := awaitFleet(t, released)
	stop()
	if known != after || known.RunID != fixtureRun || known.LeaseID == "" || plane.polls.Load() != 1 {
		t.Fatalf("bind outcome was not reconciled against the assigned run: uncertain=%+v release=%+v polls=%d", known, after, plane.polls.Load())
	}
}

func TestFleetCapacityRestartsWithUnacknowledgedRelease(t *testing.T) {
	directory := t.TempDir()
	plane := newFakeControlPlane()
	original := make(chan capacityClaim, 1)
	retried := make(chan capacityClaim, 1)
	var admissions atomic.Int64
	var nowOnline atomic.Bool
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			if admissions.Add(1) > 1 {
				w.WriteHeader(http.StatusConflict)
				return
			}
		case "release":
			if nowOnline.Load() {
				select {
				case retried <- claim:
				default:
				}
			} else {
				select {
				case original <- claim:
				default:
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
		fleetLease(w)
	})
	first := runFleetDaemon(t, fleetDaemon(t, directory, socket, plane, nil))
	release := awaitFleet(t, original)
	first()
	nowOnline.Store(true)
	second := runFleetDaemon(t, fleetDaemon(t, directory, socket, plane, nil))
	if retry := awaitFleet(t, retried); retry != release || retry.LeaseID == "" {
		t.Fatalf("restart released wrong reservation: before=%+v after=%+v", release, retry)
	}
	second()
	if plane.polls.Load() != 1 {
		t.Fatalf("runner polled again while release was unresolved")
	}
}

func TestFleetCapacityReconcilesRemovedSlotWithoutPollingIt(t *testing.T) {
	directory := t.TempDir()
	plane := newFakeControlPlane()
	original := make(chan capacityClaim, 1)
	retried := make(chan capacityClaim, 1)
	var restarted atomic.Bool
	var removedClaims, retryCount atomic.Int64
	socket := serveFleetSocket(t, func(w http.ResponseWriter, operation string, claim capacityClaim) {
		switch operation {
		case "claim":
			if claim.Slot != 1 || removedClaims.Add(1) != 1 || restarted.Load() {
				w.WriteHeader(http.StatusConflict)
				return
			}
		case "release":
			if !restarted.Load() {
				select {
				case original <- claim:
				default:
				}
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			// Restart with the service still down for the first retry.
			if retryCount.Add(1) == 1 {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			retried <- claim
		default:
			t.Errorf("unexpected capacity operation %s", operation)
		}
		fleetLease(w)
	})

	before := fleetDaemon(t, directory, socket, plane, nil)
	before.config.Slots = 2
	stop := runFleetDaemon(t, before)
	release := awaitFleet(t, original)
	stop()
	restarted.Store(true)

	stop = runFleetDaemon(t, fleetDaemon(t, directory, socket, plane, nil))
	if retry := awaitFleet(t, retried); retry != release || retry.LeaseID == "" || retry.Slot != 1 {
		t.Fatalf("removed slot released wrong reservation: before=%+v after=%+v", release, retry)
	}
	stop()
	if got := plane.polls.Load(); got != 1 {
		t.Fatalf("removed slot polled again: got %d polls", got)
	}
	if got := removedClaims.Load(); got != 1 {
		t.Fatalf("removed slot claimed again: got %d claims", got)
	}
}

func TestDaemonRunsAndReportsResult(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	daemon, _ := startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		return runner.RunResult{State: runner.StateSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: "Done"}}
	}))
	waitDone(t, plane)
	completion := plane.completion(fixtureRun)
	if completion.State != "succeeded" || completion.Report.Summary != "Done" {
		t.Fatalf("completion = %+v", completion)
	}
	plane.mu.Lock()
	token, poll := plane.token, plane.poll
	plane.mu.Unlock()
	if token != "Bearer runner-token" || strings.Join(poll.Harnesses, ",") != protocol.StepsHarness || poll.Kind != "local" || poll.Slots != 1 {
		t.Fatalf("token = %q, poll = %+v", token, poll)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		if _, err := os.Stat(daemon.runDirectory(fixtureRun)); os.IsNotExist(err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("run directory was not removed")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestDaemonStopsAgentWhenControlPlaneSays(t *testing.T) {
	for name, heartbeat := range map[string]func() (int, protocol.HeartbeatResponse){
		"cancel": func() (int, protocol.HeartbeatResponse) {
			return http.StatusOK, protocol.HeartbeatResponse{Cancel: true}
		},
		"conflict": func() (int, protocol.HeartbeatResponse) { return http.StatusConflict, protocol.HeartbeatResponse{} },
		"unknown":  func() (int, protocol.HeartbeatResponse) { return http.StatusNotFound, protocol.HeartbeatResponse{} },
	} {
		t.Run(name, func(t *testing.T) {
			plane := newFakeControlPlane(fixtureRun)
			plane.heartbeat = heartbeat
			startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
				select {
				case <-ctx.Done():
					return runner.RunResult{State: runner.StateCancelled}
				case <-time.After(10 * time.Second):
					return runner.RunResult{State: runner.StateSucceeded}
				}
			}))
			waitDone(t, plane)
			if got := plane.completion(fixtureRun).State; got != "cancelled" {
				t.Fatalf("state = %s", got)
			}
		})
	}
}

func TestDaemonKeepsWorkingWhenControlPlaneIsUnreachable(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	beats := atomic.Int64{}
	plane.heartbeat = func() (int, protocol.HeartbeatResponse) {
		beats.Add(1)
		return http.StatusServiceUnavailable, protocol.HeartbeatResponse{}
	}
	stopped := atomic.Bool{}
	startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
		for beats.Load() < 3 {
			if ctx.Err() != nil {
				stopped.Store(true)
				return runner.RunResult{State: runner.StateCancelled}
			}
			time.Sleep(time.Millisecond)
		}
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	waitDone(t, plane)
	if stopped.Load() || plane.completion(fixtureRun).State != "succeeded" {
		t.Fatalf("stopped = %v, state = %s", stopped.Load(), plane.completion(fixtureRun).State)
	}
}

func TestDaemonRetriesCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	plane.completeErr.Store(3)
	startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		return runner.RunResult{State: runner.StateFailed, Error: "exit 1"}
	}))
	waitDone(t, plane)
	if got := plane.completion(fixtureRun); got.State != "failed" || got.Error != "exit 1" {
		t.Fatalf("completion = %+v", got)
	}
}

func TestDaemonRunsUpToItsSlots(t *testing.T) {
	second := "run_0123456789abcdef01234568"
	plane := newFakeControlPlane(fixtureRun, second)
	release := make(chan struct{})
	running := atomic.Int64{}
	startDaemon(t, plane, 2, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		running.Add(1)
		<-release
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	deadline := time.Now().Add(5 * time.Second)
	for running.Load() != 2 {
		if time.Now().After(deadline) {
			t.Fatalf("running = %d", running.Load())
		}
		time.Sleep(time.Millisecond)
	}
	close(release)
	waitDone(t, plane)
	waitDone(t, plane)
}

func TestFullDaemonDoesNotPoll(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	release := make(chan struct{})
	started := make(chan struct{})
	startDaemon(t, plane, 1, executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
		close(started)
		<-release
		return runner.RunResult{State: runner.StateSucceeded}
	}))
	<-started
	before := plane.polls.Load()
	time.Sleep(50 * time.Millisecond)
	if after := plane.polls.Load(); after != before {
		t.Fatalf("polled while full: %d then %d", before, after)
	}
	close(release)
	waitDone(t, plane)
}

func TestStoppingDaemonStillReportsTheRun(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	started := make(chan struct{})
	_, cancel := startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, _ runner.RunRequest) runner.RunResult {
		close(started)
		<-ctx.Done()
		return runner.RunResult{State: runner.StateCancelled}
	}))
	<-started
	cancel()
	waitDone(t, plane)
	if got := plane.completion(fixtureRun).State; got != "cancelled" {
		t.Fatalf("state = %s", got)
	}
}

// A run that came with a GitHub token can ask the control plane for a new one.
func TestDaemonLetsARunRefreshItsGitHubToken(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	plane.githubToken = "first"
	startDaemon(t, plane, 1, executorFunc(func(ctx context.Context, request runner.RunRequest) runner.RunResult {
		if request.RefreshToken == nil {
			return runner.RunResult{State: runner.StateFailed, Error: "no refresh"}
		}
		token, err := request.RefreshToken(ctx)
		if err != nil {
			return runner.RunResult{State: runner.StateFailed, Error: err.Error()}
		}
		return runner.RunResult{State: runner.StateSucceeded, Report: &protocol.Report{Outcome: "no_change", Summary: token}}
	}))
	waitDone(t, plane)
	if got := plane.completion(fixtureRun); got.Report == nil || got.Report.Summary != "fresh-for-"+fixtureRun {
		t.Fatalf("completion = %+v", got)
	}
}

func TestOnlyALocalRunnerProbesItsHarnesses(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	local, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if _, probed := local.InstalledHarnesses(); !probed {
		t.Fatal("a local runner did not probe")
	}
	kube, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile, Kubernetes: &config.Kubernetes{}}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if harnesses, probed := kube.InstalledHarnesses(); probed || harnesses != nil {
		t.Fatalf("a Kubernetes runner reported (%v, %v) from its own PATH", harnesses, probed)
	}
}

func TestDaemonInstalledHarnessesReflectsPath(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	emptyBin := t.TempDir()
	t.Setenv("PATH", emptyBin)
	emptyDaemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, probed := emptyDaemon.InstalledHarnesses()
	if !probed || len(got) != 0 {
		t.Fatalf("empty PATH InstalledHarnesses = (%v, %v), want ([], true)", got, probed)
	}

	for _, name := range []string{"claude", "codex"} {
		if err := os.WriteFile(filepath.Join(emptyBin, name), []byte("#!/bin/sh\nexit 0\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	populatedDaemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	got, probed = populatedDaemon.InstalledHarnesses()
	if !probed || strings.Join(got, ",") != "claude,codex" {
		t.Fatalf("populated PATH InstalledHarnesses = (%v, %v), want ([claude codex], true)", got, probed)
	}
}

// lockedBuffer is a log that slots can write to at once.
type lockedBuffer struct {
	mu     sync.Mutex
	buffer strings.Builder
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buffer.String()
}

func TestDaemonExplainsARejectedTokenOnceAndBacksOff(t *testing.T) {
	var polls atomic.Int64
	var accept atomic.Bool
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		if accept.Load() {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, `{"error":"invalid token"}`, http.StatusUnauthorized)
	}))
	t.Cleanup(server.Close)
	log := &lockedBuffer{}
	daemon := &Daemon{
		config:       config.Runner{DataDirectory: t.TempDir(), Slots: 2},
		client:       NewClient(server.URL, "runner-token"),
		log:          log,
		pollInterval: 5 * time.Millisecond,
		maxBackoff:   time.Hour,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	time.Sleep(400 * time.Millisecond)
	cancel()
	<-finished

	// Two slots polling every 5ms for 400ms would poll about 160 times.
	// Doubling from 5ms, each slot polls at most 8 times.
	if got := polls.Load(); got > 20 {
		t.Fatalf("polled %d times with a rejected token, want backoff", got)
	}
	want := "the control plane at " + server.URL + " rejected this runner's token"
	if got := strings.Count(log.String(), want); got != 1 {
		t.Fatalf("logged the rejection %d times, want once; log:\n%s", got, log.String())
	}
	if !strings.Contains(log.String(), "a different Machinist") || !strings.Contains(log.String(), "revoked") {
		t.Fatalf("log does not explain the likely causes:\n%s", log.String())
	}
	if strings.Contains(log.String(), "runner poll:") {
		t.Fatalf("logged each rejected poll:\n%s", log.String())
	}
}

func TestDaemonRecoversWhenItsTokenIsAcceptedAgain(t *testing.T) {
	var rejecting atomic.Bool
	rejecting.Store(true)
	var polls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		polls.Add(1)
		if rejecting.Load() {
			http.Error(w, "invalid token", http.StatusUnauthorized)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	log := &lockedBuffer{}
	daemon := &Daemon{
		config:       config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client:       NewClient(server.URL, "runner-token"),
		log:          log,
		pollInterval: 5 * time.Millisecond,
		maxBackoff:   20 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitFor(t, func() bool { return strings.Contains(log.String(), "rejected this runner's token") })
	rejecting.Store(false)
	waitFor(t, func() bool { return strings.Contains(log.String(), "accepted this runner's token") })
	// Back at the normal interval, polls come quickly again.
	before := polls.Load()
	waitFor(t, func() bool { return polls.Load() >= before+10 })
}

func waitFor(t *testing.T, condition func() bool) {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for !condition() {
		if time.Now().After(deadline) {
			t.Fatal("condition not met in time")
		}
		time.Sleep(time.Millisecond)
	}
}

func TestDaemonSendsConfiguredLabelsInPoll(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
			Labels:        []string{"gpu", "macos"},
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	plane.mu.Lock()
	labels := plane.poll.Labels
	plane.mu.Unlock()
	if got := strings.Join(labels, ","); got != "gpu,macos" {
		t.Fatalf("poll labels = %q, want gpu,macos", got)
	}
}

func TestDaemonReportsWaitingGateCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	wantCP := &protocol.Checkpoint{
		FailedStep:   "approve-spec",
		HeadSHA:      "1111111111111111111111111111111111111111",
		BaseRef:      "origin/HEAD",
		BaseSHA:      "0000000000000000000000000000000000000000",
		ControlFiles: map[string]string{"spec.md": "# Spec\n"},
	}
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{
				State:       runner.StateWaiting,
				GateStep:    "approve-spec",
				GateDetails: "# Spec",
				Checkpoint:  wantCP,
				Stages: []protocol.StageResult{
					{Name: "spec", Kind: "step", State: string(runner.StateSucceeded)},
					{Name: "approve-spec", Kind: "gate", State: protocol.StageWaiting},
					{Name: "implement", Kind: "step", State: protocol.StageSkipped},
				},
			}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	got := plane.completion(fixtureRun)
	if got.State != string(runner.StateWaiting) || got.GateStep != "approve-spec" || got.GateDetails != "# Spec" {
		t.Fatalf("completion = %+v", got)
	}
	if got.Checkpoint == nil || got.Checkpoint.BaseSHA != wantCP.BaseSHA || got.Checkpoint.ControlFiles["spec.md"] != "# Spec\n" {
		t.Fatalf("completion.Checkpoint = %+v", got.Checkpoint)
	}
}

func TestDaemonReportsTriggerRequestsOnCompletion(t *testing.T) {
	plane := newFakeControlPlane(fixtureRun)
	server := httptest.NewServer(plane)
	t.Cleanup(server.Close)
	wantTriggers := []protocol.TriggerRequest{
		{Step: "start-tests", Preset: "gpu-tests"},
		{Step: "start-deploy", Preset: "deploy", Vars: map[string]string{"environment": "staging"}},
	}
	daemon := &Daemon{
		config: config.Runner{
			DataDirectory: t.TempDir(),
			Slots:         1,
		},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{
				State:    runner.StateSucceeded,
				Triggers: wantTriggers,
			}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	waitDone(t, plane)
	got := plane.completion(fixtureRun)
	if len(got.Triggers) != 2 || got.Triggers[0].Step != "start-tests" || got.Triggers[0].Preset != "gpu-tests" || got.Triggers[1].Step != "start-deploy" || got.Triggers[1].Preset != "deploy" || got.Triggers[1].Vars["environment"] != "staging" {
		t.Fatalf("completion.Triggers = %+v", got.Triggers)
	}
}

func TestDaemonDefaultsSeparateCompletionTimeoutFromDefaultTimeout(t *testing.T) {
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("runner-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon, err := NewDaemon(config.Runner{ControlPlane: "http://127.0.0.1:1", TokenFile: tokenFile}, nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if daemon.client.timeout != 15*time.Second {
		t.Fatalf("client default timeout = %v, want 15s", daemon.client.timeout)
	}
	if daemon.client.http.Timeout != 0 {
		t.Fatalf("http.Client.Timeout = %v, want 0 so per-request timeouts govern /complete", daemon.client.http.Timeout)
	}
	if daemon.completeTimeout < 90*time.Second {
		t.Fatalf("completeTimeout = %v, want >= 90s", daemon.completeTimeout)
	}
	if daemon.retryTimeout <= 0 || daemon.retryMaxBackoff <= daemon.retryInterval {
		t.Fatalf("retry config = (interval=%v maxBackoff=%v timeout=%v)", daemon.retryInterval, daemon.retryMaxBackoff, daemon.retryTimeout)
	}
}

func TestDaemonSlowCompletionSucceedsPastDefaultClientTimeout(t *testing.T) {
	const slowResponse = 100 * time.Millisecond
	completed := make(chan protocol.Completion, 1)
	shutdown := make(chan struct{})
	var polls atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/slow-default"):
			_, _ = io.Copy(io.Discard, r.Body)
			select {
			case <-time.After(slowResponse):
				w.WriteHeader(http.StatusNoContent)
			case <-r.Context().Done():
			case <-shutdown:
			}
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			if polls.Add(1) == 1 {
				_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: fixtureRun, Preset: "default"})
				return
			}
			w.WriteHeader(http.StatusNoContent)
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			select {
			case <-time.After(slowResponse):
				var completion protocol.Completion
				_ = json.NewDecoder(r.Body).Decode(&completion)
				w.WriteHeader(http.StatusNoContent)
				completed <- completion
			case <-r.Context().Done():
			case <-shutdown:
			}
		}
	}))
	t.Cleanup(func() {
		close(shutdown)
		server.Close()
	})

	client := NewClient(server.URL, "runner-token")
	client.timeout = 25 * time.Millisecond

	// Confirm normal client.Post enforces the shorter default timeout.
	if err := client.Post(t.Context(), "/slow-default", struct{}{}, nil); err == nil {
		t.Fatal("default client.Post succeeded past short timeout, want timeout error")
	}

	// Confirm /complete uses the dedicated completion timeout and succeeds.
	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: client,
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     5 * time.Millisecond,
		completeTimeout:   500 * time.Millisecond,
		retryTimeout:      2 * time.Second,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	select {
	case got := <-completed:
		if got.State != "succeeded" {
			t.Fatalf("completion state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("slow completion did not succeed")
	}
}

func TestDaemonGivesUpOnPersistentCompletion5xxStopsLeaseAndFreesSlot(t *testing.T) {
	secondRun := "run_0123456789abcdef01234568"
	var mu sync.Mutex
	queue := []string{fixtureRun, secondRun}
	var firstAttempts []time.Time
	heartbeats := map[string]int{}
	doneSecond := make(chan protocol.Completion, 1)

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			id := queue[0]
			queue = queue[1:]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default"})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			id := strings.Split(r.URL.Path, "/")[4]
			mu.Lock()
			heartbeats[id]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			id := strings.Split(r.URL.Path, "/")[4]
			if id == fixtureRun {
				mu.Lock()
				firstAttempts = append(firstAttempts, time.Now())
				mu.Unlock()
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			var completion protocol.Completion
			_ = json.NewDecoder(r.Body).Decode(&completion)
			w.WriteHeader(http.StatusNoContent)
			doneSecond <- completion
		}
	}))
	t.Cleanup(server.Close)

	log := &lockedBuffer{}
	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               log,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     10 * time.Millisecond,
		retryMaxBackoff:   80 * time.Millisecond,
		retryTimeout:      180 * time.Millisecond,
		completeTimeout:   50 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	// The single slot must abandon the persistently failing first run and
	// pick up and complete the second run.
	select {
	case got := <-doneSecond:
		if got.State != "succeeded" {
			t.Fatalf("second run state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner slot remained wedged on persistent 503 completion")
	}

	// Heartbeats for the abandoned first run must have stopped completely.
	mu.Lock()
	beatsAfterRelease := heartbeats[fixtureRun]
	attempts := append([]time.Time(nil), firstAttempts...)
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	beatsLater := heartbeats[fixtureRun]
	mu.Unlock()
	if beatsLater != beatsAfterRelease {
		t.Fatalf("lease kept renewing after giving up: %d then %d heartbeats", beatsAfterRelease, beatsLater)
	}

	// Must have retried more than once with backoff (not a tight 10ms loop of ~18+ attempts).
	if len(attempts) < 2 || len(attempts) > 10 {
		t.Fatalf("attempts = %d, want between 2 and 10 with exponential backoff", len(attempts))
	}
	if !strings.Contains(log.String(), "machinist: report run "+fixtureRun) {
		t.Fatalf("expected failure log for %s, got:\n%s", fixtureRun, log.String())
	}
	if _, err := os.Stat(daemon.runDirectory(fixtureRun)); !os.IsNotExist(err) {
		t.Fatalf("abandoned run directory was not cleaned up: %v", err)
	}
}

func TestDaemonGivesUpOnPersistentCompletionTimeoutStopsLeaseAndFreesSlot(t *testing.T) {
	secondRun := "run_0123456789abcdef01234568"
	var mu sync.Mutex
	queue := []string{fixtureRun, secondRun}
	var firstAttempts atomic.Int64
	heartbeats := map[string]int{}
	doneSecond := make(chan protocol.Completion, 1)
	shutdown := make(chan struct{})

	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/runners/poll"):
			mu.Lock()
			if len(queue) == 0 {
				mu.Unlock()
				w.WriteHeader(http.StatusNoContent)
				return
			}
			id := queue[0]
			queue = queue[1:]
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(runner.RunRequest{RunID: id, Preset: "default"})
		case strings.HasSuffix(r.URL.Path, "/heartbeat"):
			id := strings.Split(r.URL.Path, "/")[4]
			mu.Lock()
			heartbeats[id]++
			mu.Unlock()
			_ = json.NewEncoder(w).Encode(protocol.HeartbeatResponse{})
		case strings.HasSuffix(r.URL.Path, "/complete"):
			id := strings.Split(r.URL.Path, "/")[4]
			if id == fixtureRun {
				_, _ = io.Copy(io.Discard, r.Body)
				firstAttempts.Add(1)
				select {
				case <-r.Context().Done():
				case <-shutdown:
				}
				return
			}
			var completion protocol.Completion
			_ = json.NewDecoder(r.Body).Decode(&completion)
			w.WriteHeader(http.StatusNoContent)
			doneSecond <- completion
		}
	}))
	t.Cleanup(func() {
		close(shutdown)
		server.Close()
	})

	daemon := &Daemon{
		config: config.Runner{DataDirectory: t.TempDir(), Slots: 1},
		client: NewClient(server.URL, "runner-token"),
		executor: executorFunc(func(context.Context, runner.RunRequest) runner.RunResult {
			return runner.RunResult{State: runner.StateSucceeded}
		}),
		log:               io.Discard,
		pollInterval:      5 * time.Millisecond,
		heartbeatInterval: 5 * time.Millisecond,
		eventInterval:     5 * time.Millisecond,
		retryInterval:     10 * time.Millisecond,
		retryMaxBackoff:   40 * time.Millisecond,
		retryTimeout:      160 * time.Millisecond,
		completeTimeout:   35 * time.Millisecond,
	}
	ctx, cancel := context.WithCancel(t.Context())
	finished := make(chan struct{})
	go func() { _ = daemon.Run(ctx); close(finished) }()
	t.Cleanup(func() { cancel(); <-finished })

	select {
	case got := <-doneSecond:
		if got.State != "succeeded" {
			t.Fatalf("second run state = %q, want succeeded", got.State)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("runner slot remained wedged on persistent completion timeouts")
	}

	mu.Lock()
	beatsAfterRelease := heartbeats[fixtureRun]
	mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	mu.Lock()
	beatsLater := heartbeats[fixtureRun]
	mu.Unlock()
	if beatsLater != beatsAfterRelease {
		t.Fatalf("lease kept renewing after timeout budget exhausted: %d then %d heartbeats", beatsAfterRelease, beatsLater)
	}
	if got := firstAttempts.Load(); got < 2 {
		t.Fatalf("firstAttempts = %d, want >= 2 timed-out attempts before giving up", got)
	}
}

func TestRetryBoundsAndNonRetryableErrors(t *testing.T) {
	t.Run("stops at retryMaxAttempts", func(t *testing.T) {
		d := &Daemon{
			retryInterval:    time.Millisecond,
			retryMaxBackoff:  4 * time.Millisecond,
			retryMaxAttempts: 3,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			return &ResponseError{Status: http.StatusServiceUnavailable}
		})
		if err == nil || attempts != 3 {
			t.Fatalf("attempts = %d, err = %v; want 3 attempts with error", attempts, err)
		}
	})

	t.Run("does not retry permanent 4xx", func(t *testing.T) {
		d := &Daemon{
			retryInterval:   time.Millisecond,
			retryMaxBackoff: 4 * time.Millisecond,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			return &ResponseError{Status: http.StatusConflict}
		})
		if err == nil || attempts != 1 {
			t.Fatalf("attempts = %d, err = %v; want 1 attempt with error", attempts, err)
		}
	})

	t.Run("retries context.DeadlineExceeded until success", func(t *testing.T) {
		d := &Daemon{
			retryInterval:   time.Millisecond,
			retryMaxBackoff: 4 * time.Millisecond,
		}
		attempts := 0
		err := d.retry(t.Context(), time.Second, time.Second, func(context.Context) error {
			attempts++
			if attempts < 3 {
				return context.DeadlineExceeded
			}
			return nil
		})
		if err != nil || attempts != 3 {
			t.Fatalf("attempts = %d, err = %v; want 3 attempts with nil error", attempts, err)
		}
	})

	t.Run("jitteredBackoff stays within [backoff/2, backoff]", func(t *testing.T) {
		const base = 100 * time.Millisecond
		for range 100 {
			got := jitteredBackoff(base)
			if got < base/2 || got > base {
				t.Fatalf("jitteredBackoff(%v) = %v, out of [%v, %v]", base, got, base/2, base)
			}
		}
	})
}
