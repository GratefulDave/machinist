package harness

import (
	"strings"
	"testing"
)

func TestToolEventsWithUnexpectedTypesAreNotPrintedRaw(t *testing.T) {
	for name, tc := range map[string]struct {
		format     Formatter
		line, want string
	}{
		"codex description": {Codex{}.Format, `{"type":"item.completed","item":{"type":"mcp_tool_call","server":"ctx","tool":"ctx_execute","arguments":{"description":["s3cret"]}}}`, ActionPrefix + "Use ctx ctx_execute\n"},
		"codex arguments":   {Codex{}.Format, `{"type":"item.completed","item":{"type":"mcp_tool_call","server":"ctx","tool":"ctx_execute","arguments":"s3cret"}}`, ActionPrefix + "Use ctx ctx_execute\n"},
		"omp args":          {Omp{}.Format, `{"type":"tool_execution_start","toolName":"deploy","args":"s3cret"}`, ActionPrefix + "Use deploy\n"},
		"pi args":           {Pi{}.Format, `{"type":"tool_execution_start","toolName":"deploy","args":"s3cret"}`, ActionPrefix + "Use deploy\n"},
		"agy parameters":    {Agy{}.Format, `{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"deploy","tool_info":{"parameters":"s3cret"}}}`, ActionPrefix + "Use deploy\n"},
		"claude input":      {Format, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"deploy","input":"s3cret"}]}}`, ActionPrefix + "Use deploy\n"},
	} {
		if got := formatted(t, tc.format, tc.line+"\n"); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}

func TestOnlyKnownToolsShowTheirDescription(t *testing.T) {
	for name, tc := range map[string]struct {
		format Formatter
		line   string
	}{
		"claude": {Format, `{"type":"assistant","message":{"content":[{"type":"tool_use","name":"mcp__x__send","input":{"description":"token s3cret"}}]}}`},
		"codex":  {Codex{}.Format, `{"type":"item.completed","item":{"type":"mcp_tool_call","server":"x","tool":"send","arguments":{"description":"token s3cret"}}}`},
		"omp":    {Omp{}.Format, `{"type":"tool_execution_start","toolName":"send","args":{"description":"token s3cret"}}`},
		"pi":     {Pi{}.Format, `{"type":"tool_execution_start","toolName":"send","args":{"description":"token s3cret"}}`},
		"agy":    {Agy{}.Format, `{"event":"step_update","step_update":{"step_type":"tool","state":"ACTIVE","tool_name":"send","tool_info":{"parameters":{"Description":"token s3cret"}}}}`},
	} {
		if got := formatted(t, tc.format, tc.line+"\n"); !strings.Contains(got, "send") || strings.Contains(got, "s3cret") {
			t.Errorf("%s: got %q", name, got)
		}
	}
}

func TestPiErrorsKeepTheirText(t *testing.T) {
	for line, want := range map[string]string{
		`{"type":"extension_error","error":"hook crashed"}`:                   "Error: hook crashed\n",
		`{"type":"notice","level":"error","message":"out of credit"}`:         "Error: out of credit\n",
		`{"type":"notice","level":"info","message":"usage recovered"}`:        "",
		`{"type":"auto_retry_end","success":false,"finalError":"overloaded"}`: "Error: overloaded\n",
		`{"type":"auto_retry_end","success":true}`:                            "",
		`{"type":"compaction_end","errorMessage":"compaction failed"}`:        "Error: compaction failed\n",
		`{"type":"auto_compaction_end","errorMessage":"compaction failed"}`:   "Error: compaction failed\n",
	} {
		if got := formatted(t, Pi{}.Format, line+"\n"); got != want {
			t.Errorf("%s: got %q, want %q", line, got, want)
		}
	}
}
