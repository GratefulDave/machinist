package runner

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func initBareRemote(t *testing.T) string {
	t.Helper()
	bare := filepath.Join(t.TempDir(), "remote.git")
	seed := t.TempDir()
	runGitCmd := func(dir string, args ...string) {
		t.Helper()
		cmd := exec.Command("git", args...)
		cmd.Dir = dir
		cmd.Env = []string{
			"PATH=" + os.Getenv("PATH"),
			"HOME=" + t.TempDir(),
			"GIT_CONFIG_GLOBAL=/dev/null",
			"GIT_CONFIG_NOSYSTEM=1",
			"GIT_AUTHOR_NAME=tester",
			"GIT_AUTHOR_EMAIL=tester@example.test",
			"GIT_COMMITTER_NAME=tester",
			"GIT_COMMITTER_EMAIL=tester@example.test",
		}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	runGitCmd(filepath.Dir(bare), "init", "--bare", "--initial-branch=main", bare)
	runGitCmd(seed, "init", "--initial-branch=main")
	if err := os.WriteFile(filepath.Join(seed, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGitCmd(seed, "add", "README.md")
	runGitCmd(seed, "commit", "-m", "Initial commit")
	runGitCmd(seed, "remote", "add", "origin", bare)
	runGitCmd(seed, "push", "-u", "origin", "main")
	return bare
}

func checkoutScript(bare string) string {
	return `git clone --quiet '` + bare + `' . && (git switch "$MACHINIST_BRANCH" 2>/dev/null || git switch -c "$MACHINIST_BRANCH")`
}

func TestRestoreExactHeadFetchesMissingBaseWithoutBundle(t *testing.T) {
	bare := initBareRemote(t)
	seed := t.TempDir()
	runTestGit(t, seed, "clone", "--quiet", bare, ".")
	env := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	}
	cp := &protocol.Checkpoint{}
	if err := captureExactHead(context.Background(), Workspace{Directory: seed}, cp, env, "", ""); err != nil {
		t.Fatal(err)
	}
	if cp.HeadSHA != cp.BaseSHA || len(cp.Patch) != 0 {
		t.Fatalf("expected base-only checkpoint, got %+v", cp)
	}

	if err := os.WriteFile(filepath.Join(seed, "upstream.txt"), []byte("advanced\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "upstream.txt")
	runTestGit(t, seed, "commit", "-m", "Advance upstream")
	runTestGit(t, seed, "push", "origin", "main")

	if err := os.WriteFile(filepath.Join(seed, "separate.txt"), []byte("separate\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runTestGit(t, seed, "add", "separate.txt")
	runTestGit(t, seed, "commit", "-m", "Separate checkpoint head")
	separateHead := runTestGit(t, seed, "rev-parse", "HEAD")

	for _, tc := range []struct {
		name    string
		head    string
		wantErr string
	}{
		{name: "base is head", head: cp.HeadSHA},
		{name: "separate head requires bundle", head: separateHead, wantErr: "missing bundle for checkpoint HEAD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			runTestGit(t, dir, "clone", "--quiet", "--depth=1", "file://"+bare, ".")
			if err := exec.Command("git", "-C", dir, "cat-file", "-e", cp.BaseSHA+"^{commit}").Run(); err == nil {
				t.Fatal("fresh shallow checkout unexpectedly contains the pinned base")
			}
			checkpoint := *cp
			checkpoint.HeadSHA = tc.head
			err := restoreExactHead(context.Background(), Workspace{Directory: dir, Control: t.TempDir()}, &checkpoint, env)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("restore error = %v, want %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if head := runTestGit(t, dir, "rev-parse", "HEAD"); head != cp.HeadSHA {
				t.Fatalf("restored HEAD = %s, want %s", head, cp.HeadSHA)
			}
			if _, err := os.Stat(filepath.Join(dir, "upstream.txt")); !os.IsNotExist(err) {
				t.Fatalf("advanced upstream file remains after restore: %v", err)
			}
		})
	}
}

func TestCheckpointCapturesCommitsUncommittedAndControlFilesAndResumes(t *testing.T) {
	bare := initBareRemote(t)
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `
echo "feature code" > feature.txt
git add feature.txt
git commit -m "Add feature"
echo "updated readme" >> README.md
echo "untracked note" > notes.txt
printf 'Chose compact patch.\n' > "$MACHINIST_DIR/assumptions.md"
`},
		Step{Name: "review", Run: `
printf '{"verdict":"revision_needed"}\n' > "$MACHINIST_DIR/review.json"
echo "review failed" >&2
exit 1
`},
		Step{Name: "publish", Run: `echo "published" > "$MACHINIST_DIR/result.md"`},
	)

	res1, _ := run(t, req1)
	if res1.State != StateFailed || res1.FailedStep != "review" {
		t.Fatalf("res1 = %+v", res1)
	}
	if res1.Checkpoint == nil {
		t.Fatalf("expected checkpoint on review failure, got nil")
	}
	if res1.Checkpoint.FailedStep != "review" || res1.Checkpoint.HeadSHA == "" {
		t.Fatalf("checkpoint metadata = %+v", res1.Checkpoint)
	}
	if len(res1.Checkpoint.Patch) == 0 || !bytes.Contains(res1.Checkpoint.Patch, []byte("Add feature")) {
		t.Fatalf("expected commit patch containing Add feature, got %q", string(res1.Checkpoint.Patch))
	}
	if len(res1.Checkpoint.Worktree) == 0 || !bytes.Contains(res1.Checkpoint.Worktree, []byte("updated readme")) || !bytes.Contains(res1.Checkpoint.Worktree, []byte("untracked note")) {
		t.Fatalf("expected worktree patch with modified and untracked files, got %q", string(res1.Checkpoint.Worktree))
	}
	if res1.Checkpoint.ControlFiles["assumptions.md"] != "Chose compact patch.\n" {
		t.Fatalf("assumptions.md = %q", res1.Checkpoint.ControlFiles["assumptions.md"])
	}
	if !strings.Contains(res1.Checkpoint.ControlFiles["review.json"], "revision_needed") {
		t.Fatalf("review.json = %q", res1.Checkpoint.ControlFiles["review.json"])
	}

	// Resume from review in a brand new workspace; implement must be skipped.
	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `echo "should not run" >&2; exit 99`},
		Step{Name: "review", Run: `
test "$(git rev-list --count origin/HEAD..HEAD)" = "1"
grep -q "feature code" feature.txt
grep -q "updated readme" README.md
grep -q "untracked note" notes.txt
grep -q "Chose compact patch." "$MACHINIST_DIR/assumptions.md"
printf '{"verdict":"accepted"}\n' > "$MACHINIST_DIR/review.json"
`},
		Step{Name: "publish", Run: `
grep -q '"accepted"' "$MACHINIST_DIR/review.json"
printf 'Published after resume.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "review"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Report == nil || res2.Report.Summary != "Published after resume." {
		t.Fatalf("report = %+v", res2.Report)
	}
	if len(res2.Stages) != 4 {
		t.Fatalf("stages = %+v", res2.Stages)
	}
	if res2.Stages[0].State != string(StateSucceeded) ||
		res2.Stages[1].State != protocol.StageSkipped || res2.Stages[1].Outcome != protocol.StageOutcomeResumed ||
		res2.Stages[2].State != string(StateSucceeded) ||
		res2.Stages[3].State != string(StateSucceeded) {
		t.Fatalf("unexpected stages = %+v", res2.Stages)
	}
}

func TestCheckpointPreservesTestsFirstProofAndCommitIDs(t *testing.T) {
	bare := initBareRemote(t)
	first := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "test-author", Run: `
base=$(git rev-parse HEAD)
printf 'regression test\n' > feature_test.txt
git add feature_test.txt
GIT_COMMITTER_DATE=2001-01-01T00:00:00Z git commit -qm "Write regression test first"
printf '{"base":"%s","test_commit":"%s","branch":"%s","evidence":{"mode":"exploration"}}\n' "$base" "$(git rev-parse HEAD)" "$MACHINIST_BRANCH" > "$MACHINIST_DIR/tests-first-proof.json"
`},
		Step{Name: "implement", Run: `
printf 'feature implementation\n' > feature.txt
git add feature.txt
GIT_COMMITTER_DATE=2001-01-02T00:00:00Z git commit -qm "Implement feature"
printf 'work in progress\n' > pending.txt
exit 1
`},
	)
	failed, _ := run(t, first)
	if failed.State != StateFailed || failed.Checkpoint == nil || failed.Checkpoint.ControlFiles["tests-first-proof.json"] == "" {
		t.Fatalf("failed implementation did not checkpoint tests-first proof: %+v", failed)
	}

	retry := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "test-author", Run: `exit 99`},
		Step{Name: "implement", Run: `
test -z "${MACHINIST_REVISION_CONTINUATION:-}"
test "$(git rev-parse HEAD)" = "` + failed.Checkpoint.HeadSHA + `"
grep -F "\"base\":\"$(git rev-parse HEAD~2)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -F "\"test_commit\":\"$(git rev-parse HEAD^1)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -F "\"branch\":\"$(git branch --show-current)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -Fx "work in progress" pending.txt
printf 'Recovered tested history.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	retry.ResumeFromStep = "implement"
	retry.Checkpoint = failed.Checkpoint
	resumed, _ := run(t, retry)
	if resumed.State != StateSucceeded || resumed.Report == nil || resumed.Report.Summary != "Recovered tested history." {
		t.Fatalf("implementation did not recover the exact tested history: %+v", resumed)
	}
}

// A step that rewrote history leaves HEAD without the authored test commit,
// which the history repair still needs after restoring into a fresh clone.
func TestCheckpointCarriesRewrittenAuthoredTestCommit(t *testing.T) {
	for name, rewrite := range map[string]string{
		"squashed": `git reset -q --soft HEAD~2
git commit -qm "Squash tests into the feature"`,
		"discarded": `git reset -q --hard HEAD~2`,
		"squashed and pushed": `git reset -q --soft HEAD~2
git commit -qm "Squash tests into the feature"
git push -q origin HEAD`,
	} {
		t.Run(name, func(t *testing.T) {
			bare := initBareRemote(t)
			first := stepsRequest(
				Step{Name: "checkout", Run: checkoutScript(bare)},
				Step{Name: "test-author", Run: `
base=$(git rev-parse HEAD)
printf 'regression test\n' > feature_test.txt
git add feature_test.txt
git commit -qm "Write regression test first"
printf '{"base":"%s","test_commit":"%s","branch":"%s"}\n' "$base" "$(git rev-parse HEAD)" "$MACHINIST_BRANCH" > "$MACHINIST_DIR/tests-first-proof.json"
`},
				Step{Name: "implement", Run: `
printf 'feature implementation\n' > feature.txt
git add feature.txt
git commit -qm "Implement feature"
` + rewrite + `
exit 1
`},
			)
			failed, _ := run(t, first)
			if failed.State != StateFailed || failed.Checkpoint == nil {
				t.Fatalf("failed implementation did not checkpoint: %+v", failed)
			}

			retry := stepsRequest(
				Step{Name: "checkout", Run: checkoutScript(bare)},
				Step{Name: "test-author", Run: `exit 99`},
				Step{Name: "implement", Run: `
authored=$(sed 's/.*"test_commit":"\([0-9a-f]*\)".*/\1/' "$MACHINIST_DIR/tests-first-proof.json")
test "$(git cat-file blob "$authored:feature_test.txt")" = "regression test"
test "$(git rev-parse HEAD)" = "` + failed.Checkpoint.HeadSHA + `"
test "$(git branch --show-current)" = "$MACHINIST_BRANCH"
test -z "$(git for-each-ref refs/machinist)"
`},
			)
			retry.ResumeFromStep = "implement"
			retry.Checkpoint = failed.Checkpoint
			if resumed, _ := run(t, retry); resumed.State != StateSucceeded {
				t.Fatalf("retry lost the authored test commit: %+v", resumed)
			}
		})
	}
}

// The authored commit is an extra: when it does not fit, or cannot be read
// back, the checkpoint still saves and restores HEAD.
func TestCheckpointSurvivesAnUnusableAuthoredTestCommit(t *testing.T) {
	bare := initBareRemote(t)
	first := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "test-author", Run: `
base=$(git rev-parse HEAD)
head -c 5000000 /dev/urandom > fixture.bin
git add fixture.bin
git commit -qm "Write regression test first"
printf '{"base":"%s","test_commit":"%s","branch":"%s"}\n' "$base" "$(git rev-parse HEAD)" "$MACHINIST_BRANCH" > "$MACHINIST_DIR/tests-first-proof.json"
`},
		Step{Name: "implement", Run: `
git reset -q --hard HEAD~1
printf 'feature implementation\n' > feature.txt
git add feature.txt
git commit -qm "Implement feature"
exit 1
`},
	)
	failed, _ := run(t, first)
	if failed.State != StateFailed || failed.Checkpoint == nil || len(failed.Checkpoint.Patch) == 0 {
		t.Fatalf("oversized authored commit lost the checkpoint: %s %s", failed.State, failed.Error)
	}
	retry := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "test-author", Run: `exit 99`},
		Step{Name: "implement", Run: `test "$(git rev-parse HEAD)" = "` + failed.Checkpoint.HeadSHA + `"`},
	)
	retry.ResumeFromStep = "implement"
	retry.Checkpoint = failed.Checkpoint
	if resumed, _ := run(t, retry); resumed.State != StateSucceeded {
		t.Fatalf("retry = %+v", resumed)
	}

	// A HEAD already in the checkout restores even if the bundle cannot be read.
	dir := t.TempDir()
	runTestGit(t, dir, "clone", "--quiet", bare, ".")
	head := runTestGit(t, dir, "rev-parse", "HEAD")
	checkpoint := &protocol.Checkpoint{
		Exact: true, HeadSHA: head, BaseSHA: head, Patch: []byte("unreadable"),
		ControlFiles: map[string]string{protocol.TestsFirstProofFile: `{"test_commit":"` + strings.Repeat("a", 40) + `"}`},
	}
	if err := restoreCheckpoint(context.Background(), Workspace{Directory: dir, Control: t.TempDir()}, checkpoint, nil); err != nil {
		t.Fatal(err)
	}
}

func TestRevisionGateRestoresExactTestsFirstProof(t *testing.T) {
	bare := initBareRemote(t)
	checkout := Step{Name: "checkout", Run: checkoutScript(bare)}
	first := stepsRequest(checkout, Step{Name: "test-author", Run: `
set -eu
base=$(git rev-parse HEAD)
printf 'regression test\n' > feature_test.txt
git add feature_test.txt
git commit -qm "Write regression test first"
printf '{"base":"%s","test_commit":"%s","branch":"%s"}\n' "$base" "$(git rev-parse HEAD)" "$MACHINIST_BRANCH" > "$MACHINIST_DIR/tests-first-proof.json"
`}, Step{Name: "revise", RevisionGate: true, Run: `
set -eu
printf 'implementation\n' > feature.txt
git add feature.txt
git commit -qm "Implement feature"
head=$(git rev-parse HEAD)
axis='{"score":3,"reason":"One component changed"}'
security='{"score":2,"reason":"Permission checks need verification"}'
risk=$(printf '{"head":"%s","axes":{"blast_radius":%s,"drift":%s,"performance":%s,"reversibility":%s,"security":%s}}' "$head" "$axis" "$axis" "$axis" "$axis" "$security")
review=$(printf '"head":"%s","verdict":"human_decision_needed","summary":"Critical security axis","findings":[]' "$head")
printf '%s\n' "$risk" > "$MACHINIST_DIR/risk.json"
printf '{%s}\n' "$review" > "$MACHINIST_DIR/review.json"
printf '{"rounds":[{"round":1,%s,"reviewer_verdict":"accepted","risk":%s}]}\n' "$review" "$risk" > "$MACHINIST_DIR/review-rounds.json"
exit 75
`})
	held, _ := run(t, first)
	if held.State != StateWaiting || held.Checkpoint == nil || held.Report == nil ||
		held.Report.Gate == nil || held.Report.Gate.Message != protocol.RevisionConfidenceGateMessage {
		t.Fatalf("runner did not pause after one risk-held review: %+v", held)
	}

	retry := stepsRequest(checkout, Step{Name: "test-author", Run: `exit 99`},
		Step{Name: "revise", RevisionGate: true, Run: `
set -eu
test "$MACHINIST_REVISION_CONTINUATION" = 1
test "$(git rev-parse HEAD)" = "` + held.Checkpoint.HeadSHA + `"
grep -F "\"base\":\"$(git rev-parse HEAD~2)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -F "\"test_commit\":\"$(git rev-parse HEAD^)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -F "\"branch\":\"$(git branch --show-current)\"" "$MACHINIST_DIR/tests-first-proof.json"
grep -Fx "regression test" feature_test.txt
grep -F "\"head\":\"$(git rev-parse HEAD)\"" "$MACHINIST_DIR/risk.json"
printf 'Restored the tested HEAD and its risk evidence.\n' > "$MACHINIST_DIR/result.md"
exit 1
`},
	)
	retry.ResumeFromStep = "revise"
	retry.RevisionContinuation = true
	retry.Checkpoint = held.Checkpoint
	resumed, _ := run(t, retry)
	if resumed.State != StateFailed || resumed.Report == nil || resumed.Report.Summary != "Restored the tested HEAD and its risk evidence." {
		t.Fatalf("same-job continuation did not recover the checkpoint: %+v", resumed)
	}
}

func TestCheckpointNotCapturedWhenCheckoutFails(t *testing.T) {
	req := stepsRequest(
		Step{Name: "checkout", Run: `echo "clone failed" >&2; exit 1`},
		Step{Name: "implement", Run: `true`},
	)
	res, _ := run(t, req)
	if res.State != StateFailed || res.FailedStep != "checkout" {
		t.Fatalf("res = %+v", res)
	}
	if res.Checkpoint != nil {
		t.Fatalf("expected no checkpoint when checkout fails, got %+v", res.Checkpoint)
	}
}

func TestCheckpointWhenBranchAlreadyPushedPreservesHeadAndControlFiles(t *testing.T) {
	bare := initBareRemote(t)
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `
echo "pushed change" > pushed.txt
git add pushed.txt
git commit -m "Pushed change"
`},
		Step{Name: "publish", Run: `
git push -u origin HEAD
printf '{"verdict":"accepted"}\n' > "$MACHINIST_DIR/review.json"
printf '{"decision":"approve","risk":"low","reason":"ok"}\n' > "$MACHINIST_DIR/merge-gate.json"
printf '{"head":"%s","axes":{}}\n' "$(git rev-parse HEAD)" > "$MACHINIST_DIR/risk.json"
printf '{"title":"Pushed change"}\n' > "$MACHINIST_DIR/pr.json"
`},
		Step{Name: "merge", Run: `echo "transient github error" >&2; exit 1`},
	)
	res1, _ := run(t, req1)
	if res1.State != StateFailed || res1.FailedStep != "merge" || res1.Checkpoint == nil {
		t.Fatalf("res1 = %+v", res1)
	}
	if len(res1.Checkpoint.Patch) != 0 {
		t.Fatalf("expected empty patch when commits are already on origin/$MACHINIST_BRANCH, got %d bytes", len(res1.Checkpoint.Patch))
	}
	if !strings.Contains(res1.Checkpoint.ControlFiles["merge-gate.json"], "approve") {
		t.Fatalf("merge-gate.json not saved: %+v", res1.Checkpoint.ControlFiles)
	}

	// Resume from merge: checkout fetches origin/$MACHINIST_BRANCH with the exact SHA.
	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `exit 99`},
		Step{Name: "publish", Run: `exit 99`},
		Step{Name: "merge", Run: `
test "$(git rev-parse HEAD)" = "` + res1.Checkpoint.HeadSHA + `"
grep -q "pushed change" pushed.txt
grep -q '"approve"' "$MACHINIST_DIR/merge-gate.json"
grep -q '"accepted"' "$MACHINIST_DIR/review.json"
grep -q "$(git rev-parse HEAD)" "$MACHINIST_DIR/risk.json"
grep -q '"Pushed change"' "$MACHINIST_DIR/pr.json"
printf 'Merged cleanly.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "merge"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded || res2.Report == nil || res2.Report.Summary != "Merged cleanly." {
		t.Fatalf("res2 = %+v", res2)
	}
	if res2.Stages[1].State != protocol.StageSkipped || res2.Stages[2].State != protocol.StageSkipped {
		t.Fatalf("stages = %+v", res2.Stages)
	}
}

func TestCheckpointRespectsMaxPatchBytesCap(t *testing.T) {
	bare := initBareRemote(t)
	req := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `head -c 4194400 /dev/zero | tr '\0' a > huge.txt`},
		Step{Name: "review", Run: `printf 'Failed with huge diff.\n' > "$MACHINIST_DIR/result.md"; exit 1`},
	)
	res, _ := run(t, req)
	if res.State != StateFailed || res.FailedStep != "review" {
		t.Fatalf("res = %+v", res)
	}
	if res.Report == nil || res.Report.FailedStep != "review" {
		t.Fatalf("report = %+v", res.Report)
	}
	if res.Checkpoint != nil {
		t.Fatalf("expected oversized checkpoint to be dropped, got %d bytes", res.Checkpoint.SizeBytes())
	}
}

func TestCheckpointHandlesMergeCommitsAndReusesChangePatch(t *testing.T) {
	bare := initBareRemote(t)
	req1 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `
echo "branch work" > work.txt
git add work.txt
git commit -m "Branch work"
git checkout -b side origin/main
echo "side work" > side.txt
git add side.txt
git commit -m "Side work"
git checkout "$MACHINIST_BRANCH"
git merge --no-ff side -m "Merge side"
`},
		Step{Name: "publish", Run: `echo "push rejected" >&2; exit 1`},
	)
	res1, _ := run(t, req1)
	if res1.State != StateFailed || res1.FailedStep != "publish" || res1.Checkpoint == nil || len(res1.Checkpoint.Patch) == 0 {
		t.Fatalf("res1 = %+v", res1)
	}

	req2 := stepsRequest(
		Step{Name: "checkout", Run: checkoutScript(bare)},
		Step{Name: "implement", Run: `exit 99`},
		Step{Name: "publish", Run: `
grep -q "branch work" work.txt
grep -q "side work" side.txt
printf 'Merged commits restored.\n' > "$MACHINIST_DIR/result.md"
`},
	)
	req2.ResumeFromStep = "publish"
	req2.Checkpoint = res1.Checkpoint

	res2, _ := run(t, req2)
	if res2.State != StateSucceeded || res2.Report == nil || res2.Report.Summary != "Merged commits restored." {
		t.Fatalf("res2 = %+v", res2)
	}
}

func runTestGit(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=tester",
		"GIT_AUTHOR_EMAIL=tester@example.test",
		"GIT_COMMITTER_NAME=tester",
		"GIT_COMMITTER_EMAIL=tester@example.test",
	}
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func TestCheckpointDropsOnGitCaptureErrors(t *testing.T) {
	testEnv := []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
	}

	t.Run("unborn HEAD", func(t *testing.T) {
		dir := t.TempDir()
		control := t.TempDir()
		runTestGit(t, dir, "init", "--initial-branch=main")
		if err := os.WriteFile(filepath.Join(control, "assumptions.md"), []byte("note\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		cp, err := captureCheckpoint(Workspace{Directory: dir, Control: control, Environment: testEnv}, "machinist/t_1", "", "review")
		if cp != nil || err == nil {
			t.Fatalf("expected nil checkpoint and error when rev-parse HEAD fails, got (%+v, %v)", cp, err)
		}
	})

	t.Run("commit patch failure", func(t *testing.T) {
		bare := initBareRemote(t)
		dir := t.TempDir()
		control := t.TempDir()
		runTestGit(t, dir, "clone", "--quiet", bare, ".")
		runTestGit(t, dir, "switch", "-c", "machinist/t_1")
		if err := os.WriteFile(filepath.Join(dir, "feature.txt"), []byte("feature\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, dir, "add", "feature.txt")
		runTestGit(t, dir, "commit", "-m", "Add feature")
		if err := os.WriteFile(filepath.Join(control, "assumptions.md"), []byte("note\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Remove the loose blob object for feature.txt so rev-parse HEAD and rev-list
		// succeed, while format-patch fails with a git object read error.
		blobSHA := runTestGit(t, dir, "rev-parse", "HEAD:feature.txt")
		objPath := filepath.Join(dir, ".git", "objects", blobSHA[:2], blobSHA[2:])
		if err := os.Remove(objPath); err != nil {
			t.Fatalf("remove blob object %s: %v", objPath, err)
		}
		cp, err := captureCheckpoint(Workspace{Directory: dir, Control: control, Environment: testEnv}, "machinist/t_1", "", "review")
		if cp != nil || err == nil {
			t.Fatalf("expected nil checkpoint and error when commit patch capture fails, got (%+v, %v)", cp, err)
		}
	})

	t.Run("worktree patch failure", func(t *testing.T) {
		bare := initBareRemote(t)
		dir := t.TempDir()
		control := t.TempDir()
		runTestGit(t, dir, "clone", "--quiet", bare, ".")
		runTestGit(t, dir, "switch", "-c", "machinist/t_1")
		if err := os.WriteFile(filepath.Join(control, "assumptions.md"), []byte("note\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		// Make HEAD equal origin/HEAD so captureCommitPatch succeeds with no patch,
		// then remove README.md's blob object from .git/objects and modify README.md
		// so captureWorktreePatch fails during git diff --cached HEAD.
		blobSHA := runTestGit(t, dir, "rev-parse", "HEAD:README.md")
		objPath := filepath.Join(dir, ".git", "objects", blobSHA[:2], blobSHA[2:])
		if err := os.Remove(objPath); err != nil {
			t.Fatalf("remove blob object %s: %v", objPath, err)
		}
		if err := os.WriteFile(filepath.Join(dir, "README.md"), []byte("modified\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		cp, err := captureCheckpoint(Workspace{Directory: dir, Control: control, Environment: testEnv}, "machinist/t_1", "", "review")
		if cp != nil || err == nil {
			t.Fatalf("expected nil checkpoint and error when worktree patch capture fails, got (%+v, %v)", cp, err)
		}
	})
}

func TestCheckpointResumesAmendedAndRebasedPushedBranch(t *testing.T) {
	t.Run("amended pushed branch", func(t *testing.T) {
		bare := initBareRemote(t)
		// First run pushes a commit to origin/$MACHINIST_BRANCH, then amends it and fails at review.
		req1 := stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "implement", Run: `
echo "v1" > feature.txt
git add feature.txt
git commit -m "Add feature v1"
git push -u origin HEAD
echo "v2 amended" > feature.txt
echo "extra" > extra.txt
git add feature.txt extra.txt
git commit --amend -m "Add feature v2 amended"
echo "uncommitted wip" > wip.txt
`},
			Step{Name: "review", Run: `echo "review failed" >&2; exit 1`},
			Step{Name: "publish", Run: `echo "published" > "$MACHINIST_DIR/result.md"`},
		)
		res1, _ := run(t, req1)
		if res1.State != StateFailed || res1.FailedStep != "review" || res1.Checkpoint == nil {
			t.Fatalf("res1 = %+v", res1)
		}
		if res1.Checkpoint.BaseRef != "origin/HEAD" {
			t.Fatalf("BaseRef = %q, want origin/HEAD", res1.Checkpoint.BaseRef)
		}
		if len(res1.Checkpoint.Patch) == 0 {
			t.Fatalf("expected commit patch for amended pushed branch")
		}

		// Resume in a fresh workspace: checkout switches to the old pushed origin/$MACHINIST_BRANCH,
		// and restoreCheckpoint must reset to origin/HEAD before applying the amended patch.
		req2 := stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "implement", Run: `exit 99`},
			Step{Name: "review", Run: `
test "$(git rev-list --count origin/HEAD..HEAD)" = "1"
test "$(git log -1 --format=%s)" = "Add feature v2 amended"
test "$(cat feature.txt)" = "v2 amended"
test "$(cat extra.txt)" = "extra"
test "$(cat wip.txt)" = "uncommitted wip"
`},
			Step{Name: "publish", Run: `printf 'Resumed amended branch.\n' > "$MACHINIST_DIR/result.md"`},
		)
		req2.ResumeFromStep = "review"
		req2.Checkpoint = res1.Checkpoint

		res2, _ := run(t, req2)
		if res2.State != StateSucceeded || res2.Report == nil || res2.Report.Summary != "Resumed amended branch." {
			t.Fatalf("res2 = %+v", res2)
		}
	})

	t.Run("rebased pushed branch", func(t *testing.T) {
		bare := initBareRemote(t)
		// Push initial branch commit to origin/$MACHINIST_BRANCH.
		reqPush := stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "implement", Run: `
echo "branch feature" > feature.txt
git add feature.txt
git commit -m "Add feature"
git push -u origin HEAD
`},
		)
		resPush, _ := run(t, reqPush)
		if resPush.State != StateSucceeded {
			t.Fatalf("resPush = %+v", resPush)
		}

		// Advance origin/main with an upstream commit.
		upstream := t.TempDir()
		runTestGit(t, upstream, "clone", "--quiet", bare, ".")
		if err := os.WriteFile(filepath.Join(upstream, "upstream.txt"), []byte("upstream\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		runTestGit(t, upstream, "add", "upstream.txt")
		runTestGit(t, upstream, "commit", "-m", "Upstream change")
		runTestGit(t, upstream, "push", "origin", "main")

		// Failed run checks out old origin/$MACHINIST_BRANCH, rebases onto origin/main, then fails at review.
		req1 := stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "implement", Run: `
git rebase origin/main
echo "post-rebase" >> feature.txt
git add feature.txt
git commit -m "Follow up after rebase"
`},
			Step{Name: "review", Run: `echo "review failed" >&2; exit 1`},
			Step{Name: "publish", Run: `echo "published" > "$MACHINIST_DIR/result.md"`},
		)
		res1, _ := run(t, req1)
		if res1.State != StateFailed || res1.FailedStep != "review" || res1.Checkpoint == nil {
			t.Fatalf("res1 = %+v", res1)
		}
		if res1.Checkpoint.BaseRef != "origin/HEAD" {
			t.Fatalf("BaseRef = %q, want origin/HEAD", res1.Checkpoint.BaseRef)
		}

		// Resume in a fresh workspace: checkout lands on old un-rebased origin/$MACHINIST_BRANCH,
		// and restoreCheckpoint resets to origin/HEAD before applying the rebased commits.
		req2 := stepsRequest(
			Step{Name: "checkout", Run: checkoutScript(bare)},
			Step{Name: "implement", Run: `exit 99`},
			Step{Name: "review", Run: `
test "$(git rev-list --count origin/HEAD..HEAD)" = "2"
test "$(cat upstream.txt)" = "upstream"
grep -q "branch feature" feature.txt
grep -q "post-rebase" feature.txt
`},
			Step{Name: "publish", Run: `printf 'Resumed rebased branch.\n' > "$MACHINIST_DIR/result.md"`},
		)
		req2.ResumeFromStep = "review"
		req2.Checkpoint = res1.Checkpoint

		res2, _ := run(t, req2)
		if res2.State != StateSucceeded || res2.Report == nil || res2.Report.Summary != "Resumed rebased branch." {
			t.Fatalf("res2 = %+v", res2)
		}
	})
}
