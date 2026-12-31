package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/maintenance"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestFleetMaintenanceStopsStewardMutationAfterStartingCheck(t *testing.T) {
	for _, tt := range []struct {
		name       string
		bucket     string
		mergeState string
		merges     int
		updates    int
		repairs    int
	}{
		{name: "merge", bucket: "pass", mergeState: "CLEAN", merges: 1},
		{name: "update", bucket: "pass", mergeState: "BEHIND", updates: 1},
		{name: "repair", bucket: "fail", mergeState: "CLEAN", repairs: 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, pull, ticket := handedOver(t, true, &protocol.Ship{Verdict: ship.Accepted, Head: "sha1", Base: "main"})
			e.StewardRetries = 2
			marker := filepath.Join(t.TempDir(), "maintenance")
			fence, err := maintenance.New(marker)
			if err != nil {
				t.Fatal(err)
			}
			ctx := maintenance.WithFence(t.Context(), fence)
			pull.pr.MergeStateStatus = tt.mergeState
			pull.checks = []ship.Check{{Name: "test", Bucket: tt.bucket}}
			pull.onChecks = func() {
				if err := os.WriteFile(marker, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.CheckPRs(ctx); err != nil {
				t.Fatal(err)
			}
			pull.onChecks = nil
			check := func(merges, updates, repairs int) {
				t.Helper()
				got := ticketOf(t, e, ticket.ID)
				if len(pull.merged) != merges || pull.updated != updates || got.StewardRetries != repairs {
					t.Fatalf("actions = %v merges, %d updates, %d repairs; want %d, %d, %d", pull.merged, pull.updated, got.StewardRetries, merges, updates, repairs)
				}
			}
			check(0, 0, 0)
			if got := ticketOf(t, e, ticket.ID); got.State != tickets.StatePRReady || got.Shipping == "" {
				t.Fatalf("fence lost the watch: %+v", got)
			}
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}
			if err := e.CheckPRs(ctx); err != nil {
				t.Fatal(err)
			}
			check(tt.merges, tt.updates, tt.repairs)
		})
	}
}

func TestFleetMaintenancePreservesReviewedHeadAfterBranchUpdate(t *testing.T) {
	for _, tt := range []struct {
		name       string
		mergeState string
		bucket     string
	}{
		{name: "merge", mergeState: "CLEAN", bucket: "pass"},
		{name: "update", mergeState: "BEHIND", bucket: "pass"},
		{name: "repair", mergeState: "CLEAN", bucket: "fail"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			e, pull, ticket := handedOver(t, true, &protocol.Ship{Verdict: ship.Accepted, Head: "sha1", Base: "main"})
			e.StewardRetries = 2
			pull.pr.MergeStateStatus = "BEHIND"
			pull.checks = []ship.Check{{Name: "test", Bucket: "pass"}}
			checkPRs(t, e)
			if pull.updated != 1 {
				t.Fatalf("expected a branch update, got %d", pull.updated)
			}

			marker := filepath.Join(t.TempDir(), "maintenance")
			fence, err := maintenance.New(marker)
			if err != nil {
				t.Fatal(err)
			}
			ctx := maintenance.WithFence(t.Context(), fence)
			pull.pr.HeadRefOid, pull.baseUpdate = "sha2", true
			pull.pr.MergeStateStatus = tt.mergeState
			pull.checks[0].Bucket = tt.bucket
			pull.onChecks = func() {
				if err := os.WriteFile(marker, nil, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			if err := e.CheckPRs(ctx); err != nil {
				t.Fatal(err)
			}
			pull.onChecks = nil
			if err := os.Remove(marker); err != nil {
				t.Fatal(err)
			}

			// This push is not Machinist's branch update and has not been
			// reviewed. It must not merge, update again, or trigger repair.
			pull.pr.HeadRefOid, pull.baseUpdate = "sha3", false
			if err := e.CheckPRs(ctx); err != nil {
				t.Fatal(err)
			}
			got := ticketOf(t, e, ticket.ID)
			if len(pull.merged) != 0 || pull.updated != 1 || got.StewardRetries != 0 || got.PRState != tickets.PROpen || got.Shipping != "" {
				t.Fatalf("unreviewed head: merged=%v updates=%d ticket=%+v", pull.merged, pull.updated, got)
			}
		})
	}
}

func TestFleetMaintenancePreservesQueuedScorer(t *testing.T) {
	e := New(Options{
		Store:      openStore(t),
		Factory:    scorerFactoryWithRate(t, 100, "codex", "gpt-5-codex", "Compare request and diff."),
		RunTimeout: time.Hour,
		Handle:     "machinist-bot",
		Commit: func(context.Context, string, string) (ghclient.Commit, error) {
			return validCommit(testMergeSHA, testParentSHA), nil
		},
	})
	runMergedParentJob(t, e, "fenced-scorer", "default", "Add feature X.", testMergeSHA)
	marker := filepath.Join(t.TempDir(), "maintenance")
	fence, err := maintenance.New(marker)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(marker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := maintenance.WithFence(t.Context(), fence)
	harnesses := []string{protocol.StepsHarness, "codex"}
	if req, err := e.Assign(ctx, "runner-codex", harnesses, nil, true); err != nil || req != nil {
		t.Fatalf("fenced scorer assign = (%+v, %v)", req, err)
	}
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if req, err := e.Assign(ctx, "runner-codex", harnesses, nil, true); err != nil || req == nil || req.Repository != "" {
		t.Fatalf("resumed scorer assign = (%+v, %v)", req, err)
	}
}
