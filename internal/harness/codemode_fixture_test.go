package harness

import (
	"os"
	"testing"
)

// The fixture is a real "claude --print --output-format stream-json" run of
// Claude Code 2.1.355 in Code Mode, trimmed of identifiers. The stream reports
// the tool Code Mode ran inside REPL (its id starts toolu_cc_), not REPL itself.
func TestFormatsARecordedClaudeStream(t *testing.T) {
	body, err := os.ReadFile("testdata/claude_code_mode.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	want := "Claude Code started with claude-sonnet-5-6\n" + ActionPrefix + "Run echo hello\ndone\nFinished after 2 turns in 7s, $0.19\n"
	if got := formatted(t, Format, string(body)); got != want {
		t.Fatalf("got %q", got)
	}
}
