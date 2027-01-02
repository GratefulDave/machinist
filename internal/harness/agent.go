package harness

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Agent is one agent file, factory/agents/<name>.md: YAML front matter that
// picks the harness and model, then the agent's prompt.
//
//	---
//	harness: codex
//	model: gpt-5-codex
//	---
//	Review the change on this branch...
type Agent struct {
	Name    string
	Harness string
	// Model is the model to ask for. Empty means the harness's default.
	Model string
	// Effort is the reasoning effort level to ask for. Empty means default.
	Effort string
	// Transport selects vm vs local execution for harnesses that support both.
	Transport string
	// Program replaces the harness's program, such as a full path. The
	// arguments stay the harness's own. Its key in the file is command.
	Program string
	// CodexSandbox opts Codex into its native workspace-write sandbox with
	// approval disabled. Empty preserves the existing harness behavior.
	CodexSandbox string
	Prompt       string
	// LogFile is set by the caller, not the agent file, for a harness that
	// writes a log.
	LogFile string
}

// IsClaudeCloud reports whether the agent runs on Claude Cloud (VM) via either
// an explicit transport: vm setting or a claude-cloud-* wrapper command.
func (a Agent) IsClaudeCloud() bool {
	return a.Harness == "claude" && (a.Transport == TransportVM || (a.Transport == "" && CloudProgram(a.Program)))
}

// AgentDefaults provides optional fallback harness and model settings for
// agents that omit them in their front matter (for example from factory.yaml's
// agent_defaults block).
type AgentDefaults struct {
	Harness string
	Model   string
}

const fence = "---\n"

// ParseAgent reads a standalone agent file without factory defaults.
func ParseAgent(name, body string) (Agent, error) {
	return ParseAgentWithDefaults(name, body, AgentDefaults{})
}

// ParseAgentWithDefaults reads an agent file and fills missing harness/model
// settings from defaults. Switching to a different harness in the agent file
// drops any incompatible default model; keeping the same harness inherits the
// default model when the agent omits model.
func ParseAgentWithDefaults(name, body string, defaults AgentDefaults) (Agent, error) {
	if defaults.Harness != "" {
		if _, ok := Find(defaults.Harness); !ok {
			return Agent{}, fmt.Errorf("default harness must be one of %s, not %q", strings.Join(Names(), ", "), defaults.Harness)
		}
	}
	body = strings.ReplaceAll(body, "\r\n", "\n")
	var (
		front          string
		prompt         string
		hasFrontMatter bool
	)
	switch {
	case strings.HasPrefix(body, fence):
		hasFrontMatter = true
		rest := strings.TrimPrefix(body, fence)
		var found bool
		switch {
		case strings.HasPrefix(rest, fence):
			front = ""
			prompt = strings.TrimPrefix(rest, fence)
			found = true
		case rest == "---":
			front = ""
			prompt = ""
			found = true
		default:
			front, prompt, found = strings.Cut(rest, "\n"+fence)
			if !found {
				front, found = strings.CutSuffix(rest, "\n---")
				if !found {
					return Agent{}, errors.New("front matter is not closed with ---")
				}
				prompt = ""
			}
		}
	case strings.HasPrefix(body, "+++\n"):
		return Agent{}, errors.New("front matter is TOML between +++ lines, and Machinist reads YAML between --- lines")
	case body == "---":
		return Agent{}, errors.New("front matter is not closed with ---")
	case defaults.Harness != "":
		prompt = body
	default:
		return Agent{}, errors.New("must start with --- YAML front matter that names its harness")
	}

	var settings struct {
		Harness      string    `yaml:"harness"`
		Model        string    `yaml:"model"`
		Effort       string    `yaml:"effort"`
		Transport    string    `yaml:"transport"`
		Command      string    `yaml:"command"`
		CodexSandbox yaml.Node `yaml:"codex_sandbox"`
	}
	if hasFrontMatter {
		decoder := yaml.NewDecoder(bytes.NewReader([]byte(front)))
		decoder.KnownFields(true)
		if err := decoder.Decode(&settings); err != nil && !errors.Is(err, io.EOF) {
			return Agent{}, fmt.Errorf("front matter: %w", err)
		}
	}
	if settings.Harness != "" {
		if _, ok := Find(settings.Harness); !ok {
			return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), settings.Harness)
		}
	}
	effHarness, effModel := MergeOverride(defaults.Harness, defaults.Model, settings.Harness, settings.Model)
	if _, ok := Find(effHarness); !ok {
		return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), effHarness)
	}
	if err := ValidateEffort(settings.Effort); err != nil {
		return Agent{}, err
	}
	if err := ValidateTransport(effHarness, settings.Transport); err != nil {
		return Agent{}, err
	}
	var sandbox string
	if settings.CodexSandbox.Kind != 0 {
		if settings.CodexSandbox.Kind != yaml.ScalarNode || settings.CodexSandbox.Tag != "!!str" || settings.CodexSandbox.Value != codexWorkspaceWrite {
			return Agent{}, errors.New("codex_sandbox must be workspace-write when specified")
		}
		if effHarness != "codex" {
			return Agent{}, errors.New("codex_sandbox requires the codex harness")
		}
		sandbox = settings.CodexSandbox.Value
	}
	trimmedPrompt := strings.TrimSpace(prompt)
	if trimmedPrompt == "" {
		if hasFrontMatter {
			return Agent{}, errors.New("the prompt after the front matter is empty")
		}
		return Agent{}, errors.New("the agent prompt is empty")
	}
	return Agent{Name: name, Harness: effHarness, Model: effModel, Effort: settings.Effort, Transport: settings.Transport, Program: settings.Command, CodexSandbox: sandbox, Prompt: trimmedPrompt}, nil
}

// Render serializes a back into YAML front matter and prompt markdown that
// ParseAgent can parse standalone without factory defaults.
func (a Agent) Render() (string, error) {
	if _, ok := Find(a.Harness); !ok {
		return "", fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), a.Harness)
	}
	if err := ValidateEffort(a.Effort); err != nil {
		return "", err
	}
	if err := ValidateTransport(a.Harness, a.Transport); err != nil {
		return "", err
	}
	if a.CodexSandbox != "" && (a.Harness != "codex" || a.CodexSandbox != codexWorkspaceWrite) {
		return "", errors.New("codex_sandbox requires the codex harness and workspace-write")
	}
	trimmedPrompt := strings.TrimSpace(a.Prompt)
	if trimmedPrompt == "" {
		return "", errors.New("the prompt after the front matter is empty")
	}
	front, err := yaml.Marshal(struct {
		Harness      string `yaml:"harness"`
		Model        string `yaml:"model,omitempty"`
		Effort       string `yaml:"effort,omitempty"`
		Transport    string `yaml:"transport,omitempty"`
		Command      string `yaml:"command,omitempty"`
		CodexSandbox string `yaml:"codex_sandbox,omitempty"`
	}{
		Harness:      a.Harness,
		Model:        a.Model,
		Effort:       a.Effort,
		Transport:    a.Transport,
		Command:      a.Program,
		CodexSandbox: a.CodexSandbox,
	})
	if err != nil {
		return "", err
	}
	return fence + string(front) + fence + trimmedPrompt + "\n", nil
}

// MergeOverride applies an override harness and/or model on top of a base
// harness and model. Switching to a different harness without naming a model
// clears the base model so a model from the previous harness is not passed to
// the new one.
func MergeOverride(baseHarness, baseModel, overHarness, overModel string) (string, string) {
	h, m := baseHarness, baseModel
	if overHarness != "" && overHarness != h {
		h = overHarness
		m = ""
	}
	if overModel != "" {
		m = overModel
	}
	return h, m
}

// Override returns a copy of the agent with harness and/or model replaced.
// When harnessName is non-empty it must name a known harness; switching to a
// different harness clears the agent file's model and custom command unless
// model is also given.
func (a Agent) Override(harnessName, model string) (Agent, error) {
	return a.OverrideWithOptions(harnessName, "", model, "")
}

// OverrideWithOptions returns a copy of the agent with harness, transport,
// model, and/or effort replaced. Non-empty fields override the base agent.
func (a Agent) OverrideWithOptions(harnessName, transport, model, effort string) (Agent, error) {
	if err := ValidateEffort(effort); err != nil {
		return Agent{}, err
	}
	if harnessName != "" {
		if _, ok := Find(harnessName); !ok {
			return Agent{}, fmt.Errorf("harness must be one of %s, not %q", strings.Join(Names(), ", "), harnessName)
		}
		if harnessName != a.Harness {
			if a.CodexSandbox != "" {
				return Agent{}, errors.New("cannot override the harness of an agent with explicit codex_sandbox")
			}
			a.Harness = harnessName
			a.Model = ""
			a.Program = ""
			a.Transport = ""
			a.Effort = ""
		}
	}
	if transport != "" {
		if err := ValidateTransport(a.Harness, transport); err != nil {
			return Agent{}, err
		}
		a.Transport = transport
		if a.Harness == "claude" && transport == TransportLocal && CloudProgram(a.Program) {
			a.Program = ""
		}
		if a.Harness == "claude" && transport == TransportVM && a.Program != "" && !CloudProgram(a.Program) {
			a.Program = ""
		}
	}
	if model != "" {
		if a.Model != model && isModelWrapperProgram(a.Program) {
			a.Program = ""
		}
		a.Model = model
	}
	if effort != "" {
		if a.Effort != effort && isModelWrapperProgram(a.Program) {
			// Preserve the wrapper's implied omp harness/model before dropping
			// the wrapper so effort-only overrides do not run bare pi/omp.
			if h, m := impliedWrapperModel(a.Program); h != "" && a.Model == "" {
				a.Harness = h
				a.Model = m
			}
			a.Program = ""
		}
		a.Effort = effort
	}
	return a, nil
}

// isModelWrapperProgram reports whether program is a shell wrapper that pins a
// model/profile (such as omp-luna.sh or classify-omp.sh) rather than a plain
// harness binary path (such as /opt/claude).
func isModelWrapperProgram(program string) bool {
	base := filepath.Base(program)
	if base == "classify-omp.sh" {
		return true
	}
	return strings.HasPrefix(base, "omp-") && strings.HasSuffix(base, ".sh")
}

func impliedWrapperModel(program string) (harnessName, model string) {
	switch filepath.Base(program) {
	case "classify-omp.sh", "omp-luna.sh":
		return "omp", "openai-codex/gpt-6-luna"
	case "omp-terra.sh":
		return "omp", "openai-codex/gpt-6.1-terra"
	case "omp-sol.sh":
		return "omp", "openai-codex/gpt-6.2-sol"
	case "omp-astra.sh":
		return "omp", "openai-codex/gpt-6.3-astra"
	case "omp-grok.sh":
		return "omp", "grok"
	case "omp-deepseek.sh":
		return "omp", "deepseek"
	default:
		return "", ""
	}
}

// Command builds the agent's argv and stdin for one turn.
func (a Agent) Command(system, prompt string) ([]string, string) {
	found, _ := Find(a.Harness)
	args, stdin := found.Command(Request{System: system, Prompt: prompt, Model: a.Model, Effort: a.Effort, LogFile: a.LogFile, CodexWorkspaceWrite: a.CodexSandbox == codexWorkspaceWrite})
	if a.Program != "" && !(a.Harness == "claude" && a.Transport == TransportLocal && CloudProgram(a.Program)) {
		args[0] = a.Program
	}
	return args, stdin
}

// Format is the agent's harness's formatter.
func (a Agent) Format() Formatter {
	if a.Harness == "agy" {
		return Agy{LogFile: a.LogFile}.Format
	}
	found, _ := Find(a.Harness)
	return found.Format
}
