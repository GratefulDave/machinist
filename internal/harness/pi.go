package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"slices"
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
	// Message is a model's message, or the text of a notice.
	Message json.RawMessage `json:"message"`
	// Errors of extension_error, a failed auto_retry_end and compaction_end.
	Level        string `json:"level"`
	Error        any    `json:"error"`
	Success      *bool  `json:"success"`
	FinalError   string `json:"finalError"`
	ErrorMessage string `json:"errorMessage"`
}

type piMessage struct {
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
	return formatPiEvents(r, w, cwd, report, "Pi started")
}

func formatPiEvents(r io.Reader, w io.Writer, cwd string, report ModelReport, started string) (*Usage, error) {
	var usage *Usage
	turns := 0
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var e piEvent
		if !strings.HasPrefix(line, "{") || !decodeEvent([]byte(line), &e) || !piEvents[e.Type] {
			return nil, false
		}
		var message piMessage
		_ = decodeEvent(e.Message, &message)
		// Assistant messages name the provider and model that answered. omp,
		// run as a command, writes the same events.
		if message.Role == "assistant" && message.Model != "" {
			model := message.Model
			if message.Provider != "" {
				model = message.Provider + "/" + model
			}
			report(model, protocol.ModelReported)
		}
		failed := func(text string) ([]string, bool) {
			if text = firstLine(text, 200); text == "" {
				return nil, true
			}
			return []string{"Error: " + text}, true
		}
		switch e.Type {
		case "extension_error":
			text, _ := e.Error.(string)
			return failed(text)
		case "notice":
			var text string
			if e.Level == "error" && json.Unmarshal(e.Message, &text) == nil {
				return failed(text)
			}
		case "auto_retry_end":
			if e.Success != nil && !*e.Success {
				return failed(e.FinalError)
			}
		case "compaction_end", "auto_compaction_end":
			return failed(e.ErrorMessage)
		case "agent_start":
			return []string{started}, true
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
			if message.Role != "assistant" {
				return nil, true
			}
			u := message.Usage
			if usage == nil {
				usage = &Usage{}
			}
			usage.Tokens += u.Input + u.Output + u.CacheRead + u.CacheWrite
			usage.Cost += u.Cost.Total
			usage.Split.Input += u.Input
			usage.Split.CacheRead += u.CacheRead
			usage.Split.CacheWrite += u.CacheWrite
			usage.Split.Output += u.Output
			// One call can change model, and each has its own price.
			name := message.Model
			if name != "" && message.Provider != "" {
				name = message.Provider + "/" + name
			}
			i := slices.IndexFunc(usage.Unpriced, func(use protocol.TokenUse) bool { return use.Model == name })
			if i < 0 {
				i, usage.Unpriced = len(usage.Unpriced), append(usage.Unpriced, protocol.TokenUse{Model: name})
			}
			usage.Unpriced[i].Input += u.Input
			usage.Unpriced[i].CacheRead += u.CacheRead
			usage.Unpriced[i].CacheWrite += u.CacheWrite
			usage.Unpriced[i].Output += u.Output
			var lines []string
			for _, block := range message.Content {
				if text := strings.TrimSpace(block.Text); block.Type == "text" && text != "" {
					lines = append(lines, text)
				}
			}
			if message.StopReason == "error" && message.ErrorMessage != "" {
				lines = append(lines, "Stopped: "+firstLine(message.ErrorMessage, 200))
			}
			return lines, true
		}
		return nil, true
	})
	// A provider with no prices configured reports tokens and no cost.
	if usage != nil && usage.Cost == 0 && usage.Tokens > 0 {
		usage.CostUnknown = true
	}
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
	return toolUse(e.ToolName, text("description"))
}
