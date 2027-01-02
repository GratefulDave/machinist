package harness

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func formatted(t *testing.T, format Formatter, stream string) string {
	t.Helper()
	var out bytes.Buffer
	if _, err := format(strings.NewReader(stream), &out, "/work", func(string, string) {}, nil); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

func TestSubagentHeartbeatsBecomeOccasionalLines(t *testing.T) {
	var stream strings.Builder
	for elapsed := 30; elapsed <= 90*60; elapsed += 30 {
		fmt.Fprintf(&stream, `{"type":"tool_progress","tool_use_id":"a","tool_name":"Agent","elapsed_time_seconds":%d,"heartbeat":true,"description":"Finish and test issue 1209"}`+"\n", elapsed)
	}
	stream.WriteString(`{"type":"tool_progress","tool_use_id":"b","tool_name":"Bash","elapsed_time_seconds":600}` + "\n")
	var want strings.Builder
	for _, minutes := range []int{5, 15, 30, 60, 90} {
		fmt.Fprintf(&want, "Subagent still working: Finish and test issue 1209 (%d min)\n", minutes)
	}
	if got := formatted(t, Format, stream.String()); got != want.String() {
		t.Fatalf("got:\n%s", got)
	}
}

func TestKnownEventsAreNotPrintedRaw(t *testing.T) {
	for name, tc := range map[string]struct {
		format Formatter
		types  []string
	}{
		"claude": {Format, []string{"tool_use_summary", "auth_status", "stream_event", "prompt_suggestion", "conversation_reset", "keep_alive", "control_request", "control_response", "control_cancel_request"}},
		"pi":     {Pi{}.Format, []string{"session", "agent_settled", "agent_pause", "auto_compaction_start", "auto_compaction_end", "compaction_start", "compaction_end", "auto_retry_start", "auto_retry_end", "queue_update", "entry_appended", "bash_execution_update", "session_info_changed", "thinking_level_changed", "model_changed", "goal_updated", "notice", "irc_message", "retry_fallback_applied", "retry_fallback_succeeded", "todo_reminder", "todo_updated", "ttsr_triggered", "ttsr_injection", "extension_error", "extension_ui_request", "extension_ui_response", "summarization_retry_scheduled", "summarization_retry_attempt_start", "summarization_retry_finished"}},
	} {
		for _, kind := range tc.types {
			if got := formatted(t, tc.format, `{"type":"`+kind+`"}`+"\n"); got != "" {
				t.Errorf("%s %s printed %q", name, kind, got)
			}
		}
	}
}

func TestToolActionsNameTheToolAndWhatItDoes(t *testing.T) {
	line := func(input string) string {
		return `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__plugin_context-mode_context-mode__ctx_execute","input":` + input + `}]}}` + "\n"
	}
	for input, want := range map[string]string{
		`{"description":"Count failures","code":"print(1)"}`: ActionPrefix + "Use ctx_execute: Count failures\n",
		`{"code":"print(1)\nprint(2)"}`:                      ActionPrefix + "Use ctx_execute\n",
		`{"command":"curl -H token:s3cret"}`:                 ActionPrefix + "Use ctx_execute\n",
		`{}`:                                                 ActionPrefix + "Use ctx_execute\n",
		`{"description":"` + strings.Repeat("x", 500) + `"}`: ActionPrefix + "Use ctx_execute: " + strings.Repeat("x", 159) + "…\n",
	} {
		if got := formatted(t, Format, line(input)); got != want {
			t.Errorf("%s: got %q, want %q", input, got, want)
		}
	}
}

func TestRunHidesTheUntrustedWorkspaceNotice(t *testing.T) {
	notice := `Ignoring 3 permissions.allow entries from .claude/settings.json: this workspace has not been trusted. Run Claude Code interactively here once.`
	var stdout, stderr bytes.Buffer
	script := "echo '" + notice + "' >&2; echo '" + notice + "'; echo real problem >&2; printf tail >&2"
	if _, err := Run(context.Background(), Format, Budget{}, []string{"sh", "-c", script}, strings.NewReader(""), &stdout, &stderr, ""); err != nil {
		t.Fatal(err)
	}
	if stdout.String() != "" || stderr.String() != "real problem\ntail" {
		t.Fatalf("stdout %q, stderr %q", stdout.String(), stderr.String())
	}
}

func TestRunMarksActivityForSwallowedOutput(t *testing.T) {
	directory := t.TempDir()
	var out bytes.Buffer
	before := time.Now().Add(-time.Second)
	script := `echo '{"type":"keep_alive"}'`
	if _, err := Run(context.Background(), Format, Budget{}, []string{"sh", "-c", script}, strings.NewReader(""), &out, &out, filepath.Join(directory, UsageFile)); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Join(directory, ActivityFile))
	if err != nil || info.ModTime().Before(before) || out.Len() != 0 {
		t.Fatalf("activity %v, out %q", err, out.String())
	}
}
