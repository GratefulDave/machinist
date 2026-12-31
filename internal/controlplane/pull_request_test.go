package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/fakegh"
	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/ship"
	"github.com/owainlewis/machinist/internal/tickets"
)

// These tests look at a pull request through the control plane's own GitHub
// adapter, so what merges here is what merges in production.

var (
	reviewedSHA = strings.Repeat("a", 40)
	mainSHA     = strings.Repeat("b", 40)
	headSHA     = strings.Repeat("c", 40)
	middleSHA   = strings.Repeat("d", 40)
	olderMain   = strings.Repeat("e", 40)
)

type watchedPull struct {
	t      *testing.T
	github *fakegh.GitHub
	pull   pullRequest
	now    time.Time
	watch  ship.Watch
}

func watchPull(t *testing.T) *watchedPull {
	t.Helper()
	github := fakegh.Install(t, "bot")
	github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
	now := time.Now()
	w := &watchedPull{t: t, github: github, now: now, pull: pullRequest{client: ghclient.New(), repository: "owner/repo", number: 7}}
	w.watch = ship.NewWatch(true, protocol.Ship{WithoutReview: true, Head: reviewedSHA, Base: "main"}, now.Add(-2*ship.StartGrace))
	return w
}

func view(head string, change ...any) map[string]any {
	view := map[string]any{"number": 7, "url": "https://github.com/owner/repo/pull/7", "state": "OPEN", "mergeStateStatus": "CLEAN", "headRefOid": head, "baseRefName": "main"}
	for i := 0; i < len(change); i += 2 {
		view[change[i].(string)] = change[i+1]
	}
	return view
}

func (w *watchedPull) look() ship.Look {
	w.t.Helper()
	got, err := ship.LookOnce(w.t.Context(), w.pull, w.watch, w.now)
	if err != nil {
		w.t.Fatal(err)
	}
	w.watch = got.Watch
	return got
}

func (w *watchedPull) want(outcome, message string) {
	w.t.Helper()
	got := w.look()
	merged := len(w.github.Merged()) == 1
	if got.Outcome != outcome || !strings.Contains(got.Message, message) || merged != (outcome == ship.Merged) {
		w.t.Fatalf("look = %+v, merged %v; want %s with %q", got, merged, outcome, message)
	}
}

const patch = "@@ -1,2 +1,3 @@ func a()\n top\n+mine\n bottom"

// mergeMain makes commit a merge of onto and main.
func (w *watchedPull) mergeMain(commit, onto, main string) {
	w.github.SetCommit(commit, map[string]any{"sha": commit, "parents": []map[string]string{{"sha": onto}, {"sha": main}}})
	w.github.SetCompare("main", main, map[string]any{"status": "behind"})
}

func (w *watchedPull) change(head, file, patch string) {
	w.github.SetCompare(mainSHA, head, map[string]any{"status": "ahead", "files": []map[string]any{{"filename": file, "status": "modified", "patch": patch}}})
}

func TestOnlyTheReviewedChangeMerges(t *testing.T) {
	moved := "@@ -40,2 +41,3 @@ func a()\n top\n+mine\n bottom"
	elsewhere := "@@ -90,2 +91,3 @@ func b()\n other\n+mine\n place"
	const pushed = "commits pushed after the review"
	for _, tc := range []struct {
		name string
		set  func(*watchedPull)
		want string // "" merges
	}{
		{"base merged in", func(w *watchedPull) { w.mergeMain(headSHA, reviewedSHA, mainSHA); w.change(headSHA, "a.go", moved) }, ""},
		{"base merged in twice", func(w *watchedPull) {
			w.mergeMain(headSHA, middleSHA, mainSHA)
			w.mergeMain(middleSHA, reviewedSHA, olderMain)
			w.change(headSHA, "a.go", moved)
		}, ""},
		{"plain commit", func(w *watchedPull) {
			w.github.SetCommit(headSHA, map[string]any{"sha": headSHA, "parents": []map[string]string{{"sha": reviewedSHA}}})
		}, pushed},
		{"base merged into an unreviewed commit", func(w *watchedPull) {
			w.mergeMain(headSHA, middleSHA, mainSHA)
			w.github.SetCommit(middleSHA, map[string]any{"sha": middleSHA, "parents": []map[string]string{{"sha": reviewedSHA}}})
			w.change(headSHA, "a.go", moved)
		}, pushed},
		{"another branch merged in", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.github.SetCompare("main", mainSHA, map[string]any{"status": "diverged"})
			w.change(headSHA, "a.go", moved)
		}, "not on the base branch"},
		{"merge that adds a line", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(headSHA, "a.go", moved+"\n+extra")
		}, "altered the pull request's change to a.go"},
		{"merge that moves a line", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(headSHA, "a.go", elsewhere)
		}, "altered the pull request's change to a.go"},
		{"merge that touches another file", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(headSHA, "b.go", patch)
		}, "altered the pull request's change to"},
		{"changelog conflict resolved", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(reviewedSHA, "CHANGELOG.md", patch)
			w.change(headSHA, "CHANGELOG.md", elsewhere)
		}, ""},
		{"changelog entries under one shared heading", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(reviewedSHA, "CHANGELOG.md", "@@ -1,2 +1,5 @@\n # Changelog\n+\n+### Fixed\n+- mine\n+- mine too")
			w.change(headSHA, "CHANGELOG.md", "@@ -3,2 +3,4 @@\n ### Fixed\n+- mine\n+- mine too\n - theirs")
		}, ""},
		{"changelog entry of the base removed", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(reviewedSHA, "CHANGELOG.md", patch)
			w.change(headSHA, "CHANGELOG.md", patch+"\n-- theirs")
		}, "altered the pull request's change to CHANGELOG.md"},
		{"changelog resolved along with code", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			files := func(code string) map[string]any {
				return map[string]any{"status": "ahead", "files": []map[string]any{
					{"filename": "CHANGELOG.md", "status": "modified", "patch": patch}, {"filename": "a.go", "status": "modified", "patch": code},
				}}
			}
			w.github.SetCompare(mainSHA, reviewedSHA, files(patch))
			w.github.SetCompare(mainSHA, headSHA, files(moved+"\n+extra"))
		}, "altered the pull request's change to a.go"},
		{"changelog entry changed", func(w *watchedPull) {
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			w.change(reviewedSHA, "CHANGELOG.md", patch)
			w.change(headSHA, "CHANGELOG.md", elsewhere+"\n+- #12 extra")
		}, "altered the pull request's change to CHANGELOG.md"},
	} {
		// The same rule holds for a head someone else pushed and for the one that
		// follows the control plane's own branch update.
		for _, oldHead := range []string{"", reviewedSHA} {
			t.Run(fmt.Sprintf("%s/own update %v", tc.name, oldHead != ""), func(t *testing.T) {
				w := watchPull(t)
				w.watch.OldHead = oldHead
				w.change(reviewedSHA, "a.go", patch)
				tc.set(w)
				w.github.SetView(7, view(headSHA))
				if tc.want == "" {
					w.want(ship.Merged, "")
				} else {
					w.want(ship.LeftOpen, tc.want)
				}
			})
		}
	}
}

// The queue resolves a conflict in CHANGELOG.md itself, so an agent gets the
// job only when that has not happened in time.
func TestAChangelogConflictWaitsForTheQueueBeforeAnAgent(t *testing.T) {
	files := func(names ...string) map[string]any {
		files := []map[string]any{}
		for _, name := range names {
			files = append(files, map[string]any{"filename": name, "status": "modified", "patch": patch})
		}
		return map[string]any{"status": "diverged", "files": files}
	}
	conflict := func(t *testing.T, theirs string) *watchedPull {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA, "isDraft", true, "mergeStateStatus", "DIRTY"))
		w.github.SetCompare("main", reviewedSHA, files("CHANGELOG.md", "a.go"))
		w.github.SetCompare(reviewedSHA, "main", files(theirs, "b.go"))
		return w
	}
	t.Run("not resolved", func(t *testing.T) {
		w := conflict(t, "CHANGELOG.md")
		w.want(ship.Waiting, "")
		w.now = w.now.Add(ship.ChangelogGrace - time.Second)
		w.want(ship.Waiting, "")
		w.now = w.now.Add(time.Second)
		if got := w.look(); got.Steward == nil || got.Steward.Reason != ship.StewardMergeConflict {
			t.Fatalf("look = %+v", got)
		}
	})
	t.Run("resolved, then in conflict again", func(t *testing.T) {
		w := conflict(t, "CHANGELOG.md")
		w.want(ship.Waiting, "")
		w.now = w.now.Add(ship.ChangelogGrace)
		w.mergeMain(headSHA, reviewedSHA, mainSHA)
		w.change(reviewedSHA, "CHANGELOG.md", patch)
		w.change(headSHA, "CHANGELOG.md", patch)
		w.github.SetCompare("main", headSHA, files("CHANGELOG.md"))
		w.github.SetCompare(headSHA, "main", files("CHANGELOG.md"))
		w.github.SetView(7, view(headSHA, "isDraft", true, "mergeStateStatus", "DIRTY"))
		w.want(ship.Waiting, "")
		w.github.SetView(7, view(headSHA))
		w.want(ship.Merged, "")
	})
	t.Run("conflict elsewhere", func(t *testing.T) {
		w := conflict(t, "a.go")
		if got := w.look(); got.Steward == nil {
			t.Fatalf("look = %+v", got)
		}
	})
}

func workflowRun(status, conclusion string) map[string]any {
	return map[string]any{"name": "CI", "workflow_id": 1, "event": "pull_request", "status": status, "conclusion": conclusion, "html_url": "https://ci/run"}
}

func TestOnlyASuccessfulWorkflowRunCountsAsPassed(t *testing.T) {
	for conclusion, want := range map[string]string{
		"success": ship.Merged, "skipped": ship.Merged, "neutral": ship.Merged,
		"action_required": ship.Waiting,
		"startup_failure": ship.CheckFailed, "failure": ship.CheckFailed, "timed_out": ship.CheckFailed, "stale": ship.CheckFailed, "cancelled": ship.CheckFailed,
	} {
		t.Run(conclusion, func(t *testing.T) {
			w := watchPull(t)
			w.github.SetView(7, view(reviewedSHA))
			w.github.SetRuns(workflowRun("completed", conclusion), workflowRun("completed", "failure"))
			w.want(want, "")
		})
	}
}

func TestAWorkflowRunWaitingForApprovalSaysSoOnce(t *testing.T) {
	for _, run := range []map[string]any{workflowRun("waiting", ""), workflowRun("completed", "action_required")} {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetRuns(run)
		w.want(ship.Waiting, "approve the workflow run \"CI\": https://ci/run")
		if got := w.look(); got.Outcome != ship.Waiting || got.Message != "" {
			t.Fatalf("second look = %+v", got)
		}
	}
}

func TestAPullRequestWithCINeedsAPassOnItsFinalHead(t *testing.T) {
	skipped := []map[string]string{{"name": "test", "bucket": "skipping"}}
	t.Run("skipped only", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetChecks(skipped)
		w.want(ship.LeftOpen, "no check passed")
	})
	t.Run("checks seen on the draft, none after", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA, "isDraft", true))
		w.github.SetChecks(skipped)
		w.want(ship.Waiting, "")
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetNoChecks()
		w.want(ship.LeftOpen, "no check passed")
	})
	t.Run("runs on the old head, none on the new", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(headSHA))
		w.mergeMain(headSHA, reviewedSHA, mainSHA)
		w.change(reviewedSHA, "a.go", patch)
		w.change(headSHA, "a.go", patch)
		w.github.SetRuns(workflowRun("completed", "success"))
		w.github.SetNoChecks()
		w.want(ship.Waiting, "")
		w.now = w.now.Add(ship.StartGrace)
		w.want(ship.LeftOpen, "no check passed")
	})
	t.Run("repository without CI", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetNoChecks()
		w.want(ship.Merged, "")
	})
}

func TestAChangedBaseOrARequestForChangesStopsTheMerge(t *testing.T) {
	review := func(login, state string) map[string]any {
		return map[string]any{"author": map[string]string{"login": login}, "state": state}
	}
	asked, comment, approved := review("ann", "CHANGES_REQUESTED"), review("ann", "COMMENTED"), review("ann", "APPROVED")
	for _, tc := range []struct {
		name   string
		change []any
		want   string // "" merges
	}{
		{"base changed", []any{"baseRefName", "release"}, "its base branch changed from \"main\" to \"release\""},
		{"changes requested", []any{"reviewDecision", "CHANGES_REQUESTED"}, "a reviewer asked for changes"},
		{"changes requested where no review is required", []any{"reviews", []any{asked, comment, review("bob", "APPROVED")}}, "a reviewer asked for changes"},
		{"changes requested, then approved", []any{"reviews", []any{asked, approved}}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Before the look, and between the look and the merge.
			for _, views := range [][]map[string]any{{view(reviewedSHA, tc.change...)}, {view(reviewedSHA), view(reviewedSHA, tc.change...)}} {
				w := watchPull(t)
				w.github.SetView(7, views[0], views[1:]...)
				if tc.want == "" {
					w.want(ship.Merged, "")
				} else {
					w.want(ship.LeftOpen, tc.want)
				}
			}
		})
	}
}

const sourceIssue = 12

func TestTheHoldLabelKeepsAPullRequestOpenUntilItIsRemoved(t *testing.T) {
	const onPull = "On hold: the pull request has the label \"hold\". https://github.com/owner/repo/pull/7"
	for _, tc := range []struct {
		name string
		set  func(*fakegh.GitHub)
		want string
	}{
		{"on the pull request", func(g *fakegh.GitHub) { g.SetLabels(7, "machinist", "Hold") }, onPull},
		{"on the source issue", func(g *fakegh.GitHub) { g.SetLabels(sourceIssue, "machinist", "hold") }, "issue owner/repo#12 has the label \"hold\""},
		{"labels missing from the answer", func(g *fakegh.GitHub) { g.SetIssue(7, "A PR", "text") }, "the labels of the pull request could not be read"},
		{"source issue not readable", func(g *fakegh.GitHub) { g.RemoveIssue(sourceIssue) }, "the labels of issue owner/repo#12 could not be read"},
	} {
		for _, state := range []string{"CLEAN", "BEHIND"} {
			t.Run(tc.name+"/"+state, func(t *testing.T) {
				w := watchPull(t)
				w.pull.source = "https://github.com/owner/repo/issues/12"
				w.github.SetView(7, view(reviewedSHA, "mergeStateStatus", state))
				tc.set(w.github)
				w.want(ship.Waiting, tc.want)
				// More looks than the branch updates a watch allows.
				for range 5 {
					if got := w.look(); got.Outcome != ship.Waiting || got.Message != "" {
						t.Fatalf("later look = %+v", got)
					}
				}
				if w.watch.Updates != 0 || len(w.github.Merged()) != 0 {
					t.Fatalf("updates = %d, merged = %v", w.watch.Updates, w.github.Merged())
				}
				w.github.SetLabels(7, "machinist")
				w.github.SetLabels(sourceIssue)
				w.github.SetView(7, view(reviewedSHA))
				w.want(ship.Merged, "")
			})
		}
	}
}

func TestAJobsSourceIssueIsReadBeforeItsPullRequestMerges(t *testing.T) {
	f := newFixture(t)
	f.github.SetBranchPR("machinist/t_1", 7, "OPEN", false)
	f.github.SetView(7, view(reviewedSHA))
	f.github.SetLabels(sourceIssue, "hold")
	pull := f.server.engine.PullRequests(tickets.Ticket{Repo: "owner/repo", SourceURL: tickets.GitHubIssueURL("owner/repo", sourceIssue)}, 7)
	_, err := pull.Merge(t.Context(), ship.PullRequest{HeadRefOid: reviewedSHA, BaseRefName: "main"})
	if hold := (*ship.OnHoldError)(nil); !errors.As(err, &hold) || len(f.github.Merged()) != 0 {
		t.Fatalf("err = %v, merged = %v", err, f.github.Merged())
	}
}

func TestLabelsAreReadAfterTheLastLookAtThePullRequest(t *testing.T) {
	w := watchPull(t)
	w.pull.source = "https://github.com/owner/repo/issues/12"
	w.github.SetView(7, view(reviewedSHA))
	w.want(ship.Merged, "")
	last := map[string]int{}
	for i, call := range w.github.Calls() {
		for _, name := range []string{"pr view", "issues/7", "issues/12", "pr merge"} {
			if strings.Contains(call, name) {
				last[name] = i + 1
			}
		}
		if last["pr merge"] > 0 {
			break
		}
	}
	if last["pr view"] == 0 || last["issues/7"] < last["pr view"] || last["issues/12"] < last["issues/7"] || last["pr merge"] < last["issues/12"] {
		t.Fatalf("calls:\n%s", strings.Join(w.github.Calls(), "\n"))
	}
}

func TestATemporaryLabelFailureIsTriedAgain(t *testing.T) {
	w := watchPull(t)
	w.github.SetView(7, view(reviewedSHA))
	w.github.FailOn("issues/7", "gh: Bad Gateway (HTTP 502)")
	got, err := ship.LookOnce(t.Context(), w.pull, w.watch, w.now)
	if err == nil || got.Outcome != ship.Waiting || got.Message != "" || len(w.github.Merged()) != 0 {
		t.Fatalf("look = %+v, err = %v", got, err)
	}
}

// GitHub works out again whether a pull request can merge after each change on
// its base branch, which happens many times during a long hold.
func TestAHoldStartsTheWaitForGitHubAgain(t *testing.T) {
	w := watchPull(t)
	w.github.SetLabels(7, "hold")
	for range 3 {
		w.github.SetView(7, view(reviewedSHA, "mergeStateStatus", "UNKNOWN"))
		w.want(ship.Waiting, "")
		w.now = w.now.Add(time.Hour)
		w.github.SetView(7, view(reviewedSHA))
		w.want(ship.Waiting, "")
	}
}

// A job from another tracker has no GitHub issue to read.
func TestAJobFromAnotherTrackerMergesWithoutASourceIssue(t *testing.T) {
	w := watchPull(t)
	w.pull.source = "https://linear.app/team/issue/ENG-12"
	w.github.SetView(7, view(reviewedSHA))
	w.want(ship.Merged, "")
}

// A commit pushed between the review and the merge step is not what the review
// saw, although it is the pull request's head when the step runs.
func TestAPushBeforeTheMergeStepDoesNotMerge(t *testing.T) {
	w := watchPull(t)
	control := t.TempDir()
	err := ship.Merge(t.Context(), ship.MergeOptions{
		Control: control, Branch: "machinist/t_1", AutoMerge: true, WithoutReview: true,
		GH: func(context.Context, ...string) ([]byte, string, error) {
			body, err := json.Marshal(view(headSHA))
			return body, "", err
		},
		Git: func(_ context.Context, stdout io.Writer, _ ...string) (string, error) {
			_, err := fmt.Fprintln(stdout, reviewedSHA)
			return "", err
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(control, protocol.ShipFile))
	if err != nil {
		t.Fatal(err)
	}
	var request protocol.Ship
	if err := json.Unmarshal(body, &request); err != nil {
		t.Fatal(err)
	}
	w.watch = ship.NewWatch(true, request, w.now.Add(-2*ship.StartGrace))
	w.github.SetCommit(headSHA, map[string]any{"sha": headSHA, "parents": []map[string]string{{"sha": reviewedSHA}}})
	w.github.SetView(7, view(headSHA))
	w.want(ship.LeftOpen, "commits pushed after the review")
}

func TestThePullRequestIsSquashedWhenTheRepositoryAllowsIt(t *testing.T) {
	w := watchPull(t)
	w.github.SetRepository(map[string]any{"allow_merge_commit": true, "allow_squash_merge": true, "allow_rebase_merge": true})
	w.github.SetView(7, view(reviewedSHA))
	w.want(ship.Merged, "")
	if calls := strings.Join(w.github.Calls(), "\n"); !strings.Contains(calls, "--squash --delete-branch --match-head-commit "+reviewedSHA) {
		t.Fatalf("calls:\n%s", calls)
	}
}
