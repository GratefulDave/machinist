package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/runner"
)

// A step's max_tokens goes through the runner, its environment, machinist agent
// and each harness's parser. The fake agents hang after passing the budget, so
// the step ends in time only if the agent and its child are killed.
func TestStepStopsAtItsTokenBudget(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	claude := func(id, parent string, output int) string {
		return fmt.Sprintf(`echo '{"type":"assistant","parent_tool_use_id":%s,"message":{"id":"%s","usage":{"input_tokens":10,"output_tokens":%d,"cache_creation_input_tokens":5,"cache_read_input_tokens":5}}}'`, parent, id, output)
	}
	pi := func(id string) string {
		return fmt.Sprintf(`echo '{"type":"message_end","message":{"role":"assistant","responseId":"%s","usage":{"input":40,"output":10,"cacheRead":5,"cacheWrite":5}}}'`, id)
	}
	cases := map[string]struct {
		agent string
		used  int64
	}{
		// One message written twice counts once, and a subagent's counts.
		"claude": {strings.Join([]string{claude("m1", "null", 40), claude("m1", "null", 40), claude("m2", `"toolu_1"`, 10), claude("m3", "null", 10), "sleep 30"}, "\n"), 120},
		"pi":     {strings.Join([]string{pi("r1"), pi("r1"), pi("r2"), "sleep 30"}, "\n"), 120},
		// Codex reports usage only when its turn ends.
		"codex": {`echo '{"type":"turn.completed","usage":{"input_tokens":100,"output_tokens":20}}'`, 120},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			result, ran, took := runBudgetedStep(t, testBinary, "harness: "+name, name, tc.agent)
			if took > 20*time.Second {
				t.Fatalf("the agent was not killed: the run took %s", took)
			}
			want := "step implement: max_tokens budget of 100 reached: the step used 120 tokens"
			if result.State != runner.StateFailed || result.FailedStep != "implement" || result.Error != want {
				t.Fatalf("state %s, step %q, error %q", result.State, result.FailedStep, result.Error)
			}
			if stage := result.Stages[1]; stage.Tokens == nil || *stage.Tokens != tc.used {
				t.Fatalf("partial usage = %+v", stage)
			}
			if result.Checkpoint == nil || result.Checkpoint.FailedStep != "implement" {
				t.Fatalf("checkpoint = %+v", result.Checkpoint)
			}
			if ran != "run\n" {
				t.Fatalf("agent runs = %q; a spent budget starts no more", ran)
			}
		})
	}
}

// A Claude Cloud agent stopped at the budget would lose its session's work, so
// it does not start under one.
func TestClaudeCloudAgentDoesNotStartUnderATokenBudget(t *testing.T) {
	testBinary, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	result, ran, _ := runBudgetedStep(t, testBinary, "harness: claude\ncommand: claude-cloud-stage.sh", "claude-cloud-stage.sh", "exit 0")
	if result.State != runner.StateFailed || !strings.Contains(result.Error, "max_tokens is not supported on Claude Cloud") || ran != "" {
		t.Fatalf("state %s, error %q, agent runs %q", result.State, result.Error, ran)
	}
	if result.Checkpoint == nil {
		t.Fatal("the refused step kept no checkpoint")
	}
}

// runBudgetedStep runs a step with max_tokens 100 whose script runs the agent
// twice, ignoring its failures. program is a fake that the agent file names and
// that runs script. It returns what the fake logged for each start.
func runBudgetedStep(t *testing.T, testBinary, frontMatter, program, script string) (runner.RunResult, string, time.Duration) {
	t.Helper()
	binDir := t.TempDir()
	invocations := filepath.Join(t.TempDir(), "invocations")
	writeBin := func(name, body string) {
		if err := os.WriteFile(filepath.Join(binDir, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	writeBin("machinist", fmt.Sprintf(`exec env MACHINIST_TEST_CLI=1 %q -test.run=^TestMachinistAgentHelper$ -- "$@"`, testBinary))
	writeBin(program, fmt.Sprintf("echo run >> %q\n%s", invocations, script))
	request := runner.RunRequest{
		RunID: "run_0123456789abcdef01234567", TicketID: "t_1", Preset: "neon", Repository: "owner/repo", Branch: "machinist/t_1",
		Prompt: "Add feature X.",
		Files:  map[string]string{"agents/implement.md": "---\n" + frontMatter + "\n---\nImplement.\n"},
		Steps: []runner.Step{
			{Name: "checkout", Run: "git init -q -b machinist/t_1 . && git -c user.name=t -c user.email=t@example.com commit -q --allow-empty -m init"},
			// The script ignores the agent's failure and tries another, then fails.
			{Name: "implement", Run: "machinist agent implement || true\nmachinist agent implement", MaxTokens: 100},
		},
		TimeoutMillis: time.Minute.Milliseconds(), GitName: "bot", GitEmail: "bot@example.com",
	}
	root := t.TempDir()
	workspace, err := runner.PrepareWorkspace(runner.WorkspaceOptions{
		Request: request, Root: root, GitHubToken: "token", Home: filepath.Join(root, "home"),
		Environment: []string{"PATH=" + binDir + string(os.PathListSeparator) + os.Getenv("PATH")},
	})
	if err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	result := runner.RunSteps(t.Context(), request, workspace, t.TempDir())
	ran, _ := os.ReadFile(invocations)
	return result, string(ran), time.Since(started)
}

func TestStepBudgetRefusesAnUnreadableValue(t *testing.T) {
	for _, value := range []string{"lots", "0", "-1"} {
		t.Setenv("MACHINIST_MAX_TOKENS", value)
		if budget, err := stepBudget("claude"); err == nil {
			t.Errorf("%q gave budget %d", value, budget.Max)
		}
	}
}
