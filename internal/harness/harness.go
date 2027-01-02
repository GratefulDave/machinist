// Package harness runs a coding agent, such as Claude Code, Codex, Oh My Pi (omp), Pi or agy, inside
// a step. Each harness builds the agent's command and turns its machine
// output into lines a person can follow while a run is going: one line per
// message or action, and a summary at the end. Any line a harness does not
// know passes through unchanged.
package harness

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// ActionPrefix starts every line that names an action the agent took. The web
// app shows the latest one as what a running job is doing now.
const ActionPrefix = "▸ "

// modelLookInterval spaces out searches of an agent's own files for its model,
// which would otherwise run on every line of a long step.
const modelLookInterval = 5 * time.Second

// maxLine bounds a line of agent output. A tool result can hold a whole file.
const maxLine = 16 << 20

// Usage is what a run reported spending. Tokens counts input, output and
// cache tokens together.
type Usage struct {
	Tokens int64   `json:"tokens"`
	Cost   float64 `json:"cost"`
	// CostUnknown is true when an agent spent tokens but its harness reports
	// no cost, so Cost leaves part of the spend out.
	CostUnknown bool `json:"cost_unknown,omitempty"`
	// Estimate is the list price of the tokens of agents that report no cost.
	// It is not part of Cost, which is only what agents reported.
	Estimate float64 `json:"estimate,omitempty"`
	// NoListPrice is true when such an agent's model has no list price.
	NoListPrice bool `json:"no_list_price,omitempty"`
	// Split is the tokens by kind, when the harness reports them.
	Split Split `json:"-"`
	// Unpriced is the tokens, by model, whose agent reported no cost.
	Unpriced []protocol.TokenUse `json:"unpriced,omitempty"`
	// Model and ReasoningEffort are execution metadata reported by the harness.
	Model           string `json:"-"`
	ReasoningEffort string `json:"-"`
	// Agents are the agents the step ran, in order.
	Agents []protocol.Agent `json:"agents,omitempty"`
}

// Request is one agent turn: the instructions, the task and the model.
type Request struct {
	// System is the agent's instructions: Machinist's rules and the agent
	// file's prompt.
	System string
	// Prompt is the job's prompt, which other people wrote.
	Prompt string
	// Model is the model to ask for. Empty means the harness's default.
	Model string
	// Effort is the reasoning effort level to ask for. Empty means default.
	Effort string
	// LogFile is where a harness that keeps its own log may write it.
	LogFile string
	// CodexWorkspaceWrite opts into the native Codex sandbox, with no approvals.
	CodexWorkspaceWrite bool
}

// Transport values select where a harness executes when multiple transports
// are supported (such as Claude VM via claude-cloud-run vs local claude CLI).
const (
	TransportLocal = "local"
	TransportVM    = "vm"
)

var validEfforts = []string{"low", "medium", "high", "max"}

// Efforts returns the supported reasoning effort levels in ascending order.
func Efforts() []string {
	return slices.Clone(validEfforts)
}

// ValidateEffort checks that effort is empty or one of the supported levels.
func ValidateEffort(effort string) error {
	if effort == "" || slices.Contains(validEfforts, effort) {
		return nil
	}
	return fmt.Errorf("effort must be one of %s, not %q", strings.Join(validEfforts, ", "), effort)
}

// ValidateTransport checks that transport is empty or valid for harnessName.
func ValidateTransport(harnessName, transport string) error {
	switch transport {
	case "", TransportLocal:
		return nil
	case TransportVM:
		if harnessName == "" || harnessName == "claude" {
			return nil
		}
		return fmt.Errorf("transport %q is only supported for the claude harness, not %q", transport, harnessName)
	default:
		return fmt.Errorf("transport must be %s or %s, not %q", TransportLocal, TransportVM, transport)
	}
}

// Harness is one coding agent's command line.
type Harness interface {
	Name() string
	// Command is the agent's argv and what to send on its stdin.
	Command(Request) (args []string, stdin string)
	// Format copies the agent's output from r to w as readable lines, and
	// returns the usage it reported, if any. It calls report as soon as it
	// learns which model is running, and spent, when not nil, with the usage
	// so far whenever the agent's output says.
	Format(r io.Reader, w io.Writer, cwd string, report ModelReport, spent Spent) (*Usage, error)
}

var harnesses = map[string]Harness{"agy": Agy{}, "claude": Claude{}, "codex": Codex{}, "omp": Omp{}, "pi": Pi{}}

// Find returns the harness with a name.
func Find(name string) (Harness, bool) {
	found, ok := harnesses[name]
	return found, ok
}

// Installed lists the harnesses whose program lookPath finds, sorted. Each
// harness's program has the harness's name.
func Installed(lookPath func(string) (string, error)) []string {
	installed := []string{}
	for _, name := range Names() {
		if _, err := lookPath(name); err == nil {
			installed = append(installed, name)
		}
	}
	return installed
}

// Names lists the harnesses Machinist knows, sorted.
func Names() []string {
	names := make([]string, 0, len(harnesses))
	for name := range harnesses {
		names = append(names, name)
	}
	slices.Sort(names)
	return names
}

// decodeEvent reads a JSON event. A field of an unexpected type is left empty
// rather than failing the whole event, which would print it raw, arguments and
// all.
func decodeEvent(line []byte, event any) bool {
	err := json.Unmarshal(line, event)
	var mismatch *json.UnmarshalTypeError
	return err == nil || errors.As(err, &mismatch)
}

// eachLine calls handle for each line of r, and copies a line it does not
// handle to w. handle returns the lines to write and whether it knew the line.
// Links to files in cwd, in the lines handle writes, become paths in cwd.
func eachLine(r io.Reader, w io.Writer, cwd string, handle func(line string) ([]string, bool)) error {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 64<<10), maxLine)
	for scanner.Scan() {
		line := scanner.Text()
		if isTrustNotice(line) {
			continue
		}
		out, known := handle(line)
		if !known {
			out = []string{line}
		} else {
			for i, text := range out {
				out[i] = unlinkFiles(cwd, text)
			}
		}
		for _, text := range out {
			if _, err := fmt.Fprintln(w, text); err != nil {
				return err
			}
		}
	}
	return scanner.Err()
}

func firstLine(text string, limit int) string {
	line, _, _ := strings.Cut(strings.TrimSpace(text), "\n")
	runes := []rune(line)
	if len(runes) > limit {
		return string(runes[:limit-1]) + "…"
	}
	return line
}

// relative shortens a path inside cwd.
func relative(cwd, file string) string {
	if rel, err := filepath.Rel(cwd, file); err == nil && cwd != "" && !strings.HasPrefix(rel, "..") {
		return rel
	}
	return file
}

// fileLink finds a file:// URL. It ends at a space or at a character that
// closes a link in Markdown, HTML or quotes.
var fileLink = regexp.MustCompile("file://[^\\s()<>\\[\\]\"'`]+")

// unlinkFiles turns file:// links to files in cwd into paths in cwd, as an
// agent's links point at the runner's workspace, which a reader of the log
// cannot open. Other links, and file:// inside another URL, stay as they are.
func unlinkFiles(cwd, text string) string {
	cwd = filepath.Clean(cwd)
	if cwd == "." || cwd == "/" || !strings.Contains(text, "file://") {
		return text
	}
	var out strings.Builder
	last := 0
	for _, at := range fileLink.FindAllStringIndex(text, -1) {
		start, end := at[0], at[1]
		if start > 0 && !isLinkBoundary(text[start-1]) {
			continue
		}
		// Punctuation that ends a sentence is not part of the path.
		link := strings.TrimRight(text[start:end], ".,;:!?")
		file := strings.TrimPrefix(link, "file://")
		var path string
		switch {
		case file == cwd:
			path = "."
		case strings.HasPrefix(file, cwd+"/"):
			// A link to the workspace itself may end with slashes.
			if path = strings.TrimLeft(strings.TrimPrefix(file, cwd+"/"), "/"); path == "" {
				path = "."
			}
		default:
			continue
		}
		out.WriteString(text[last:start])
		out.WriteString(path)
		last = start + len(link)
	}
	out.WriteString(text[last:])
	return out.String()
}

// isLinkBoundary says whether a link can start after b: a space or
// punctuation that opens a link, not a letter or a slash of another URL.
func isLinkBoundary(b byte) bool {
	return strings.IndexByte(" \t\n([<\"'`*_", b) >= 0
}

// UsageFile is where Run leaves the usage, in the run's control directory.
// The runner reads it after the step and adds it to the step's result.
const UsageFile = "usage.json"

// ActivityFile is touched in the control directory while an agent writes
// output, so a step that prints nothing for a while is not taken to be stuck.
const ActivityFile = "activity"

// activity touches a file, at most once a second, when its reader yields data.
type activity struct {
	io.Reader
	path string
	last time.Time
}

func (a *activity) Read(p []byte) (int, error) {
	n, err := a.Reader.Read(p)
	if n > 0 && time.Since(a.last) >= time.Second {
		a.last = time.Now()
		if os.Chtimes(a.path, a.last, a.last) != nil {
			_ = os.WriteFile(a.path, nil, 0o600)
		}
	}
	return n, err
}

// isTrustNotice finds Claude Code's notice that it ignores a repository's
// permission settings in a workspace nobody has trusted. Machinist skips
// permissions, so the notice says nothing about the run.
func isTrustNotice(line string) bool {
	return strings.HasPrefix(line, "Ignoring ") && strings.Contains(line, " permissions.allow entr") && strings.Contains(line, "not been trusted")
}

// noticeFilter copies lines to w, leaving out the trust notice. flush writes a
// last line that has no newline.
type noticeFilter struct {
	w    io.Writer
	line []byte
}

func (f *noticeFilter) Write(p []byte) (int, error) {
	f.line = append(f.line, p...)
	for {
		end := bytes.IndexByte(f.line, '\n')
		if end < 0 && len(f.line) < 64<<10 {
			return len(p), nil
		}
		if end < 0 {
			end = len(f.line) - 1
		}
		if !isTrustNotice(string(f.line[:end+1])) {
			if _, err := f.w.Write(f.line[:end+1]); err != nil {
				return 0, err
			}
		}
		f.line = f.line[end+1:]
	}
}

func (f *noticeFilter) flush() {
	if len(f.line) > 0 && !isTrustNotice(string(f.line)) {
		_, _ = f.w.Write(f.line)
	}
	f.line = nil
}

// addUsage adds usage to what earlier agents in the same step left at path,
// so a step that runs two agents reports both.
func addUsage(path string, usage Usage) {
	earlier := readUsage(path)
	earlier.Tokens += usage.Tokens
	earlier.Cost += usage.Cost
	earlier.CostUnknown = earlier.CostUnknown || usage.CostUnknown
	earlier.Estimate += usage.Estimate
	earlier.NoListPrice = earlier.NoListPrice || usage.NoListPrice
	earlier.Unpriced = append(earlier.Unpriced, usage.Unpriced...)
	if last := len(earlier.Agents) - 1; last >= 0 {
		agent := &earlier.Agents[last]
		agent.ResolvedModel = usage.Model
		agent.ReasoningEffort = usage.ReasoningEffort
		if agent.RequestedModel == agent.Model {
			agent.RequestedModel = ""
		}
	}
	writeUsage(path, earlier)
}

// RecordAgent adds the agent about to run to the step's usage file, before it
// starts, so a step shows what ran it even when the agent fails or reports no
// usage. A step that runs two agents lists both.
func RecordAgent(path string, agent protocol.Agent) {
	usage := readUsage(path)
	usage.Agents = append(usage.Agents, agent)
	writeUsage(path, usage)
}

// ModelReport tells which model is running. source is protocol.ModelReported,
// or protocol.ModelFromSettings for a model read from the harness's settings.
type ModelReport func(model, source string)

// recordModel notes the model of the agent running now, the last one recorded
// at path. A model the harness reported replaces the one asked for, since it is
// what ran; one from the harness's settings only fills a gap.
func recordModel(path, model, source string) {
	usage := readUsage(path)
	last := len(usage.Agents) - 1
	if model == "" || last < 0 {
		return
	}
	agent := &usage.Agents[last]
	if source == protocol.ModelFromSettings && agent.Model != "" {
		return
	}
	if agent.Model == model && agent.ModelSource == source {
		return
	}
	if agent.ModelSource == "" {
		agent.RequestedModel = agent.Model
	}
	agent.Model, agent.ModelSource = model, source
	writeUsage(path, usage)
}

// withExecution makes execution metadata available even without reported spend.
func withExecution(usage *Usage, model, effort string) *Usage {
	if model == "" && effort == "" {
		return usage
	}
	if usage == nil {
		usage = &Usage{}
	}
	usage.Model = model
	usage.ReasoningEffort = effort
	return usage
}

func readUsage(path string) Usage {
	var usage Usage
	if data, err := os.ReadFile(path); err == nil {
		_ = json.Unmarshal(data, &usage)
	}
	return usage
}

func writeUsage(path string, usage Usage) {
	if data, err := json.Marshal(usage); err == nil {
		_ = os.WriteFile(path, data, 0o600)
	}
}

// Formatter turns an agent's output into readable lines.
type Formatter func(r io.Reader, w io.Writer, cwd string, report ModelReport, spent Spent) (*Usage, error)

// Run starts command with stdin, formats its stdout onto stdout, and passes
// its stderr through. It adds the reported usage to usagePath, when the agent
// reported any and usagePath is set, and returns the command's exit code. It
// kills the agent once the step's usage passes budget, and starts none after
// the budget is spent.
func Run(ctx context.Context, format Formatter, budget Budget, command []string, stdin io.Reader, stdout, stderr io.Writer, usagePath string, extraEnv ...string) (int, error) {
	if len(command) == 0 {
		return 2, errors.New("name the agent command after --")
	}
	var earlier int64
	if usagePath != "" {
		earlier = readUsage(usagePath).Tokens
	}
	if budget.Max > 0 && earlier >= budget.Max {
		return 1, BudgetError(earlier, budget.Max)
	}
	process := exec.CommandContext(ctx, command[0], command[1:]...)
	if len(extraEnv) > 0 {
		process.Env = append(process.Environ(), extraEnv...)
	}
	process.Stdin = stdin
	notices := &noticeFilter{w: stderr}
	process.Stderr = notices
	// A background child that keeps stderr open must not hold the step.
	process.WaitDelay = 5 * time.Second
	output, err := process.StdoutPipe()
	if err != nil {
		return 1, err
	}
	if err := process.Start(); err != nil {
		return 127, err
	}
	cwd, _ := os.Getwd()
	var events io.Reader = output
	if usagePath != "" {
		events = &activity{Reader: output, path: filepath.Join(filepath.Dir(usagePath), ActivityFile)}
	}
	var running Usage
	var killed bool
	var killErr error
	usage, formatErr := format(events, stdout, cwd, func(model, source string) {
		if usagePath != "" {
			recordModel(usagePath, model, source)
		}
	}, func(partial Usage) {
		running = partial
		if budget.Max > 0 && !killed && earlier+running.Tokens > budget.Max {
			killed = true
			killErr = budget.Kill(process.Process)
		}
	})
	if formatErr != nil {
		_, _ = io.Copy(io.Discard, output)
	}
	waitErr := process.Wait()
	notices.flush()
	if errors.Is(waitErr, exec.ErrWaitDelay) {
		waitErr = nil
	}
	// A killed agent reports no total, and Claude's total leaves out its
	// subagents, so a budgeted step records the larger of the two counts.
	if budget.Max > 0 && running.Tokens > 0 {
		switch {
		case usage == nil:
			usage = &running
		case usage.Tokens == 0:
			running.Model, running.ReasoningEffort = usage.Model, usage.ReasoningEffort
			usage = &running
		case usage.Tokens < running.Tokens:
			usage.Tokens = running.Tokens
		}
	}
	if usage != nil && usagePath != "" {
		// The model running is the last one recorded, by now the reported one.
		if agents := readUsage(usagePath).Agents; usage.CostUnknown && usage.Split != (Split{}) && len(agents) > 0 {
			model := agents[len(agents)-1].Model
			// A harness that names no model per message ran on one.
			if len(usage.Unpriced) == 0 {
				usage.Unpriced = []protocol.TokenUse{usage.Split.use(model)}
			}
			for i := range usage.Unpriced {
				use := &usage.Unpriced[i]
				if use.Model == "" {
					use.Model = model
				}
				cost, priced := estimate(*use)
				usage.Estimate += cost
				usage.NoListPrice = usage.NoListPrice || !priced
			}
		} else {
			// Reported as cost, so not to be priced again.
			usage.Unpriced = nil
		}
		addUsage(usagePath, *usage)
	}
	total := earlier
	if usage != nil {
		total += usage.Tokens
	}
	// A harness that reports usage only at the end is stopped here.
	if budget.Max > 0 && total > budget.Max {
		return 1, errors.Join(BudgetError(total, budget.Max), killErr)
	}
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) {
		return exit.ExitCode(), nil
	}
	if waitErr != nil {
		return 1, waitErr
	}
	if formatErr != nil {
		return 1, formatErr
	}
	return 0, nil
}
