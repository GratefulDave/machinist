package runner

import (
	"bytes"
	"io"
	"os"
	"strings"
	"testing"
)

func TestExecuteUsesOnlyTheGivenEnvironment(t *testing.T) {
	t.Setenv("MACHINIST_PARENT_SECRET", "must-not-leak")
	var stdout bytes.Buffer
	_, err := Execute(t.Context(), Options{
		Environment:   []string{"PATH=" + os.Getenv("PATH"), "GH_TOKEN=for-the-agent", "GIT_CONFIG_COUNT=1"},
		Prompt:        testPrompt,
		Command:       Command{Name: "plan", Args: []string{"/bin/sh", "-c", "cat >/dev/null; env"}, Timeout: testTimeout},
		Directory:     newGitRepository(t),
		DataDirectory: t.TempDir(),
		Stdout:        &stdout,
		Stderr:        io.Discard,
	})
	if err != nil {
		t.Fatal(err)
	}
	output := stdout.String()
	if strings.Contains(output, "must-not-leak") {
		t.Fatalf("parent environment leaked: %s", output)
	}
	for _, want := range []string{"GH_TOKEN=for-the-agent", "GIT_CONFIG_COUNT=1", "MACHINIST_RUN_ID="} {
		if !strings.Contains(output, want) {
			t.Fatalf("missing %s in: %s", want, output)
		}
	}
}

func TestStepEnvironmentReservesCloudStageIdentity(t *testing.T) {
	options := WorkspaceOptions{
		Request: RunRequest{
			TicketID: "actual-job",
			RunID:    "actual-run",
			Vars:     map[string]string{"source_url": "https://github.com/owner/repo/issues/7"},
		},
		Environment: []string{
			"MACHINIST_AGENT=spoof",
			"MACHINIST_JOB_ID=spoof",
			"MACHINIST_RUN_ID=spoof",
			CloudLauncherEnv + "=spoof",
			CloudLeaseEnv + "=spoof",
			"MACHINIST_SOURCE_URL=spoof",
		},
	}
	env, err := stepEnvironment(options, Workspace{Control: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	joined := strings.Join(env, "\n")
	for _, expected := range []string{"MACHINIST_JOB_ID=actual-job", "MACHINIST_RUN_ID=actual-run", "MACHINIST_SOURCE_URL=https://github.com/owner/repo/issues/7"} {
		if !strings.Contains(joined, expected+"\n") && !strings.HasSuffix(joined, expected) {
			t.Fatalf("missing %q in %q", expected, joined)
		}
	}
	if strings.Contains(joined, "=spoof") {
		t.Fatalf("ambient runner identity leaked: %q", joined)
	}
	for _, name := range []string{"agent", "job_id", "run_id", "cloud_launcher", "cloud_lease_file"} {
		options.Request.Vars = map[string]string{name: "spoof"}
		if _, err := stepEnvironment(options, Workspace{Control: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "reserved var name") {
			t.Fatalf("var %q: want reservation error, got %v", name, err)
		}
	}
	options.Request.Vars = nil
	options.Request.Inputs = map[string]string{"source_url": "spoof"}
	if _, err := stepEnvironment(options, Workspace{Control: t.TempDir()}); err == nil || !strings.Contains(err.Error(), "invalid input name") {
		t.Fatalf("source_url input: want reservation error, got %v", err)
	}
}

func TestSanitizedEnvironmentRemovesRepositoryOverrides(t *testing.T) {
	joined := strings.Join(SanitizedEnvironment([]string{"PATH=/bin", "GIT_DIR=/other", "GIT_WORK_TREE=/other", "GIT_CONFIG_KEY_0=x", "GH_TOKEN=kept"}), "\n")
	if joined != "PATH=/bin\nGH_TOKEN=kept" {
		t.Fatalf("environment = %q", joined)
	}
}
