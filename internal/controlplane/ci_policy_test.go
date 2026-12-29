package controlplane

import (
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

const (
	fleetHead      = "1111111111111111111111111111111111111111"
	fleetOtherHead = "2222222222222222222222222222222222222222"
	fleetName      = "Machinist / CI"
	fleetPolicy    = `{"owner/repo":{"app_id":123,"check_name":"Machinist / CI"}}`
)

const fleetGH = `#!/bin/sh
set -eu
cd "$FLEET_TEST_GH_DIR"
case "$1 $2" in
  "pr list") printf '[{"number":42,"state":"OPEN"}]\n';;
  "pr view")
    if [ "$7" = mergeCommit ]; then
      printf '{"mergeCommit":{"oid":"landed-sha"}}\n'
    else
      printf '{"number":42,"url":"https://github.com/owner/repo/pull/42","state":"OPEN","mergeStateStatus":"CLEAN","headRefOid":"%s"}\n' "$(cat head)"
    fi;;
  "pr checks") cat checks;;
  "api --paginate")
    case "$3:$4" in
      --slurp:repos/owner/repo/commits/*/check-runs\?app_id=123\&filter=all\&per_page=100)
        if [ -f error ]; then cat error >&2; exit 1; fi
        ref=${4#repos/owner/repo/commits/}
        ref=${ref%%/*}
        cat "runs-$ref"
        if [ -f next-head ]; then mv next-head head; fi;;
      *) echo "unexpected matching check runs command" >&2; exit 1;;
    esac;;
  "api --method") printf '{"allow_squash_merge":true}\n';;
  "pr merge")
    printf '%s\n' "$*" >> merges
    [ "$8" = --match-head-commit ] && [ "$9" = "$(cat head)" ];;
  *) echo "unexpected fake gh command: $*" >&2; exit 1;;
esac
`

type fleetFixture struct {
	t      *testing.T
	dir    string
	server *Server
}

func newFleetFixture(t *testing.T) fleetFixture {
	t.Helper()
	f := fleetFixture{t: t, dir: t.TempDir()}
	f.write("gh", fleetGH)
	if err := os.Chmod(filepath.Join(f.dir, "gh"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", f.dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FLEET_TEST_GH_DIR", f.dir)
	t.Setenv("GH_TOKEN", "")
	t.Setenv("GITHUB_TOKEN", "")
	f.write("head", fleetHead)
	f.write("checks", `[{"name":"test","bucket":"pass"}]`)
	f.write("policy.json", fleetPolicy)
	f.runs(fleetHead)
	cfg := testConfig()
	cfg.GitHub.CIPolicyFile = filepath.Join(f.dir, "policy.json")
	server, err := New(cfg, openTestStore(t), testFactory(), "test", io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	f.server = server
	return f
}

func (f fleetFixture) write(name, contents string) {
	f.t.Helper()
	path := filepath.Join(f.dir, name)
	if err := os.WriteFile(path+".new", []byte(contents), 0o600); err != nil {
		f.t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		f.t.Fatal(err)
	}
}

type fleetRun map[string]any

func completedFleetRun(id int, sha, conclusion string) fleetRun {
	return fleetRun{
		"id": id, "name": fleetName, "external_id": "fleet:v1:owner/repo:42:" + sha,
		"head_sha": sha, "status": "completed", "conclusion": conclusion,
		"app": map[string]int{"id": 123}, "details_url": "https://ci.example.test/check",
	}
}

func (f fleetFixture) runs(sha string, runs ...fleetRun) {
	f.t.Helper()
	pages := []map[string]any{}
	if len(runs) == 0 {
		pages = append(pages, map[string]any{"total_count": 0, "check_runs": []fleetRun{}})
	}
	for _, check := range runs {
		pages = append(pages, map[string]any{"total_count": len(runs), "check_runs": []fleetRun{check}})
	}
	body, err := json.Marshal(pages)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write("runs-"+sha, string(body))
}

func (f fleetFixture) merges() string {
	f.t.Helper()
	body, err := os.ReadFile(filepath.Join(f.dir, "merges"))
	if err != nil && !os.IsNotExist(err) {
		f.t.Fatal(err)
	}
	return string(body)
}

func ageFleetWatch() (ship.Watch, time.Time) {
	now := time.Now()
	return ship.Watch{Head: fleetHead, Since: now.Add(-151 * time.Second)}, now
}

func TestFleetLookOnceHoldsWithoutCurrentEvidence(t *testing.T) {
	forged := completedFleetRun(8, fleetHead, "success")
	forged["app"] = map[string]int{"id": 321}
	wrongSHA := completedFleetRun(8, fleetOtherHead, "success")
	wrongIdentity := completedFleetRun(8, fleetHead, "success")
	wrongIdentity["external_id"] = "fleet:v1:owner/repo:41:" + fleetHead
	wrongName := completedFleetRun(8, fleetHead, "success")
	wrongName["name"] = "another check"
	queued := completedFleetRun(9, fleetHead, "")
	queued["status"] = "queued"
	incomplete := completedFleetRun(8, fleetHead, "success")
	delete(incomplete, "status")
	green := completedFleetRun(8, fleetHead, "success")
	incompleteRetry := completedFleetRun(9, fleetHead, "success")
	delete(incompleteRetry, "external_id")
	for _, tc := range []struct {
		name string
		runs []fleetRun
	}{
		{name: "absent after grace"},
		{name: "forged App", runs: []fleetRun{forged}},
		{name: "wrong SHA", runs: []fleetRun{wrongSHA}},
		{name: "wrong PR identity", runs: []fleetRun{wrongIdentity}},
		{name: "wrong check name", runs: []fleetRun{wrongName}},
		{name: "pending retry on same SHA", runs: []fleetRun{green, queued}},
		{name: "pending retry returned before stale success", runs: []fleetRun{queued, green}},
		{name: "cancelled", runs: []fleetRun{completedFleetRun(8, fleetHead, "cancelled")}},
		{name: "infra action required", runs: []fleetRun{completedFleetRun(8, fleetHead, "action_required")}},
		{name: "infra timed out", runs: []fleetRun{completedFleetRun(8, fleetHead, "timed_out")}},
		{name: "incomplete", runs: []fleetRun{incomplete}},
		{name: "incomplete retry shadows stale success", runs: []fleetRun{green, incompleteRetry}},
		{name: "ambiguous duplicate", runs: []fleetRun{green, completedFleetRun(8, fleetHead, "failure")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleetFixture(t)
			f.write("checks", `[{"name":"native CI","bucket":"cancel"},{"name":"Machinist / CI","bucket":"pass"}]`)
			f.runs(fleetHead, tc.runs...)
			watch, now := ageFleetWatch()
			got, err := ship.LookOnce(t.Context(), f.server.engine.PullRequests("owner/repo", 42), watch, now)
			if err != nil || got.Outcome != ship.Waiting || got.Steward != nil || f.merges() != "" {
				t.Fatalf("look = %+v, err = %v, merge = %q", got, err, f.merges())
			}
		})
	}
}

func TestFleetLookOnceStillRequiresIndependentChecksAndReview(t *testing.T) {
	f := newFleetFixture(t)
	f.runs(fleetHead, completedFleetRun(8, fleetHead, "success"))
	watch, now := ageFleetWatch()
	pull := f.server.engine.PullRequests("owner/repo", 42)
	for _, status := range []string{"fail", "cancel", "pending"} {
		f.write("checks", `[{"name":"independent check","bucket":"`+status+`"}]`)
		got, err := ship.LookOnce(t.Context(), pull, watch, now)
		if err != nil || got.Outcome != ship.Waiting || got.Steward != nil || f.merges() != "" {
			t.Fatalf("independent %s: look = %+v, err = %v, merge = %q", status, got, err, f.merges())
		}
	}
	f.write("checks", `[{"name":"independent check","bucket":"pass"}]`)
	watch.Hold = "needs review"
	got, err := ship.LookOnce(t.Context(), pull, watch, now)
	if err != nil || got.Outcome != ship.LeftOpen || got.Steward != nil || f.merges() != "" {
		t.Fatalf("review hold: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
}

func TestFleetLookOnceHoldsOnIndependentCheckWithAggregateName(t *testing.T) {
	f := newFleetFixture(t)
	f.runs(fleetHead, completedFleetRun(8, fleetHead, "success"))
	watch, now := ageFleetWatch()
	pull := f.server.engine.PullRequests("owner/repo", 42)
	for _, candidate := range []struct {
		bucket string
		link   string
	}{
		{bucket: "fail", link: "https://independent.example.test/check"},
		{bucket: "pending", link: "https://independent.example.test/check"},
		{bucket: "fail", link: "https://ci.example.test/check"}, // A link is not proof of App identity.
	} {
		f.write("checks", `[{"name":"Machinist / CI","bucket":"pass","link":"https://ci.example.test/check"},`+
			`{"name":"Machinist / CI","bucket":"`+candidate.bucket+`","link":"`+candidate.link+`"}]`)
		got, err := ship.LookOnce(t.Context(), pull, watch, now)
		if err != nil || got.Outcome != ship.Waiting || got.Steward != nil || f.merges() != "" {
			t.Fatalf("same-name %s: look = %+v, err = %v, merge = %q", candidate.bucket, got, err, f.merges())
		}
	}
	f.write("checks", `[{"name":"Machinist / CI","bucket":"pass"},{"name":"Machinist / CI","bucket":"pass"}]`)
	got, err := ship.LookOnce(t.Context(), pull, watch, now)
	if err != nil || got.Outcome != ship.Merged || !strings.Contains(f.merges(), fleetHead) {
		t.Fatalf("all passing: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
}

func TestFleetLookOncePolicyChangesAndReadErrors(t *testing.T) {
	f := newFleetFixture(t)
	watch, now := ageFleetWatch()
	pull := f.server.engine.PullRequests("owner/repo", 42)
	for _, bad := range []string{
		`null`, `{"owner/repo":{"app_id":123}}`, fleetPolicy + `{}`,
		`{"owner/Wrong":{"app_id":1,"check_name":"other"}}`,
		`{"owner/repo":{"app_id":1,"app_id":123,"check_name":"Machinist / CI"}}`,
		`{"owner/repo":{"app_id":123,"check_name":"Machinist / CI"},"owner/repo":{"app_id":2,"check_name":"other"}}`,
	} {
		f.write("policy.json", bad)
		got, err := ship.LookOnce(t.Context(), pull, watch, now)
		if err == nil || !strings.Contains(err.Error(), "github.ci_policy_file") || got.Outcome != ship.Waiting || f.merges() != "" {
			t.Fatalf("invalid policy %s: look = %+v, err = %v, merge = %q", bad, got, err, f.merges())
		}
	}
	if err := os.Remove(filepath.Join(f.dir, "policy.json")); err != nil {
		t.Fatal(err)
	}
	if got, err := ship.LookOnce(t.Context(), pull, watch, now); err == nil || got.Outcome != ship.Waiting || f.merges() != "" {
		t.Fatalf("missing policy: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
	f.write("policy.json", fleetPolicy)
	f.write("error", "gh: Forbidden (HTTP 403)")
	got, err := ship.LookOnce(t.Context(), pull, watch, now)
	if err != nil || got.Outcome != ship.LeftOpen || !strings.Contains(got.Message, "denied access") || got.Steward != nil || f.merges() != "" {
		t.Fatalf("access denied: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
	f.write("error", "gh: API rate limit exceeded (HTTP 429)")
	got, err = ship.LookOnce(t.Context(), pull, watch, now)
	if err == nil || got.Outcome != ship.Waiting || got.Steward != nil || f.merges() != "" {
		t.Fatalf("rate limit: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
	// A valid file that deliberately does not list the repository uses the
	// existing Steward path; do not even read managed check runs.
	f.write("policy.json", "{}")
	f.write("checks", `[{"name":"native CI","bucket":"cancel"}]`)
	got, err = ship.LookOnce(t.Context(), pull, watch, now)
	if err != nil || got.Outcome != ship.CheckFailed || got.Steward == nil || got.Steward.Check != "native CI" {
		t.Fatalf("unenrolled: look = %+v, err = %v", got, err)
	}
}

func TestFleetLookOnceHeadChangesDuringChecks(t *testing.T) {
	f := newFleetFixture(t)
	f.runs(fleetHead, completedFleetRun(8, fleetHead, "failure"))
	f.runs(fleetOtherHead, completedFleetRun(9, fleetOtherHead, "success"))
	f.write("next-head", fleetOtherHead)
	watch, now := ageFleetWatch()
	pull := f.server.engine.PullRequests("owner/repo", 42)
	got, err := ship.LookOnce(t.Context(), pull, watch, now)
	if err != nil || got.Outcome != ship.Waiting || got.Steward != nil || f.merges() != "" {
		t.Fatalf("changed head: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
	got, err = ship.LookOnce(t.Context(), pull, got.Watch, now)
	if err != nil || got.Outcome != ship.LeftOpen || !strings.Contains(got.Message, "after the review") || f.merges() != "" {
		t.Fatalf("SHA guard: look = %+v, err = %v, merge = %q", got, err, f.merges())
	}
	f.write("head", fleetHead)
	f.write("next-head", fleetOtherHead)
	checks, err := f.server.client.ManagedChecks(t.Context(), "owner/repo", 42, 123, fleetName)
	if err != nil || len(checks) != 2 || checks[1].Name != fleetName || checks[1].Bucket != "pass" {
		t.Fatalf("unpinned API should retry on the new head: checks = %+v, err = %v", checks, err)
	}
}

func TestFleetCheckPRsGuardsMergeAndQueuesOnlyCodeFailure(t *testing.T) {
	for _, tc := range []struct {
		name       string
		conclusion string
		wantState  string
		wantRetry  int
		wantMerge  bool
	}{
		{name: "missing", wantState: tickets.StatePRReady},
		{name: "cancelled", conclusion: "cancelled", wantState: tickets.StatePRReady},
		{name: "code failure", conclusion: "failure", wantState: tickets.StateWorking, wantRetry: 1},
		{name: "success", conclusion: "success", wantState: tickets.StateDone, wantMerge: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFleetFixture(t)
			if tc.conclusion != "" {
				f.runs(fleetHead, completedFleetRun(8, fleetHead, tc.conclusion))
			}
			if !tc.wantMerge {
				f.write("checks", `[{"name":"native member","bucket":"cancel"}]`)
			}
			ctx := t.Context()
			store := f.server.store
			job, _, err := store.CreateTicket(ctx, tickets.NewTicket{Source: "api", Repo: "owner/repo", Title: "Ship", Body: "Ship", Agent: "default", CreatedBy: "alice", SourceKey: "fleet"})
			if err != nil {
				t.Fatal(err)
			}
			watch, _ := ageFleetWatch()
			body, err := json.Marshal(watch)
			if err != nil {
				t.Fatal(err)
			}
			if _, applied, err := store.Apply(ctx, job.ID, job.State, tickets.Transition{State: tickets.StatePRReady, PRNumber: 42, Shipping: string(body)}); err != nil || !applied {
				t.Fatalf("open watch: applied = %t, err = %v", applied, err)
			}
			for range 2 {
				if err := f.server.engine.CheckPRs(ctx); err != nil {
					t.Fatal(err)
				}
			}
			got, err := store.Ticket(ctx, job.ID)
			if err != nil || got.State != tc.wantState || got.StewardRetries != tc.wantRetry {
				t.Fatalf("job = %+v, err = %v; want state %s, retries %d", got, err, tc.wantState, tc.wantRetry)
			}
			merges := f.merges()
			if tc.wantMerge {
				if strings.Count(merges, "\n") != 1 || !strings.Contains(merges, "--match-head-commit "+fleetHead) || got.PRState != tickets.PRMerged {
					t.Fatalf("guarded merge = %q, PR state = %s", merges, got.PRState)
				}
			} else if merges != "" {
				t.Fatalf("unexpected merge = %q", merges)
			}
		})
	}
}
