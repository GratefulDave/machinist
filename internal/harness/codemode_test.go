package harness

import (
	"slices"
	"strings"
	"testing"
)

const codeModeValue = `{"env":{"CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":"1"}}`

func TestCodeModeArgs(t *testing.T) {
	if args, _ := (Claude{}).Command(Request{}); !slices.Contains(args, codeModeValue) {
		t.Errorf("no code mode in %v", args)
	}
	merged := `{"env":{"A":"b","CLAUDE_CODE_EXPERIMENTAL_CODE_MODE":"1"},"model":"opus"}`
	for _, tc := range []struct{ in, want []string }{
		{[]string{"claude", "-p"}, []string{"claude", "--settings", codeModeValue, "-p"}},
		{[]string{"claude", "--settings", `{"env":{"A":"b"},"model":"opus"}`}, []string{"claude", "--settings", merged}},
		{[]string{"claude", `--settings={"env":{"A":"b"},"model":"opus"}`}, []string{"claude", "--settings=" + merged}},
	} {
		if got, on := CodeModeArgs(tc.in); !on || !slices.Equal(got, tc.want) {
			t.Errorf("%v: got %v, on %v", tc.in, got, on)
		}
	}
	unreadable := []string{"claude", "--settings", "/no/such/settings.json"}
	if got, on := CodeModeArgs(unreadable); on || !slices.Equal(got, unreadable) {
		t.Errorf("unreadable settings: got %v, on %v", got, on)
	}
}

func TestREPLShowsItsDescriptionNotItsCode(t *testing.T) {
	line := `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"REPL","input":{"description":"Run the tests","code":"token='s3cret'"}}]}}`
	got := formatted(t, Format, line+"\n")
	if got != ActionPrefix+"Use REPL: Run the tests\n" || strings.Contains(got, "s3cret") {
		t.Fatalf("got %q", got)
	}
}
