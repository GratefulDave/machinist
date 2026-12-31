package controlplane

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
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
	w.github.SetCompare(mainSHA, head, map[string]any{"status": "ahead", "merge_base_commit": map[string]string{"sha": olderMain}, "files": []map[string]any{{"filename": file, "status": "modified", "patch": patch}}})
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

// changelog is the top of the one in lexgenius-frontend.
const changelog = `# Changelog

All notable changes to this project will be documented in this file.

## [Unreleased] — JPML and case page numbers and dates

### Fixed

- JPML page shows the filing date

## [Unreleased] — Device MDL report labels

### Fixed

- Report labels name the device

## 1.0

- First release
`

func TestAChangelogMergeKeepsBothChangesAndNothingElse(t *testing.T) {
	top := func(text, block string) string {
		return strings.Replace(text, "## [Unreleased] — JPML", block+"\n## [Unreleased] — JPML", 1)
	}
	mine := "## [Unreleased] — Mine\n\n### Fixed\n\n- Mine\n  goes on\n"
	theirs := "## [Unreleased] — Theirs\n\n### Fixed\n\n- Theirs\n"
	swap := func(old, now string) func(string) string {
		return func(text string) string {
			if !strings.Contains(text, old) {
				t.Fatalf("no %q in:\n%s", old, text)
			}
			return strings.Replace(text, old, now, 1)
		}
	}
	same := func(text string) string { return text }
	for _, tc := range []struct {
		name         string
		mine, theirs string
		after        func(string) string
		merges       bool
	}{
		{"both blocks kept", top(changelog, mine), top(changelog, theirs), same, true},
		{"one shared new heading", top(changelog, "## [Unreleased]\n\n### Fixed\n\n- Mine\n"), top(changelog, "## [Unreleased]\n\n### Fixed\n\n- Theirs\n"), same, true},
		{"shared heading kept once", top(changelog, "## [Unreleased]\n\n### Fixed\n\n- Mine\n"), top(changelog, "## [Unreleased]\n\n### Fixed\n\n- Theirs\n"),
			swap("- Mine\n\n## [Unreleased]\n\n### Fixed\n\n", "- Mine\n"), true},
		{"blank lines and kind headings differ", top(changelog, mine), top(changelog, theirs), swap("### Fixed\n\n- Mine", "### Changed\n- Mine"), true},
		{"added sentence", top(changelog, mine), top(changelog, theirs), swap("- Theirs", "- Theirs\n- extra"), false},
		{"added line that starts with a hash", top(changelog, mine), top(changelog, theirs), swap("- Theirs", "- Theirs\n#99 unreviewed sentence"), false},
		{"added kind heading with other words", top(changelog, mine), top(changelog, theirs), swap("- Theirs", "- Theirs\n### Fixed by nobody"), false},
		{"release heading deleted", top(changelog, mine), top(changelog, theirs), swap("## 1.0\n", ""), false},
		{"my entry moved to another release", top(changelog, mine), top(changelog, theirs), func(text string) string {
			return strings.Replace(swap("- Mine\n  goes on\n", "")(text), "- First release", "- First release\n- Mine\n  goes on", 1)
		}, false},
		{"their entry removed", top(changelog, mine), top(changelog, theirs), swap("- Theirs\n", ""), false},
		{"my entry changed", top(changelog, mine), top(changelog, theirs), swap("- Mine\n", "- Mine!\n"), false},
		{"lines of an entry swapped", top(changelog, mine), top(changelog, theirs), swap("- Mine\n  goes on\n", "  goes on\n- Mine\n"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			merged := tc.after(unionMerge(t, tc.mine, changelog, tc.theirs))
			w := watchPull(t)
			w.mergeMain(headSHA, reviewedSHA, mainSHA)
			// The patches differ, so only the text decides.
			w.change(reviewedSHA, "CHANGELOG.md", patch)
			w.change(headSHA, "CHANGELOG.md", patch+"\n+moved")
			for sha, text := range map[string]string{olderMain: changelog, reviewedSHA: tc.mine, mainSHA: tc.theirs, headSHA: merged} {
				w.github.SetChangelog(sha, text)
			}
			w.github.SetView(7, view(headSHA))
			if tc.merges {
				w.want(ship.Merged, "")
			} else {
				w.want(ship.LeftOpen, "altered the pull request's change to CHANGELOG.md")
			}
		})
	}
	t.Run("code changed too", func(t *testing.T) {
		w := watchPull(t)
		w.mergeMain(headSHA, reviewedSHA, mainSHA)
		files := func(change string) map[string]any {
			return map[string]any{"status": "ahead", "merge_base_commit": map[string]string{"sha": olderMain}, "files": []map[string]any{
				{"filename": "CHANGELOG.md", "status": "modified", "patch": change}, {"filename": "a.go", "status": "modified", "patch": change},
			}}
		}
		w.github.SetCompare(mainSHA, reviewedSHA, files(patch))
		w.github.SetCompare(mainSHA, headSHA, files(patch+"\n+extra"))
		for sha, text := range map[string]string{olderMain: changelog, reviewedSHA: top(changelog, mine), mainSHA: changelog, headSHA: top(changelog, mine)} {
			w.github.SetChangelog(sha, text)
		}
		w.github.SetView(7, view(headSHA))
		w.want(ship.LeftOpen, "altered the pull request's change to a.go")
	})
}

// unionMerge joins two changelogs with the command the merge queue uses.
func unionMerge(t *testing.T, ours, ancestor, theirs string) string {
	t.Helper()
	dir := t.TempDir()
	for name, text := range map[string]string{"ours": ours, "ancestor": ancestor, "theirs": theirs} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := exec.Command("git", "merge-file", "--union", "--diff3", "-p", "ours", "ancestor", "theirs")
	command.Dir = dir
	merged, err := command.Output()
	if err != nil {
		t.Fatal(err)
	}
	return string(merged)
}

// These are the checks GitHub listed on lexgenius-pipeline #1214, where a job
// that was skipped goes by its unevaluated name.
func TestDeferredChecksAreNotPassedCI(t *testing.T) {
	unevaluated := func(job string) string {
		return "needs.classify.outputs.mode == 'deferred' && 'Deferred / " + job + "' || '" + job + "'"
	}
	check := func(name, bucket string) map[string]string { return map[string]string{"name": name, "bucket": bucket} }
	deferred := []map[string]string{check("route / pick", "pass"), check("classify", "pass")}
	for _, job := range []string{"changed paths", "ruff (cmo top-level)", "pytest (ingestion unit)", "pytest (EPA publish, MinIO)", "pipeline CI"} {
		deferred = append(deferred, check(unevaluated(job), "skipping"))
	}
	real := append(slices.Clone(deferred), check("changed paths", "pass"), check("pytest (EPA publish, MinIO)", "pass"), check("pipeline CI", "pass"))
	evaluated := []map[string]string{check("classify", "pass"), check("Deferred / tests (unit)", "skipping")}
	for _, tc := range []struct {
		name   string
		checks []map[string]string
		want   string
	}{
		{"deferred run only", deferred, ship.Waiting},
		{"deferred run only, evaluated names", evaluated, ship.Waiting},
		{"real test skipped too", append(slices.Clone(evaluated), check("tests (unit)", "skipping")), ship.Waiting},
		{"evaluated name, real pass", append(slices.Clone(evaluated), check("tests (unit)", "pass")), ship.Merged},
		{"real run as on #1214", real, ship.Merged},
		{"every test skipped by path, as on #1205", append([]map[string]string{check("changed paths", "pass"), check("pipeline CI", "pass"), check(unevaluated("ruff (cmo top-level)"), "skipping")}, deferred[:2]...), ship.Merged},
		{"real run with a failure", append(slices.Clone(real), check("ruff (cmo top-level)", "fail")), ship.CheckFailed},
		{"real run not over", append(slices.Clone(real), check("ruff (cmo top-level)", "pending")), ship.Waiting},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := watchPull(t)
			w.github.SetView(7, view(reviewedSHA))
			w.github.SetChecks(tc.checks)
			w.want(tc.want, "")
			if tc.want == ship.Waiting {
				w.now = w.now.Add(24 * time.Hour)
				w.want(ship.Waiting, "")
				w.github.SetChecks(real)
				w.want(ship.Merged, "")
			}
		})
	}
	t.Run("workflow run not over", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetChecks(real)
		w.github.SetRuns(workflowRun("in_progress", ""), workflowRun("completed", "success"))
		w.want(ship.Waiting, "")
	})
	t.Run("on the head of its own branch update", func(t *testing.T) {
		w := watchPull(t)
		w.github.SetView(7, view(reviewedSHA))
		w.watch.Seen = []string{"changed paths", "pipeline CI"}
		w.github.SetChecks(deferred)
		w.want(ship.Waiting, "")
	})
}

func TestAPullRequestWithoutARecordedReviewStaysOpen(t *testing.T) {
	w := watchPull(t)
	w.watch = ship.NewWatch(true, protocol.Ship{WithoutReview: true, Base: "main"}, w.now.Add(-2*ship.StartGrace))
	w.github.SetView(7, view(reviewedSHA))
	w.want(ship.LeftOpen, "the commit the review saw is not recorded")
}

// Runners and watches of the release before this one name no base branch.
func TestAMissingBaseIsTheBranchTheJobTargets(t *testing.T) {
	for name, tc := range map[string]struct{ jobBase, repository, target, want string }{
		"default branch":               {"", "main", "main", ""},
		"another default branch":       {"", "trunk", "trunk", ""},
		"not the default branch":       {"", "main", "other", `from "main" to "other"`},
		"the job's branch":             {"release/1.2", "main", "release/1.2", ""},
		"the default instead of job's": {"release/1.2", "main", "main", `from "release/1.2" to "main"`},
	} {
		t.Run(name, func(t *testing.T) {
			w := watchPull(t)
			w.watch.Base, w.watch.BaseBranch = "", tc.jobBase
			w.github.SetRepository(map[string]any{"default_branch": tc.repository})
			w.github.SetView(7, view(reviewedSHA, "baseRefName", tc.target))
			if tc.want != "" {
				w.want(ship.LeftOpen, tc.want)
				return
			}
			w.want(ship.Merged, "")
		})
	}
	t.Run("stored once", func(t *testing.T) {
		w := watchPull(t)
		w.watch.Base = ""
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pending"}})
		w.want(ship.Waiting, "")
		w.github.SetChecks([]map[string]string{{"name": "test", "bucket": "pass"}})
		w.github.SetRepository(map[string]any{"default_branch": "other"})
		w.github.SetView(7, view(reviewedSHA, "baseRefName", "other"))
		w.want(ship.LeftOpen, `from "main" to "other"`)
	})
	t.Run("default branch unreadable", func(t *testing.T) {
		w := watchPull(t)
		w.watch.Base = ""
		w.github.SetView(7, view(reviewedSHA))
		w.github.SetRepository(map[string]any{})
		if look, err := ship.LookOnce(t.Context(), w.pull, w.watch, w.now); err == nil || look.Outcome != "" || len(w.github.Merged()) != 0 {
			t.Fatalf("look = %+v, %v", look, err)
		}
	})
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

func TestNoAgentRepairsAPullRequestOnHold(t *testing.T) {
	failing := []map[string]string{{"name": "test", "bucket": "fail"}}
	for name, tc := range map[string]struct {
		state  string
		checks []map[string]string
		reason string
	}{
		"failed check": {"CLEAN", failing, ship.StewardCheckFailed},
		"conflict":     {"DIRTY", nil, ship.StewardMergeConflict},
	} {
		t.Run(name, func(t *testing.T) {
			w := watchPull(t)
			w.pull.source = "https://github.com/owner/repo/issues/12"
			w.github.SetView(7, view(reviewedSHA, "mergeStateStatus", tc.state))
			if tc.checks != nil {
				w.github.SetChecks(tc.checks)
			}
			w.github.SetLabels(sourceIssue, "hold")
			w.want(ship.Waiting, "On hold: issue owner/repo#12")
			if got := w.look(); got.Outcome != ship.Waiting || got.Message != "" || got.Steward != nil {
				t.Fatalf("second look = %+v", got)
			}
			w.github.SetLabels(sourceIssue)
			if got := w.look(); got.Steward == nil || got.Steward.Reason != tc.reason {
				t.Fatalf("look without the label = %+v", got)
			}
		})
	}
}

func TestAWaitingDraftSaysThatItIsOnHold(t *testing.T) {
	w := watchPull(t)
	w.github.SetView(7, view(reviewedSHA, "isDraft", true))
	w.github.SetLabels(7, "hold")
	w.want(ship.Waiting, "On hold: the pull request")
	if w.watch.OnHold == "" {
		t.Fatal("the watch does not record the hold")
	}
	w.github.SetLabels(7)
	w.now = w.now.Add(10 * time.Minute)
	w.want(ship.Waiting, "")
	if w.watch.OnHold != "" {
		t.Fatalf("still on hold: %q", w.watch.OnHold)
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
