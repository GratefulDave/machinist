package harness

import (
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Agy runs Google's Antigravity CLI in print mode and reads its stream-json
// events. agy has no system prompt flag, so the instructions come first in the
// prompt, then the task, as with Codex. The prompt is the value of --print.
// LogFile, when set, is where agy writes its log, which names the model it
// chose; its events do not.
type Agy struct{ LogFile string }

func (Agy) Name() string { return "agy" }

func (Agy) Command(request Request) ([]string, string) {
	args := []string{"agy", "--print", request.System + "\n\n# The task\n\n" + request.Prompt, "--output-format", "stream-json", "--dangerously-skip-permissions"}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.LogFile != "" {
		args = append(args, "--log-file", request.LogFile)
	}
	return args, ""
}

// agyEvent is one line of agy's stream-json output: an init, a step update or
// the result. Each names its kind in "event", not "type".
type agyEvent struct {
	Event string `json:"event"`
	Init  struct {
		Model string `json:"model"`
	} `json:"init"`
	Step struct {
		Index     int       `json:"step_index"`
		State     string    `json:"state"`
		Type      string    `json:"step_type"`
		TextDelta string    `json:"text_delta"`
		ToolName  string    `json:"tool_name"`
		Error     string    `json:"error"`
		Usage     *agyUsage `json:"usage"`
		ToolInfo  struct {
			Parameters map[string]any `json:"parameters"`
			Output     string         `json:"output"`
		} `json:"tool_info"`
	} `json:"step_update"`
	Result struct {
		Status   string    `json:"status"`
		Error    any       `json:"error"`
		NumTurns int       `json:"num_turns"`
		Usage    *agyUsage `json:"usage"`
	} `json:"result"`
}

// agyUsage is what agy reports spending. total_tokens is input plus output;
// cache reads are counted apart, so they are added here, as for the other
// harnesses. agy reports no cost.
type agyUsage struct {
	TotalTokens     int64 `json:"total_tokens"`
	CacheReadTokens int64 `json:"cache_read_tokens"`
	InputTokens     int64 `json:"input_tokens"`
	OutputTokens    int64 `json:"output_tokens"`
}

var agyEvents = map[string]bool{"init": true, "step_update": true, "result": true}

// agyExit finds the exit code in a run_command result, which agy writes as
// "Command exited with code N."
var agyExit = regexp.MustCompile(`exited with code (-?\d+)`)

// Format copies agy's stream-json events from r to w as readable lines. The
// agent's text arrives in pieces across a step's updates, so it is written
// when the step is done.
func (a Agy) Format(r io.Reader, w io.Writer, cwd string, report ModelReport, _ Spent) (*Usage, error) {
	var usage *Usage
	var model string
	var looked time.Time
	var text strings.Builder
	var initModel string
	found := func(name string) {
		if name != "" && name != model {
			model = name
			report(name, protocol.ModelReported)
		}
	}
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var e agyEvent
		if !strings.HasPrefix(line, "{") || !decodeEvent([]byte(line), &e) || !agyEvents[e.Event] {
			return nil, false
		}
		switch e.Event {
		case "init":
			initModel = e.Init.Model
			found(initModel)
			if e.Init.Model != "" {
				return []string{"Antigravity started with " + e.Init.Model}, true
			}
			return []string{"Antigravity started"}, true
		case "step_update":
			if model == "" && time.Since(looked) >= modelLookInterval {
				looked = time.Now()
				found(a.loggedModel())
			}
			step := e.Step
			switch step.Type {
			case "agent_response":
				text.WriteString(step.TextDelta)
				if step.State != "DONE" {
					return nil, true
				}
				said := strings.TrimSpace(text.String())
				text.Reset()
				if said == "" {
					return nil, true
				}
				return []string{said}, true
			case "tool":
				if step.State == "ACTIVE" {
					return []string{ActionPrefix + agyAction(step.ToolName, step.ToolInfo.Parameters, cwd)}, true
				}
				if match := agyExit.FindStringSubmatch(step.ToolInfo.Output); match != nil && match[1] != "0" {
					return []string{"  failed with status " + match[1]}, true
				}
				if step.State != "DONE" && step.State != "" {
					return []string{"  " + strings.ToLower(step.State) + ": " + step.ToolName}, true
				}
			}
			if step.Error != "" {
				return []string{"Error: " + firstLine(step.Error, 200)}, true
			}
			return nil, true
		case "result":
			if e.Result.Usage != nil {
				u := e.Result.Usage
				// agy's input count leaves out cache reads, and its output count
				// includes thinking.
				usage = &Usage{Tokens: u.TotalTokens + u.CacheReadTokens, CostUnknown: true,
					Split: Split{Input: u.InputTokens, CacheRead: u.CacheReadTokens, Output: u.OutputTokens}}
			}
			if e.Result.Status != "SUCCESS" {
				return []string{"Stopped: " + firstLine(agyError(e), 200)}, true
			}
			return []string{fmt.Sprintf("Finished after %d turns", e.Result.NumTurns)}, true
		}
		return nil, true
	})
	// A run cut off mid-answer still shows what the agent had said.
	if said := strings.TrimSpace(text.String()); err == nil && said != "" {
		_, err = fmt.Fprintln(w, unlinkFiles(cwd, said))
	}
	// The log names the model in use last, after any fallback. It drops the
	// version that the price list needs, so init's name stands for its family.
	if label := a.loggedModel(); !sameFamily(label, initModel) {
		found(label)
	}
	if model == "" {
		report(agyConfiguredModel(), protocol.ModelFromSettings)
	}
	return withExecution(usage, model, ""), err
}

// sameFamily reports whether each word of a log label, its effort aside, is in
// the model id: "Gemini Neon (High)" names the family of gemini-4-neon-high.
func sameFamily(label, id string) bool {
	name, _, _ := strings.Cut(strings.ToLower(label), "(")
	parts := strings.Split(strings.ToLower(id), "-")
	for _, word := range strings.Fields(name) {
		if !slices.Contains(parts, word) {
			return false
		}
	}
	return name != ""
}

var agyLogModel = regexp.MustCompile(`Propagating selected model override to backend: label="([^"]+)"`)

// loggedModel is the last model agy's log says it selected.
func (a Agy) loggedModel() string {
	if a.LogFile == "" {
		return ""
	}
	data, err := os.ReadFile(a.LogFile)
	if err != nil {
		return ""
	}
	matches := agyLogModel.FindAllSubmatch(data, -1)
	if len(matches) == 0 {
		return ""
	}
	return string(matches[len(matches)-1][1])
}

// agyConfiguredModel is the model in agy's settings file.
func agyConfiguredModel() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	data, err := os.ReadFile(filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"))
	if err != nil {
		return ""
	}
	var settings struct {
		Model string `json:"model"`
	}
	_ = json.Unmarshal(data, &settings)
	return settings.Model
}

// agyError finds the words of a failed result, which may be a string or an
// object with a message.
func agyError(e agyEvent) string {
	switch value := e.Result.Error.(type) {
	case string:
		if value != "" {
			return value
		}
	case map[string]any:
		if message, ok := value["message"].(string); ok {
			return message
		}
	}
	return strings.ToLower(e.Result.Status)
}

func agyAction(tool string, parameters map[string]any, cwd string) string {
	text := func(keys ...string) string {
		for _, key := range keys {
			if value, ok := parameters[key].(string); ok && value != "" {
				return value
			}
		}
		return ""
	}
	file := text("AbsolutePath", "TargetFile", "File", "file_path", "path")
	switch tool {
	case "run_command":
		return "Run " + firstLine(text("CommandLine", "command"), 160)
	case "view_file":
		return "Read " + relative(cwd, file)
	case "write_to_file":
		return "Write " + relative(cwd, file)
	case "replace_file_content", "multi_replace_file_content", "sed_file":
		return "Edit " + relative(cwd, file)
	case "grep_search", "find_by_name", "search_web":
		return "Search for " + firstLine(text("Query", "Pattern", "SearchPath", "query"), 120)
	case "list_dir":
		return "List " + relative(cwd, text("DirectoryPath", "path"))
	case "read_url_content", "open_browser_url":
		return "Open " + firstLine(text("Url", "url"), 120)
	}
	return toolUse(tool, text("description", "Description"))
}
