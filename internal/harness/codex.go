package harness

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// Codex runs OpenAI's Codex CLI with codex exec and reads its --json events.
// Codex has no separate system prompt, so the instructions come first in the
// message, then the task.
type Codex struct{}

const codexWorkspaceWrite = "workspace-write"

func (Codex) Name() string { return "codex" }

func (Codex) Command(request Request) ([]string, string) {
	args := []string{"codex", "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox"}
	if request.CodexWorkspaceWrite {
		args = []string{"codex", "-a", "never", "exec", "--json", "--skip-git-repo-check", "--sandbox", codexWorkspaceWrite}
	}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.Effort != "" {
		args = append(args, "--effort", request.Effort)
	}
	args = append(args, "-")
	return args, request.System + "\n\n# The task\n\n" + request.Prompt
}

type codexEvent struct {
	Type     string `json:"type"`
	ThreadID string `json:"thread_id"`
	Message  string `json:"message"`
	Item     struct {
		Type     string `json:"type"`
		Text     string `json:"text"`
		Command  string `json:"command"`
		ExitCode *int   `json:"exit_code"`
		Status   string `json:"status"`
		Query    string `json:"query"`
		Changes  []struct {
			Path string `json:"path"`
			Kind string `json:"kind"`
		} `json:"changes"`
		Server string `json:"server"`
		Tool   string `json:"tool"`
		// Arguments are an MCP tool call's, in whatever shape it takes.
		Arguments json.RawMessage `json:"arguments"`
	} `json:"item"`
	Usage struct {
		Input       int64 `json:"input_tokens"`
		CachedInput int64 `json:"cached_input_tokens"`
		CacheWrite  int64 `json:"cache_write_input_tokens"`
		Output      int64 `json:"output_tokens"`
	} `json:"usage"`
	Error struct {
		Message string `json:"message"`
	} `json:"error"`
}

var codexEvents = map[string]bool{"thread.started": true, "turn.started": true, "turn.completed": true, "turn.failed": true, "item.started": true, "item.updated": true, "item.completed": true, "error": true}

// Format copies Codex's JSON events from r to w as readable lines. Codex
// reports tokens but not cost, so the usage has no cost.
func (Codex) Format(r io.Reader, w io.Writer, cwd string, report ModelReport, _ Spent) (*Usage, error) {
	var usage *Usage
	turns := 0
	var thread, model string
	var looked time.Time
	findModel := func() {
		if model == "" && thread != "" && time.Since(looked) >= modelLookInterval {
			looked = time.Now()
			if model = codexSessionModel(thread); model != "" {
				report(model, protocol.ModelReported)
			}
		}
	}
	err := eachLine(r, w, cwd, func(line string) ([]string, bool) {
		var e codexEvent
		if !strings.HasPrefix(line, "{") || !decodeEvent([]byte(line), &e) || !codexEvents[e.Type] {
			return nil, false
		}
		findModel()
		switch e.Type {
		case "thread.started":
			thread = e.ThreadID
			return []string{"Codex started"}, true
		case "turn.completed":
			turns++
			if usage == nil {
				usage = &Usage{CostUnknown: true}
			}
			usage.Tokens += e.Usage.Input + e.Usage.Output
			// Codex's input count includes the cache reads and writes.
			usage.Split.Input += max(e.Usage.Input-e.Usage.CachedInput-e.Usage.CacheWrite, 0)
			usage.Split.CacheWrite += e.Usage.CacheWrite
			usage.Split.CacheRead += e.Usage.CachedInput
			usage.Split.Output += e.Usage.Output
			return []string{fmt.Sprintf("Finished turn %d", turns)}, true
		case "turn.failed":
			return []string{"Stopped: " + firstLine(e.Error.Message, 200)}, true
		case "error":
			return []string{"Error: " + firstLine(e.Message, 200)}, true
		case "item.started":
			if e.Item.Type == "command_execution" {
				return []string{ActionPrefix + "Run " + firstLine(e.Item.Command, 160)}, true
			}
		case "item.completed":
			switch e.Item.Type {
			case "agent_message":
				if text := strings.TrimSpace(e.Item.Text); text != "" {
					return []string{text}, true
				}
			case "command_execution":
				if e.Item.ExitCode != nil && *e.Item.ExitCode != 0 {
					return []string{fmt.Sprintf("  failed with status %d", *e.Item.ExitCode)}, true
				}
				if e.Item.Status == "failed" {
					return []string{ActionPrefix + "Command failed: " + firstLine(e.Item.Command, 160)}, true
				}
			case "file_change":
				label := "Edit "
				if e.Item.Status == "failed" {
					if len(e.Item.Changes) == 0 {
						return []string{ActionPrefix + "File change failed"}, true
					}
					label = "Edit failed: "
				}
				lines := make([]string, 0, len(e.Item.Changes))
				for _, change := range e.Item.Changes {
					lines = append(lines, ActionPrefix+label+relative(cwd, change.Path))
				}
				return lines, true
			case "web_search":
				return []string{ActionPrefix + "Search the web for " + firstLine(e.Item.Query, 120)}, true
			case "mcp_tool_call":
				label := "Use "
				if e.Item.Status == "failed" {
					label = "Tool failed: "
				}
				var arguments struct {
					Description string `json:"description"`
				}
				_ = json.Unmarshal(e.Item.Arguments, &arguments)
				what := toolUse(e.Item.Tool, arguments.Description)
				return []string{ActionPrefix + label + e.Item.Server + " " + strings.TrimPrefix(what, "Use ")}, true
			case "error":
				return []string{"Error: " + firstLine(e.Item.Text, 200)}, true
			}
		}
		return nil, true
	})
	looked = time.Time{} // always look once more at the end
	findModel()
	if model == "" && thread != "" {
		report(codexConfiguredModel(), protocol.ModelFromSettings)
	}
	return usage, err
}

// codexHome is where Codex keeps its config and session records.
func codexHome() string {
	if home := os.Getenv("CODEX_HOME"); home != "" {
		return home
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".codex")
}

// codexSessionModel is the model in the last turn_context of a thread's
// session record. Codex's --json events name no model, but its record of the
// session does.
func codexSessionModel(thread string) string {
	// The id is part of a glob pattern, so it must be a plain one.
	if codexHome() == "" || !codexThreadID.MatchString(thread) {
		return ""
	}
	matches, _ := filepath.Glob(filepath.Join(codexHome(), "sessions", "*", "*", "*", "rollout-*-"+thread+".jsonl"))
	if len(matches) == 0 {
		return ""
	}
	file, err := os.Open(matches[0])
	if err != nil {
		return ""
	}
	defer file.Close()
	var model string
	scanner := bufio.NewScanner(file)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	for scanner.Scan() {
		var line struct {
			Type    string `json:"type"`
			Payload struct {
				Model string `json:"model"`
			} `json:"payload"`
		}
		if json.Unmarshal(scanner.Bytes(), &line) == nil && line.Type == "turn_context" && line.Payload.Model != "" {
			model = line.Payload.Model
		}
	}
	return model
}

var (
	codexThreadID = regexp.MustCompile(`^[0-9a-zA-Z-]+$`)
	codexModel    = regexp.MustCompile(`(?m)^model\s*=\s*"([^"]+)"`)
)

// codexConfiguredModel is the top-level model in Codex's config.toml.
func codexConfiguredModel() string {
	data, err := os.ReadFile(filepath.Join(codexHome(), "config.toml"))
	if err != nil {
		return ""
	}
	// Keys after the first table header belong to that table.
	top, _, _ := strings.Cut("\n"+string(data), "\n[")
	if match := codexModel.FindStringSubmatch(top); match != nil {
		return match[1]
	}
	return ""
}
