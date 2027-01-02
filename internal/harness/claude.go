package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Claude runs Claude Code headless and reads its stream-json output.
type Claude struct{}

func (Claude) Name() string { return "claude" }

func (Claude) Command(request Request) ([]string, string) {
	args := []string{"claude", "--print", "--verbose", "--output-format", "stream-json", "--dangerously-skip-permissions", "--append-system-prompt", request.System}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.Effort != "" {
		args = append(args, "--effort", request.Effort)
	}
	args, _ = CodeModeArgs(args) // these arguments carry no --settings
	return args, request.Prompt
}

// CloudCommand builds the argv for invoking the VM launcher (e.g.
// claude-cloud-run --machinist) with Claude's arguments, including --model and
// --effort when set.
func (Claude) CloudCommand(launcher string, request Request) ([]string, string) {
	args, stdin := (Claude{}).Command(request)
	return append([]string{launcher, "--machinist"}, args[1:]...), stdin
}

// CodeModeEnv turns on Claude Code's Code Mode. claude --print ignores it as a
// variable alone, so CodeModeArgs also passes it as a setting.
const CodeModeEnv = codeModeName + "=1"

const codeModeName = "CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"

// CodeModeArgs returns a claude command that runs in Code Mode, adding the
// setting to its --settings, if it has one. It is false when that value
// cannot be read, which leaves the command as given and Code Mode off.
func CodeModeArgs(args []string) ([]string, bool) {
	args = slices.Clone(args)
	for i := 1; i < len(args); i++ {
		if args[i] == "--settings" && i+1 < len(args) {
			value, ok := withCodeMode(args[i+1])
			args[i+1] = value
			return args, ok
		}
		if value, ok := strings.CutPrefix(args[i], "--settings="); ok {
			value, ok = withCodeMode(value)
			args[i] = "--settings=" + value
			return args, ok
		}
	}
	value, ok := withCodeMode("{}")
	return slices.Insert(args, 1, "--settings", value), ok
}

// withCodeMode adds Code Mode to a --settings value, which is JSON or the path
// of a JSON file. One it cannot read is left for claude to report.
func withCodeMode(value string) (string, bool) {
	body := []byte(value)
	if !strings.HasPrefix(strings.TrimSpace(value), "{") {
		var err error
		if body, err = os.ReadFile(value); err != nil {
			return value, false
		}
	}
	var settings map[string]any
	if json.Unmarshal(body, &settings) != nil || settings == nil {
		return value, false
	}
	env, _ := settings["env"].(map[string]any)
	if env == nil {
		env = map[string]any{}
	}
	env[codeModeName] = "1"
	settings["env"] = env
	merged, err := json.Marshal(settings)
	if err != nil {
		return value, false
	}
	return string(merged), true
}

func (Claude) Format(r io.Reader, w io.Writer, cwd string, report ModelReport, spent Spent) (*Usage, error) {
	return Format(r, w, cwd, report, spent)
}

// claudeEvents are the event types Claude Code's stream-json writes. A JSON
// line of any other type is not Claude Code's, so it passes through.
var claudeEvents = map[string]bool{
	"system": true, "assistant": true, "user": true, "result": true, "rate_limit_event": true,
	"tool_progress": true, "tool_use_summary": true, "auth_status": true, "stream_event": true,
	"prompt_suggestion": true, "conversation_reset": true, "keep_alive": true,
	"control_request": true, "control_response": true, "control_cancel_request": true,
}

type event struct {
	Type          string `json:"type"`
	Subtype       string `json:"subtype"`
	Model         string `json:"model"`
	Effort        string `json:"effort"`
	ParentToolUse string `json:"parent_tool_use_id"`
	Message       struct {
		ID      string      `json:"id"`
		Model   string      `json:"model"`
		Content []block     `json:"content"`
		Usage   claudeUsage `json:"usage"`
	} `json:"message"`
	IsError    bool        `json:"is_error"`
	NumTurns   int         `json:"num_turns"`
	DurationMS int64       `json:"duration_ms"`
	TotalCost  *float64    `json:"total_cost_usd"`
	Usage      claudeUsage `json:"usage"`
	RateLimit  struct {
		Status      string  `json:"status"`
		ResetsAt    int64   `json:"resetsAt"`
		Type        string  `json:"rateLimitType"`
		Utilization float64 `json:"utilization"`
	} `json:"rate_limit_info"`
	ToolUseID   string  `json:"tool_use_id"`
	ToolName    string  `json:"tool_name"`
	Elapsed     float64 `json:"elapsed_time_seconds"`
	Description string  `json:"description"`
}

type claudeUsage struct {
	Input         int64 `json:"input_tokens"`
	Output        int64 `json:"output_tokens"`
	CacheCreation int64 `json:"cache_creation_input_tokens"`
	CacheRead     int64 `json:"cache_read_input_tokens"`
}

type block struct {
	Type    string          `json:"type"`
	Text    string          `json:"text"`
	Name    string          `json:"name"`
	Input   map[string]any  `json:"input"`
	Content json.RawMessage `json:"content"`
	IsError bool            `json:"is_error"`
}

// Format copies Claude Code's stream-json output from r to w as readable
// lines. cwd shortens file paths in actions.
func Format(r io.Reader, w io.Writer, cwd string, report ModelReport, spent Spent) (*Usage, error) {
	var usage *Usage
	// Each message's usage by its ID: Claude Code writes one message as several
	// events that repeat it. Subagents' messages count too.
	messages := map[string]claudeUsage{}
	var running Split
	// next is the minute at which each subagent is next reported.
	next := map[string]int{}
	var initialModel, resolvedModel, effort string
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var parsed event
		if !decodeEvent([]byte(line), &parsed) || !claudeEvents[parsed.Type] {
			return nil, false
		}
		if parsed.Type == "system" && parsed.Subtype == "init" {
			initialModel = parsed.Model
			effort = parsed.Effort
			if initialModel != "" {
				report(initialModel, protocol.ModelReported)
			}
		}
		if parsed.Type == "assistant" && parsed.ParentToolUse == "" {
			if model := parsed.Message.Model; model != "" && model != "<synthetic>" {
				resolvedModel = model
				report(model, protocol.ModelReported)
			}
		}
		if parsed.Type == "assistant" && parsed.Message.ID != "" && spent != nil {
			seen, u := messages[parsed.Message.ID], parsed.Message.Usage
			u = claudeUsage{max(seen.Input, u.Input), max(seen.Output, u.Output), max(seen.CacheCreation, u.CacheCreation), max(seen.CacheRead, u.CacheRead)}
			messages[parsed.Message.ID] = u
			running.Input += u.Input - seen.Input
			running.Output += u.Output - seen.Output
			running.CacheWrite += u.CacheCreation - seen.CacheCreation
			running.CacheRead += u.CacheRead - seen.CacheRead
			tokens := running.Input + running.Output + running.CacheWrite + running.CacheRead
			spent(Usage{Tokens: tokens, CostUnknown: tokens > 0, Split: running})
		}
		if parsed.Type == "result" {
			u := parsed.Usage
			usage = &Usage{Tokens: u.Input + u.Output + u.CacheCreation + u.CacheRead}
			if parsed.TotalCost != nil {
				usage.Cost = *parsed.TotalCost
			} else {
				usage.CostUnknown = usage.Tokens > 0
			}
		}
		if parsed.Type == "tool_progress" {
			return subagentProgress(parsed, next), true
		}
		return describe(parsed, cwd), true
	})
	if resolvedModel == "" {
		resolvedModel = initialModel
	}
	return withExecution(usage, resolvedModel, effort), err
}

func describe(e event, cwd string) []string {
	switch e.Type {
	case "system":
		if e.Subtype == "init" && e.Model != "" {
			return []string{"Claude Code started with " + e.Model}
		}
	case "assistant":
		var lines []string
		for _, b := range e.Message.Content {
			switch b.Type {
			case "text":
				if text := strings.TrimSpace(b.Text); text != "" {
					lines = append(lines, text)
				}
			case "tool_use":
				lines = append(lines, ActionPrefix+action(b, cwd))
			}
		}
		return lines
	case "user":
		var lines []string
		for _, b := range e.Message.Content {
			if b.Type == "tool_result" && b.IsError {
				lines = append(lines, "  failed: "+firstLine(resultText(b.Content), 200))
			}
		}
		return lines
	case "rate_limit_event":
		return rateLimit(e)
	case "result":
		summary := fmt.Sprintf("Finished after %d turns in %s", e.NumTurns, (time.Duration(e.DurationMS) * time.Millisecond).Round(time.Second))
		if e.TotalCost != nil && *e.TotalCost > 0 {
			summary += fmt.Sprintf(", $%.2f", *e.TotalCost)
		}
		if e.IsError {
			summary = "Stopped (" + e.Subtype + ") after " + strings.TrimPrefix(summary, "Finished after ")
		}
		return []string{summary}
	}
	return nil
}

// subagentProgress says a subagent is still working after 5, 15 and 30
// minutes, then every 30. Claude Code's heartbeats come every 30 seconds.
func subagentProgress(e event, next map[string]int) []string {
	if e.ToolName != "Agent" && e.ToolName != "Task" {
		return nil
	}
	due := func(minutes int) int {
		switch {
		case minutes < 5:
			return 5
		case minutes < 15:
			return 15
		}
		return (minutes/30 + 1) * 30
	}
	minutes := int(e.Elapsed) / 60
	at, seen := next[e.ToolUseID]
	if !seen {
		at = 5
	}
	if minutes < at {
		return nil
	}
	next[e.ToolUseID] = due(minutes)
	work := firstLine(e.Description, 120)
	if work == "" {
		work = "no description"
	}
	return []string{fmt.Sprintf("Subagent still working: %s (%d min)", work, minutes)}
}

// rateLimit says when Claude Code is near or over its rate limit. Within the
// limit, which it reports often, it says nothing.
func rateLimit(e event) []string {
	limit := "the rate limit"
	if e.RateLimit.Type != "" {
		limit = "the " + strings.ReplaceAll(e.RateLimit.Type, "_", "-") + " rate limit"
	}
	switch e.RateLimit.Status {
	case "allowed_warning":
		notice := "Near " + limit
		if e.RateLimit.Utilization > 0 {
			notice += fmt.Sprintf(" (%.0f%% used)", e.RateLimit.Utilization*100)
		}
		return []string{notice}
	case "rejected":
		notice := "Hit " + limit
		if e.RateLimit.ResetsAt > 0 {
			notice += ", resets at " + time.Unix(e.RateLimit.ResetsAt, 0).UTC().Format("2006-01-02 15:04 UTC")
		}
		return []string{notice}
	}
	return nil
}

// action names one tool call in a few words: the command it ran, the file it
// touched or what it searched for.
func action(b block, cwd string) string {
	text := func(key string) string {
		value, _ := b.Input[key].(string)
		return value
	}
	path := func() string {
		file := text("file_path")
		if file == "" {
			file = text("notebook_path")
		}
		return relative(cwd, file)
	}
	switch b.Name {
	case "Bash":
		return "Run " + firstLine(text("command"), 160)
	case "Read":
		return "Read " + path()
	case "Edit", "MultiEdit":
		return "Edit " + path()
	case "Write":
		return "Write " + path()
	case "NotebookEdit":
		return "Edit " + path()
	case "Grep":
		return "Search for " + firstLine(text("pattern"), 120)
	case "Glob":
		return "Find " + firstLine(text("pattern"), 120)
	case "WebFetch":
		return "Fetch " + text("url")
	case "WebSearch":
		return "Search the web for " + firstLine(text("query"), 120)
	case "Task", "Agent":
		return "Start a subagent: " + firstLine(text("description"), 120)
	case "TodoWrite":
		return "Update the plan"
	}
	return toolUse(b.Name, text("description"))
}

// describedTools are the tools whose description is safe to show: the agent
// writes it to say what its code does.
var describedTools = map[string]bool{"ctx_execute": true, "ctx_execute_file": true, "ctx_batch_execute": true, "REPL": true, "Monitor": true}

// toolUse names another tool by the last part of its name, with its shortened
// description when it is one of describedTools. Arguments of any other tool,
// and code or commands, can hold secrets, so they are never shown.
func toolUse(name, description string) string {
	if at := strings.LastIndex(name, "__"); at >= 0 {
		name = name[at+2:]
	}
	if line := firstLine(description, 160); line != "" && describedTools[name] {
		return "Use " + name + ": " + line
	}
	return "Use " + name
}

// resultText reads a tool result, which is a string or a list of text blocks.
func resultText(raw json.RawMessage) string {
	var text string
	if json.Unmarshal(raw, &text) == nil {
		return text
	}
	var blocks []block
	if json.Unmarshal(raw, &blocks) == nil {
		parts := make([]string, 0, len(blocks))
		for _, b := range blocks {
			parts = append(parts, b.Text)
		}
		return strings.Join(parts, "\n")
	}
	return ""
}
