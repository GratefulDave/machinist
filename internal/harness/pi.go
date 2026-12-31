package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Pi runs the Pi coding agent in print mode and reads its --mode json events.
// The task is the last argument, since Pi reads its message from the command
// line.
type Pi struct{}

func (Pi) Name() string { return "pi" }

func (Pi) Command(request Request) ([]string, string) {
	args := []string{"pi", "--print", "--mode", "json", "--no-session", "--append-system-prompt", request.System}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	return append(args, "--", request.Prompt), ""
}

type piEvent struct {
	Type     string         `json:"type"`
	ToolName string         `json:"toolName"`
	Args     map[string]any `json:"args"`
	IsError  bool           `json:"isError"`
	Message  struct {
		Role     string `json:"role"`
		Provider string `json:"provider"`
		Model    string `json:"model"`
		Content  []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		Usage struct {
			Input      int64 `json:"input"`
			Output     int64 `json:"output"`
			CacheRead  int64 `json:"cacheRead"`
			CacheWrite int64 `json:"cacheWrite"`
			Cost       struct {
				Total float64 `json:"total"`
			} `json:"cost"`
		} `json:"usage"`
		StopReason   string `json:"stopReason"`
		ErrorMessage string `json:"errorMessage"`
	} `json:"message"`
}

var piEvents = map[string]bool{"agent_start": true, "agent_end": true, "turn_start": true, "turn_end": true, "message_start": true, "message_update": true, "message_end": true, "tool_execution_start": true, "tool_execution_update": true, "tool_execution_end": true,
	// Session bookkeeping of Pi and omp, which says nothing to a reader.
	"session": true, "session_info_changed": true, "agent_settled": true, "agent_pause": true, "queue_update": true, "entry_appended": true,
	"bash_execution_update": true, "thinking_level_changed": true, "model_changed": true, "goal_updated": true, "notice": true, "irc_message": true,
	"compaction_start": true, "compaction_end": true, "auto_compaction_start": true, "auto_compaction_end": true,
	"auto_retry_start": true, "auto_retry_end": true, "retry_fallback_applied": true, "retry_fallback_succeeded": true,
	"summarization_retry_scheduled": true, "summarization_retry_attempt_start": true, "summarization_retry_finished": true,
	"todo_reminder": true, "todo_updated": true, "ttsr_triggered": true, "ttsr_injection": true,
	"extension_error": true, "extension_ui_request": true, "extension_ui_response": true}

// Format copies Pi's JSON events from r to w as readable lines.
func (Pi) Format(r io.Reader, w io.Writer, cwd string, report ModelReport) (*Usage, error) {
	var usage *Usage
	turns := 0
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var e piEvent
		if !strings.HasPrefix(line, "{") || json.Unmarshal([]byte(line), &e) != nil || !piEvents[e.Type] {
			return nil, false
		}
		// Assistant messages name the provider and model that answered. omp,
		// run as a command, writes the same events.
		if e.Message.Role == "assistant" && e.Message.Model != "" {
			model := e.Message.Model
			if e.Message.Provider != "" {
				model = e.Message.Provider + "/" + model
			}
			report(model, protocol.ModelReported)
		}
		switch e.Type {
		case "agent_start":
			return []string{"Pi started"}, true
		case "agent_end":
			return []string{fmt.Sprintf("Finished after %d turns", turns)}, true
		case "turn_end":
			turns++
		case "tool_execution_start":
			return []string{ActionPrefix + piAction(e, cwd)}, true
		case "tool_execution_end":
			if e.IsError {
				return []string{"  failed: " + e.ToolName}, true
			}
		case "message_end":
			if e.Message.Role != "assistant" {
				return nil, true
			}
			u := e.Message.Usage
			if usage == nil {
				usage = &Usage{}
			}
			usage.Tokens += u.Input + u.Output + u.CacheRead + u.CacheWrite
			usage.Cost += u.Cost.Total
			var lines []string
			for _, block := range e.Message.Content {
				if text := strings.TrimSpace(block.Text); block.Type == "text" && text != "" {
					lines = append(lines, text)
				}
			}
			if e.Message.StopReason == "error" && e.Message.ErrorMessage != "" {
				lines = append(lines, "Stopped: "+firstLine(e.Message.ErrorMessage, 200))
			}
			return lines, true
		}
		return nil, true
	})
	return usage, err
}

func piAction(e piEvent, cwd string) string {
	text := func(key string) string {
		value, _ := e.Args[key].(string)
		return value
	}
	switch e.ToolName {
	case "bash":
		return "Run " + firstLine(text("command"), 160)
	case "read":
		return "Read " + relative(cwd, text("path"))
	case "edit":
		return "Edit " + relative(cwd, text("path"))
	case "write":
		return "Write " + relative(cwd, text("path"))
	case "grep":
		return "Search for " + firstLine(text("pattern"), 120)
	case "find", "ls":
		return "Find " + firstLine(text("pattern")+text("path"), 120)
	}
	return toolUse(e.ToolName, text("description"), text("code"), text("command"))
}
