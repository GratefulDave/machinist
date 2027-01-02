package factory

import (
	"fmt"
	"maps"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
)

type sandboxedStepAgent struct {
	stepIndex    int
	agent        string
	harness      string
	codexSandbox string
}

// Needs lists the harnesses a preset's agents run, sorted, so the control
// plane sends its jobs only to a runner that has them. An agent that names its
// own program is left out: a runner cannot tell whether it has that program.
func (f *Factory) Needs(preset Preset) []string {
	seen := map[string]bool{}
	for _, step := range preset.Steps {
		for _, agent := range f.stepResolvedAgents(preset.EffectiveStep(step)) {
			if agent.Program == "" && !agent.IsClaudeCloud() {
				seen[agent.Harness] = true
			}
		}
	}
	needs := make([]string, 0, len(seen))
	for name := range seen {
		needs = append(needs, name)
	}
	sort.Strings(needs)
	return needs
}

// agentCall finds "machinist agent" followed by a name, or by the variable
// that holds it.
var agentCall = regexp.MustCompile(`machinist\s+agent\s+"?(\$\{[^}\n]*\}|\$[A-Za-z0-9_]+|[A-Za-z0-9][A-Za-z0-9_-]*)`)

// assignment is a shell script giving a variable one of its arguments.
var assignment = regexp.MustCompile(`(?m)^\s*([A-Za-z_][A-Za-z0-9_]*)="?(\$\{?[0-9]\}?)"?\s*$`)

// variable is a shell variable with an optional default.
var variable = regexp.MustCompile(`^\$\{?([A-Za-z0-9_]+)(?::?-([^}]*))?\}?$`)

// expand resolves a word that is a shell variable: from values, else its
// default. A word that is not one is returned as it is.
func expand(word string, values map[string]string) string {
	match := variable.FindStringSubmatch(word)
	if match == nil {
		return word
	}
	if value := values[match[1]]; value != "" {
		return value
	}
	return match[2]
}

// commands splits a shell command line into its simple commands' words. A
// quoted word that holds several words, such as the script of sh -ec, is split
// too and follows as commands of its own.
func commands(text string) [][]string {
	var all, nested [][]string
	var words []string
	var word strings.Builder
	var quote rune
	depth := 0 // of ${...}, whose text is one word
	endWord := func() {
		if word.Len() == 0 {
			return
		}
		words = append(words, word.String())
		// A word that is the whole text would only split into itself again.
		if word.String() != text && strings.ContainsAny(word.String(), " \t\n") {
			nested = append(nested, commands(word.String())...)
		}
		word.Reset()
	}
	endCommand := func() {
		endWord()
		if len(words) > 0 {
			all = append(all, words)
			words = nil
		}
	}
	for _, char := range text {
		switch {
		case quote != 0:
			if char == quote {
				quote = 0
			} else {
				word.WriteRune(char)
			}
		case char == '\'' || char == '"':
			quote = char
		case char == '{' && strings.HasSuffix(word.String(), "$"):
			depth++
			word.WriteRune(char)
		case char == '}' && depth > 0:
			depth--
			word.WriteRune(char)
		case depth == 0 && strings.ContainsRune(";&|()\n", char):
			endCommand()
		case depth == 0 && (char == ' ' || char == '\t'):
			endWord()
		default:
			word.WriteRune(char)
		}
	}
	endCommand()
	return append(all, nested...)
}

// StepScript is one file from factory/scripts/ referenced by a step's command.
type StepScript struct {
	Path    string `json:"path"`
	Content string `json:"content"`
}

// StepScripts returns the files from factory/scripts/ named by step.Run, in
// order of first appearance, ignoring shell comments.
func (f *Factory) StepScripts(step runner.Step) []StepScript {
	text := withoutComments(step.Run)
	var scripts []StepScript
	seen := map[string]bool{}
	for _, word := range strings.Fields(text) {
		path := "scripts/" + strings.TrimPrefix(word, "./")
		if seen[path] {
			continue
		}
		if content, ok := f.Files[path]; ok {
			seen[path] = true
			scripts = append(scripts, StepScript{Path: path, Content: content})
		}
	}
	return scripts
}

// StepShell names what a shell step runs: the factory scripts its command
// names, else the start of the command itself. It is empty for a step that is
// not shell.
func (f *Factory) StepShell(step runner.Step) string {
	if f == nil || step.Gate != nil || step.Trigger != nil {
		return ""
	}
	var scripts, command []string
	for _, words := range commands(withoutComments(step.Run)) {
		if len(command) == 0 && words[0] != "set" {
			for _, word := range words[:min(len(words), 3)] {
				if strings.HasPrefix(word, "-") {
					break
				}
				command = append(command, word)
			}
		}
		for _, word := range words {
			name := strings.TrimPrefix(word, "./")
			if _, ok := f.Files["scripts/"+name]; ok && !slices.Contains(scripts, name) {
				scripts = append(scripts, name)
			}
		}
	}
	// hc-wrap.sh only runs what follows it in a terminal of its own.
	if len(scripts) > 1 {
		scripts = slices.DeleteFunc(scripts, func(name string) bool { return name == "hc-wrap.sh" })
	}
	if len(scripts) > 0 {
		return strings.Join(scripts, ", ")
	}
	return strings.Join(command, " ")
}

// StepAgents names the agents a step runs, in order, with any harness or model
// override applied, so a job can show them before it starts. It reads the
// step's command and any script from scripts/ that the command names for
// "machinist agent <name>", leaving out shell comments. A name passed to a
// script as an argument, or held in a variable, is resolved too: from the job's
// inputs, which steps see as MACHINIST_INPUT_<NAME>, else the variable's
// default. A step that runs no agent, or one Machinist cannot see into, has
// none.
func (f *Factory) StepAgents(step runner.Step, inputs ...map[string]string) []protocol.Agent {
	resolved := f.stepResolvedAgents(step, inputs...)
	agents := make([]protocol.Agent, 0, len(resolved))
	for _, agent := range resolved {
		agents = append(agents, protocol.Agent{Name: agent.Name, Harness: agent.Harness, Model: agent.Model, Effort: agent.Effort, Transport: agent.Transport, Command: agent.Program})
	}
	return agents
}

func (f *Factory) stepReferencedAgents(step runner.Step, inputs ...map[string]string) []harness.Agent {
	if f == nil || step.Gate != nil || step.Trigger != nil {
		return nil
	}
	environment := map[string]string{}
	for _, values := range inputs {
		for name, value := range values {
			environment["MACHINIST_INPUT_"+strings.ToUpper(name)] = value
		}
	}
	run := withoutComments(step.Run)
	var names []string
	call := func(text string, values map[string]string, arguments []string) {
		for _, match := range agentCall.FindAllStringSubmatch(text, -1) {
			word := match[1]
			if variable := variable.FindStringSubmatch(word); variable != nil {
				if source, ok := values[variable[1]]; ok {
					word = source
				}
			}
			if position := variable.FindStringSubmatch(word); position != nil {
				if index, err := strconv.Atoi(position[1]); err == nil && index >= 1 && index <= len(arguments) {
					word = arguments[index-1]
				}
			}
			names = append(names, expand(word, environment))
		}
	}
	call(run, nil, nil)
	for _, words := range commands(run) {
		for index, word := range words {
			script, ok := f.Files["scripts/"+strings.TrimPrefix(word, "./")]
			if !ok {
				continue
			}
			script = withoutComments(script)
			values := map[string]string{}
			for _, match := range assignment.FindAllStringSubmatch(script, -1) {
				values[match[1]] = match[2]
			}
			call(script, values, words[index+1:])
		}
	}
	agents := []harness.Agent{}
	for _, name := range names {
		if agent, ok := f.Agents[name]; ok {
			agents = append(agents, agent)
		}
	}
	return agents
}

func (f *Factory) stepResolvedAgents(step runner.Step, inputs ...map[string]string) []harness.Agent {
	referenced := f.stepReferencedAgents(step, inputs...)
	agents := make([]harness.Agent, 0, len(referenced))
	for _, agent := range referenced {
		overridden, err := agent.OverrideWithOptions(step.Harness, step.Transport, step.Model, step.Effort)
		if err != nil {
			continue
		}
		agents = append(agents, overridden)
	}
	return agents
}

// rejectCloudBudgets refuses max_tokens on a step that runs a Claude Cloud
// agent. The agent would refuse to start, after earlier steps had spent tokens.
func (f *Factory) rejectCloudBudgets() error {
	for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
		preset := f.Presets[name]
		for _, step := range preset.Steps {
			if step.MaxTokens == 0 {
				continue
			}
			for _, agent := range f.stepResolvedAgents(preset.EffectiveStep(step)) {
				if agent.IsClaudeCloud() || harness.CloudProgram(agent.Program) {
					return fmt.Errorf("%s: step %s: agent %s: %w", name, step.Name, agent.Name, harness.ErrCloudBudget)
				}
			}
		}
	}
	return nil
}

func (f *Factory) hasSandboxedAgent() bool {
	if f == nil {
		return false
	}
	for _, agent := range f.Agents {
		if agent.CodexSandbox != "" {
			return true
		}
	}
	return false
}

func (f *Factory) presetSandboxedAgents(preset Preset) []sandboxedStepAgent {
	if !f.hasSandboxedAgent() {
		return nil
	}
	var refs []sandboxedStepAgent
	for i, step := range preset.Steps {
		seen := map[string]bool{}
		for _, agent := range f.stepReferencedAgents(step) {
			if agent.CodexSandbox == "" || seen[agent.Name] {
				continue
			}
			seen[agent.Name] = true
			refs = append(refs, sandboxedStepAgent{
				stepIndex:    i,
				agent:        agent.Name,
				harness:      agent.Harness,
				codexSandbox: agent.CodexSandbox,
			})
		}
	}
	return refs
}

func (f *Factory) validatePreset(preset Preset) error {
	for _, step := range preset.Steps {
		effective := preset.EffectiveStep(step)
		for _, agent := range f.stepReferencedAgents(effective) {
			if _, err := agent.Override(effective.Harness, effective.Model); err != nil {
				return fmt.Errorf("%s: step %s: agent %q: %w", preset.Name, effective.Name, agent.Name, err)
			}
		}
	}
	return nil
}

func (f *Factory) validatePresetOverrides() error {
	if !f.hasSandboxedAgent() {
		return nil
	}
	for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
		preset := f.Presets[name]
		if preset.Name == "" {
			preset.Name = name
		}
		if err := f.validatePreset(preset); err != nil {
			return err
		}
	}
	return nil
}

func (f *Factory) cacheSandboxedAgents() {
	if !f.hasSandboxedAgent() {
		return
	}
	for _, name := range slices.Sorted(maps.Keys(f.Presets)) {
		preset := f.Presets[name]
		if refs := f.presetSandboxedAgents(preset); len(refs) > 0 {
			preset.sandboxedAgents = refs
			f.Presets[name] = preset
		}
	}
}

// withoutComments drops shell comments from a script: a # that starts a word,
// outside quotes, to the end of its line.
func withoutComments(script string) string {
	var out strings.Builder
	var quote rune
	escaped, comment, wordStart := false, false, true
	for _, char := range script {
		separator := false
		switch {
		case comment:
			if char != '\n' {
				continue
			}
			comment, separator = false, true
		case escaped:
			escaped = false
		case quote != 0:
			if char == quote {
				quote = 0
			} else if char == '\\' && quote == '"' {
				escaped = true
			}
		case char == '\\':
			escaped = true
		case char == '\'' || char == '"':
			quote = char
		case char == '#' && wordStart:
			comment = true
			continue
		default:
			separator = strings.ContainsRune(" \t\n;&|()", char)
		}
		wordStart = separator
		out.WriteRune(char)
	}
	return out.String()
}
