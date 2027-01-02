package runner

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
)

const (
	maxControlFile = protocol.MaxControlFileBytes
	defaultSummary = "Every step passed."
)

var (
	varName = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	// FilePath is the form of a factory file a run carries.
	FilePath = regexp.MustCompile(`^(agents|prompts|scripts)/[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

const defaultPath = "/usr/local/bin:/usr/bin:/bin"

// A running step's GitHub token is replaced once it is tokenMaxAge old, half of
// the hour it lasts. The age is checked every tokenCheckInterval, which is also
// how soon a failed replacement is tried again.
var (
	tokenMaxAge        = 30 * time.Minute
	tokenCheckInterval = time.Minute
)

const (
	CloudLauncherEnv         = "MACHINIST_CLOUD_LAUNCHER"
	CloudLeaseEnv            = "MACHINIST_CLOUD_LEASE_FILE"
	CloudUnavailableExitCode = 75
	CloudUnavailableFile     = ".claude-cloud-unavailable"
)

// WorkspaceOptions describes the private directory and credentials of one run.
type WorkspaceOptions struct {
	Request     RunRequest
	Root        string
	GitHubToken string
	// Environment is the base environment: the allowlist and the runner's env.
	Environment []string
	// Home is private to the run unless the runner shares the user's login.
	Home string
}

// Workspace is an empty directory, the control directory beside it and the
// complete environment of the steps. The control directory holds prompt.md and
// the factory's agents/, prompts/ and scripts/, and a step can leave result.md there. scripts/ is first on PATH, so a step runs a script by name. It is outside the
// workspace, so a clone into the workspace never commits it.
type Workspace struct {
	Directory   string
	Control     string
	Environment []string

	// githubRepository records the repository configured by PrepareWorkspace so
	// checkpoint restoration can apply scoped GitHub HTTPS credentials for git
	// fetch without trusting ambient GIT_CONFIG_* overrides.
	githubRepository string

	// githubDirectory holds the token that git and gh read, or is empty when
	// the run keeps one token. It is beside the workspace, never inside it.
	githubDirectory string
}

// PrepareWorkspace makes an empty workspace and writes the prompt beside it.
// Nothing is cloned: checking out a repository is a step like any other.
func PrepareWorkspace(options WorkspaceOptions) (Workspace, error) {
	request := options.Request
	if err := os.MkdirAll(options.Home, 0o700); err != nil {
		return Workspace{}, err
	}
	var paths [2]string
	for index, name := range []string{"workspace", "control"} {
		directory := filepath.Join(options.Root, name)
		if err := os.MkdirAll(directory, 0o700); err != nil {
			return Workspace{}, err
		}
		canonical, err := filepath.EvalSymlinks(directory)
		if err != nil {
			return Workspace{}, err
		}
		paths[index] = canonical
	}
	workspace := Workspace{
		Directory:        paths[0],
		Control:          paths[1],
		githubRepository: request.Repository,
	}
	if err := os.WriteFile(filepath.Join(workspace.Control, "prompt.md"), []byte(request.Prompt), 0o600); err != nil {
		return Workspace{}, err
	}
	if err := writeFiles(workspace.Control, request.Files); err != nil {
		return Workspace{}, err
	}
	if request.Repository != "" && request.GitHubToken != "" && request.RefreshToken != nil {
		workspace.githubDirectory = filepath.Join(filepath.Dir(workspace.Control), "github")
		if err := githubauth.CreateDirectory(workspace.githubDirectory, options.GitHubToken); err != nil {
			return Workspace{}, fmt.Errorf("store the run's GitHub token: %w", err)
		}
	}
	environment, err := stepEnvironment(options, workspace)
	if err != nil {
		return Workspace{}, err
	}
	workspace.Environment = environment
	return workspace, nil
}

// writeFiles writes the factory's agents, prompts and scripts. Scripts are executable.
func writeFiles(control string, files map[string]string) error {
	for path, body := range files {
		if !FilePath.MatchString(path) || strings.Contains(path, "..") {
			return fmt.Errorf("invalid factory file %q", path)
		}
		mode := os.FileMode(0o600)
		if strings.HasPrefix(path, "scripts/") {
			mode = 0o700
		}
		target := filepath.Join(control, filepath.FromSlash(path))
		if err := os.MkdirAll(filepath.Dir(target), 0o700); err != nil {
			return err
		}
		if err := os.WriteFile(target, []byte(body), mode); err != nil {
			return err
		}
	}
	return nil
}

// withScriptsOnPath puts the factory's scripts first on PATH, then the gh that
// uses the run's current token when there is one, and the running machinist's
// own directory last, so a step can call machinist agent-log even
// when machinist is not installed on PATH. When a key is listed twice, a
// process sees the last value.
func withScriptsOnPath(environment []string, workspace Workspace) []string {
	path := defaultPath
	for _, entry := range environment {
		if value, ok := strings.CutPrefix(entry, "PATH="); ok && value != "" {
			path = value
		}
	}
	if workspace.githubDirectory != "" {
		path = filepath.Join(workspace.githubDirectory, "bin") + string(os.PathListSeparator) + path
	}
	path = filepath.Join(workspace.Control, "scripts") + string(os.PathListSeparator) + path
	if executable, err := os.Executable(); err == nil {
		path += string(os.PathListSeparator) + filepath.Dir(executable)
	}
	return append(environment, "PATH="+path)
}

func stepEnvironment(options WorkspaceOptions, workspace Workspace) ([]string, error) {
	request := options.Request
	if err := protocol.ValidateBaseBranch(request.BaseBranch); err != nil {
		return nil, err
	}
	environment := slices.DeleteFunc(SanitizedEnvironment(options.Environment), func(entry string) bool {
		name, _, _ := strings.Cut(entry, "=")
		return name == "MACHINIST_SOURCE_URL" || reservedStepIdentifier(name)
	})
	environment = append(environment,
		"HOME="+options.Home,
		"GIT_CONFIG_GLOBAL=/dev/null",
		"GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME="+request.GitName, "GIT_COMMITTER_NAME="+request.GitName,
		"GIT_AUTHOR_EMAIL="+request.GitEmail, "GIT_COMMITTER_EMAIL="+request.GitEmail,
		"MACHINIST_JOB_ID="+request.TicketID,
		"MACHINIST_RUN_ID="+request.RunID,
		"MACHINIST_PRESET="+request.Preset,
		"MACHINIST_BRANCH="+request.Branch,
		"MACHINIST_BASE_BRANCH="+request.BaseBranch,
		"MACHINIST_BASE_REF="+protocol.BaseRef(request.BaseBranch),
		"MACHINIST_DIR="+workspace.Control,
	)
	if request.ParentTicketID != "" {
		environment = append(environment, "MACHINIST_PARENT_JOB_ID="+request.ParentTicketID)
	}
	if request.MergeSHA != "" {
		environment = append(environment, "MACHINIST_MERGE_SHA="+request.MergeSHA)
	}
	environment = withScriptsOnPath(environment, workspace)
	for _, name := range slices.Sorted(maps.Keys(request.Vars)) {
		if !varName.MatchString(name) {
			return nil, fmt.Errorf("invalid var name %q", name)
		}
		key := "MACHINIST_" + strings.ToUpper(name)
		if reservedStepIdentifier(key) {
			return nil, fmt.Errorf("reserved var name %q", name)
		}
		environment = append(environment, key+"="+request.Vars[name])
	}
	for _, name := range slices.Sorted(maps.Keys(request.Inputs)) {
		if !varName.MatchString(name) || name == "repo" || name == "source_url" {
			return nil, fmt.Errorf("invalid input name %q", name)
		}
		value := request.Inputs[name]
		if strings.ContainsRune(value, '\x00') {
			return nil, fmt.Errorf("invalid input value for %q: contains NUL byte", name)
		}
		environment = append(environment, "MACHINIST_INPUT_"+strings.ToUpper(name)+"="+value)
	}
	if request.Repository != "" {
		github, err := githubauth.GitHubEnvironment(options.GitHubToken, request.Repository)
		if err != nil {
			return nil, err
		}
		environment = append(environment, github...)
	}
	if workspace.githubDirectory != "" {
		environment = append(environment, githubauth.DirectoryVariable+"="+workspace.githubDirectory)
	}
	return environment, nil
}

const (
	checkpointRetryEnv    = "MACHINIST_CHECKPOINT_RETRY"
	ownerTestAmendmentEnv = "MACHINIST_OWNER_TEST_AMENDMENT"
)

func reservedStepIdentifier(name string) bool {
	switch name {
	case "MACHINIST_AGENT", "MACHINIST_JOB_ID", "MACHINIST_RUN_ID", "MACHINIST_PROCESS_OWNER", CloudLauncherEnv, CloudLeaseEnv, revisionContinuationEnv, revisionReviewRetryEnv, checkpointRetryEnv, ownerTestAmendmentEnv:
		return true
	default:
		return false
	}
}

// RunSteps runs the steps of a request in order in a prepared workspace. Each
// step is a new process, and only the workspace carries over. The run ends at
// the first step that exits non-zero or times out. No step can wait for a
// person. The run timeout covers all steps together.
func RunSteps(ctx context.Context, request RunRequest, workspace Workspace, dataDirectory string) RunResult {
	if !ValidRunID(request.RunID) {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("invalid run ID %q", request.RunID)}
	}
	if len(request.Steps) == 0 {
		return RunResult{State: StateFailed, Error: "the preset has no steps"}
	}
	runDirectory := filepath.Join(dataDirectory, "runs", request.RunID)
	if err := createDurableDirectory(runDirectory); err != nil {
		return RunResult{State: StateFailed, Error: fmt.Sprintf("create run directory: %v", err)}
	}
	// Every step appends to one event log, so the sequence numbers stay
	// continuous for the whole run.
	log, err := newEventLogForSteps(filepath.Join(runDirectory, "events.jsonl"), len(request.Steps))
	if err != nil {
		return RunResult{State: StateFailed, Error: err.Error()}
	}

	output := RunResult{State: StateSucceeded}
	results := make([]protocol.StageResult, len(request.Steps))
	for index, step := range request.Steps {
		kind := "step"
		switch {
		case step.Gate != nil:
			kind = "gate"
		case step.Trigger != nil:
			kind = "trigger"
		}
		results[index] = protocol.StageResult{Name: step.Name, Kind: kind, State: protocol.StageSkipped}
	}
	resumeIdx := -1
	checkoutIdx := -1
	if request.ResumeFromStep != "" {
		resumeIdx = stepIndex(request.Steps, request.ResumeFromStep)
		if resumeIdx < 0 {
			_ = log.close()
			return RunResult{State: StateFailed, Error: fmt.Sprintf("resume step %q is not in the preset", request.ResumeFromStep), Stages: results}
		}
		checkoutIdx = stepIndex(request.Steps, "checkout")
	}
	restored := false
	hasRevision := slices.ContainsFunc(request.Steps, func(step Step) bool { return step.RevisionGate })
	reviewCompleted := resumeIdx >= 0 && request.Checkpoint != nil && request.Checkpoint.Revision && !request.RevisionContinuation
	deadline := time.Now().Add(time.Duration(request.TimeoutMillis) * time.Millisecond)
	var cloudUnavailableMarker string
	if slices.ContainsFunc(workspace.Environment, func(entry string) bool { return strings.HasPrefix(entry, CloudLauncherEnv+"=") }) {
		cloudUnavailableMarker = filepath.Join(workspace.Control, CloudUnavailableFile)
	}
	for index, step := range request.Steps {
		if resumeIdx >= 0 && index < resumeIdx && index != checkoutIdx {
			results[index].Outcome = protocol.StageOutcomeResumed
			continue
		}
		if resumeIdx >= 0 && index == resumeIdx && !restored {
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				break
			}
			restored = true
		}
		if step.Gate != nil {
			entry := &results[index]
			if errors.Is(ctx.Err(), context.Canceled) {
				entry.State = string(StateCancelled)
				entry.Error = "run cancelled"
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			_ = log.append("step.started", "", "name="+step.Name)
			var details string
			var extraFiles []string
			if step.Gate.Details != "" {
				if !protocol.ValidControlFileName(step.Gate.Details) {
					entry.State = string(StateFailed)
					entry.Error = fmt.Sprintf("invalid gate details filename %q", step.Gate.Details)
					output.State = StateFailed
					output.FailedStep = step.Name
					output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
					break
				}
				var readErr error
				details, readErr = readControlFile(workspace.Control, step.Gate.Details)
				if readErr != nil {
					entry.State = string(StateFailed)
					entry.Error = fmt.Sprintf("read gate details %s: %v", step.Gate.Details, readErr)
					output.State = StateFailed
					output.FailedStep = step.Name
					output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
					break
				}
				extraFiles = append(extraFiles, step.Gate.Details)
			}
			cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name, extraFiles...)
			if cpErr != nil {
				entry.State = string(StateFailed)
				if errors.Is(cpErr, errCheckpointTooLarge) {
					entry.Error = fmt.Sprintf("cannot pause at gate %s: workspace checkpoint exceeds the %d MiB limit (%v)", step.Name, protocol.MaxPatchBytes>>20, cpErr)
				} else {
					entry.Error = fmt.Sprintf("cannot pause at gate %s: capture workspace checkpoint: %v", step.Name, cpErr)
				}
				output.State = StateFailed
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			entry.State = protocol.StageWaiting
			output.State = StateWaiting
			output.GateStep = step.Name
			output.GateDetails = details
			output.Checkpoint = cp
			break
		}
		if step.Trigger != nil {
			entry := &results[index]
			if errors.Is(ctx.Err(), context.Canceled) {
				entry.State = string(StateCancelled)
				entry.Error = "run cancelled"
				output.State = StateCancelled
				output.FailedStep = step.Name
				output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
				break
			}
			_ = log.append("step.started", "", "name="+step.Name)
			intent := fmt.Sprintf("Trigger preset %s", step.Trigger.Preset)
			if len(step.Trigger.Vars) > 0 {
				parts := make([]string, 0, len(step.Trigger.Vars))
				for _, k := range slices.Sorted(maps.Keys(step.Trigger.Vars)) {
					parts = append(parts, fmt.Sprintf("%s=%s", k, step.Trigger.Vars[k]))
				}
				intent += " (" + strings.Join(parts, ", ") + ")"
			}
			_ = log.appendOutput("stdout", []byte(intent+"\n"))
			_ = log.append("step.trigger", "", intent)
			var vars map[string]string
			if len(step.Trigger.Vars) > 0 {
				vars = maps.Clone(step.Trigger.Vars)
			}
			output.Triggers = append(output.Triggers, protocol.TriggerRequest{
				Step:   step.Name,
				Preset: step.Trigger.Preset,
				Vars:   vars,
			})
			entry.State = string(StateSucceeded)
			continue
		}
		replacedAt := time.Now()
		environment, fresh := freshToken(ctx, request, workspace)
		if !fresh {
			replacedAt = time.Time{}
		}
		workspace.Environment = environment
		stopReplacing := keepTokenFresh(ctx, request, workspace, replacedAt)
		beforeResult, _ := readControlFile(workspace.Control, "result.md")
		_ = os.Remove(filepath.Join(workspace.Control, protocol.OwnerQuestionFile))
		stderr := &lastLine{}
		stopWatching := watchAgents(workspace.Control, log)
		checkpointRetry := restored && index == resumeIdx && request.Checkpoint != nil &&
			request.Checkpoint.Exact && !request.Checkpoint.Revision && request.Checkpoint.FailedStep == step.Name &&
			!request.RevisionContinuation && !request.RevisionReviewRetry
		result, err := runStep(ctx, request, step, workspace, dataDirectory, log, time.Until(deadline), stderr, checkpointRetry)
		stopReplacing()
		stopWatching()
		if result.State == "" {
			result.State = StateFailed
		}
		// The trusted cloud adapter marks only loss of launch availability.
		// An ordinary exit 75, or a provider failure, is not a runner loss.
		var cloudUnavailable bool
		if cloudUnavailableMarker != "" {
			if _, markerErr := os.Lstat(cloudUnavailableMarker); markerErr == nil {
				cloudUnavailable = result.State == StateFailed
				_ = os.Remove(cloudUnavailableMarker)
			}
		}
		if cloudUnavailable {
			result.State = StateCancelled
			err = errors.New("the Claude cloud launcher became unavailable")
		}
		entry := &results[index]
		entry.DurationMillis = result.DurationMillis
		stepUsage(workspace.Control, entry)
		// A script can ignore its agent's exit status, so the budget is held
		// here too.
		overBudget := step.MaxTokens > 0 && entry.Tokens != nil && *entry.Tokens > step.MaxTokens &&
			(result.State == StateSucceeded || result.State == StateFailed)
		if overBudget {
			result.State, result.ExitCode, err = StateFailed, 1, harness.BudgetError(*entry.Tokens, step.MaxTokens)
		}
		entry.State = string(result.State)
		var revisionSource *protocol.Checkpoint
		if step.RevisionGate && (request.RevisionContinuation || request.RevisionReviewRetry) && request.ResumeFromStep == step.Name {
			revisionSource = request.Checkpoint
		}
		pauseRequested := step.RevisionGate && result.State == StateFailed && result.ExitCode == revisionGateExitCode
		if pauseRequested && ctx.Err() == nil {
			checkpoint, pauseErr := captureRevisionCheckpoint(ctx, workspace, request, step.Name)
			if pauseErr == nil {
				details := checkpoint.ControlFiles[protocol.ReviewRoundsFile]
				var rounds []json.RawMessage
				rounds, pauseErr = ValidateRevisionCheckpoint(checkpoint, revisionSource, step.Name, details)
				if pauseErr == nil {
					entry.State = protocol.StageWaiting
					output.State = StateWaiting
					output.GateStep = step.Name
					output.GateDetails = details
					output.Checkpoint = checkpoint
					output.Report = RevisionPauseReport(request.RunID, step.Name, details, rounds)
					break
				}
			}
			err = fmt.Errorf("cannot pause for more review rounds: %w", pauseErr)
		}
		// A step that fails and leaves a question pauses the job for its owner.
		// Approval runs the same step again, so nothing it guards is skipped.
		if result.State == StateFailed && !step.RevisionGate && canCheckpointStep(request.Steps, index) {
			if question, _ := readControlFile(workspace.Control, protocol.OwnerQuestionFile); question != "" {
				if cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name); cpErr == nil {
					entry.State = protocol.StageWaiting
					output.State = StateWaiting
					output.GateStep, output.GateDetails, output.Checkpoint = step.Name, question, cp
					break
				}
			}
		}
		if result.State != StateSucceeded {
			output.State = result.State
			output.FailedStep = step.Name
			if err != nil {
				entry.Error = err.Error()
			}
			// A failed step's own last word on stderr is usually why it failed.
			if said := stderr.String(); said != "" && !overBudget && (result.State == StateFailed || cloudUnavailable) {
				entry.Error = strings.TrimPrefix(entry.Error+": "+said, ": ")
			}
			output.Error = fmt.Sprintf("step %s: %s", step.Name, entry.Error)
			// Keep an explanation the failing step left in result.md.
			if result.State == StateFailed || result.State == StateTimedOut {
				if summary, readErr := readControlFile(workspace.Control, "result.md"); readErr == nil && summary != "" && summary != beforeResult {
					output.Report = &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: summary, FailedStep: step.Name}
				}
			}
			if result.State == StateFailed || result.State == StateTimedOut || cloudUnavailable {
				if canCheckpointStep(request.Steps, index) {
					if reviewCompleted {
						if cp, cpErr := captureRevisionCheckpoint(ctx, workspace, request, step.Name); cpErr == nil && ValidateAcceptedCheckpoint(cp) == nil {
							output.Checkpoint = cp
						}
					} else if !step.RevisionGate {
						if cp, cpErr := captureCheckpoint(workspace, request.Branch, request.BaseBranch, step.Name); cpErr == nil {
							output.Checkpoint = cp
						}
					} else if !pauseRequested && !cloudUnavailable {
						if cp, cpErr := captureRevisionStepCheckpoint(ctx, workspace, request, step.Name, true); cpErr == nil &&
							ValidateRevisionReviewRetry(cp, revisionSource, step.Name, request.Branch) == nil {
							output.Checkpoint = cp
						}
					}
				}
			}
			break
		}
		reviewCompleted = reviewCompleted || step.RevisionGate
		if resumeIdx >= 0 && index == checkoutIdx && index < resumeIdx && !restored {
			if restoreErr := restoreCheckpoint(ctx, workspace, request.Checkpoint, log); restoreErr != nil {
				output.State = StateFailed
				output.FailedStep = request.Steps[resumeIdx].Name
				output.Error = fmt.Sprintf("restore checkpoint: %v", restoreErr)
				break
			}
			restored = true
		}
	}
	if output.State == StateSucceeded && output.Report == nil {
		output.Report, err = finalReport(workspace.Control)
		if err != nil {
			output.State, output.Error = StateFailed, err.Error()
		}
	}
	if hasRevision && output.State != StateWaiting {
		if rounds, roundsErr := readRevisionRounds(workspace.Control); roundsErr == nil {
			if output.Report == nil {
				switch output.State {
				case StateSucceeded:
					output.Report = &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: "Review completed."}
				case StateFailed, StateTimedOut:
					output.Report = &protocol.Report{Outcome: protocol.OutcomeFailed, Summary: output.Error, FailedStep: output.FailedStep}
				}
			}
			if output.Report != nil {
				output.Report.ReviewRounds = rounds
			}
		}
	}
	if err := log.close(); err != nil && output.Error == "" {
		output.Error = err.Error()
	}
	output.Stages = results
	output.Patch = savedPatch(workspace.Control)
	output.Confidence = savedConfidence(workspace.Control)
	if output.State == StateSucceeded {
		output.Ship = handedOver(workspace.Control)
	}
	return output
}

// handedOver is the pull request a step handed to the control plane in
// protocol.ShipFile, or nil. A file that is not valid hands over nothing, so
// the pull request stays open for a person.
func handedOver(control string) *protocol.Ship {
	body, err := readControlFile(control, protocol.ShipFile)
	if err != nil || body == "" {
		return nil
	}
	var request protocol.Ship
	if json.Unmarshal([]byte(body), &request) != nil {
		return nil
	}
	return &request
}

// savedConfidence is the Merge Confidence a step left in the control
// directory, or nil when there is none or it is not valid.
func savedConfidence(control string) *protocol.Confidence {
	body, err := readControlFile(control, protocol.ConfidenceFile)
	if err != nil || body == "" {
		return nil
	}
	confidence, err := protocol.ParseConfidence([]byte(body))
	if err != nil {
		return nil
	}
	return confidence
}

// savedPatch is the change a step saved in the control directory because it
// could not push it, or nil. The workspace is removed after the run, so this is
// the only copy. A patch over protocol.MaxPatchBytes, or one that is not a
// regular file, is not kept.
func savedPatch(control string) []byte {
	path := filepath.Join(control, protocol.PatchFile)
	info, err := os.Lstat(path)
	if err != nil || !info.Mode().IsRegular() || info.Size() == 0 || info.Size() > protocol.MaxPatchBytes {
		return nil
	}
	body, err := os.ReadFile(path)
	if err != nil || len(body) > protocol.MaxPatchBytes {
		return nil
	}
	return body
}

// agentsPoll is how often a running step's agents are read.
const agentsPoll = 500 * time.Millisecond

// watchAgents records a step.agents event whenever the agents the running step
// recorded, or their models, change, so a job shows what is running before the
// step ends. Calling the returned function ends the watch.
func watchAgents(control string, log *eventLog) func() {
	done := make(chan struct{})
	var wait sync.WaitGroup
	wait.Add(1)
	go func() {
		defer wait.Done()
		ticker := time.NewTicker(agentsPoll)
		defer ticker.Stop()
		var last string
		for {
			// A file caught half written does not parse; the next tick reads it.
			var usage harness.Usage
			body, err := readControlFile(control, harness.UsageFile)
			if err == nil && json.Unmarshal([]byte(body), &usage) == nil && len(usage.Agents) > 0 {
				if agents, err := json.Marshal(usage.Agents); err == nil && string(agents) != last {
					last = string(agents)
					_ = log.append(protocol.EventStepAgents, "", last)
				}
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return func() {
		close(done)
		wait.Wait()
	}
}

// stepUsage reads what the step's agent reported, which machinist agent
// leaves in the control directory: its tokens and cost, and the agent,
// harness and model that ran. It removes the file so the next step starts
// without it. A missing or unreadable file reports none.
func stepUsage(control string, entry *protocol.StageResult) {
	body, err := readControlFile(control, harness.UsageFile)
	_ = os.Remove(filepath.Join(control, harness.UsageFile))
	if err != nil || body == "" {
		return
	}
	var usage harness.Usage
	if json.Unmarshal([]byte(body), &usage) != nil {
		return
	}
	entry.Agents = usage.Agents
	if usage.Tokens < 0 || usage.Cost < 0 || (usage.Tokens == 0 && usage.Cost == 0) {
		return
	}
	entry.Tokens, entry.CostUnknown = &usage.Tokens, usage.CostUnknown
	entry.NoListPrice, entry.Unpriced = usage.NoListPrice, usage.Unpriced
	if usage.Estimate > 0 {
		entry.EstimatedCost = &usage.Estimate
	}
	// A harness that reports no cost leaves it unknown, not free.
	if usage.Cost > 0 || !usage.CostUnknown {
		entry.Cost = &usage.Cost
	}
}

// finalReport is the run's result: result.md, or a plain summary.
func finalReport(directory string) (*protocol.Report, error) {
	summary, err := readControlFile(directory, "result.md")
	if err != nil {
		return nil, err
	}
	if summary == "" {
		summary = defaultSummary
	}
	return &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: summary}, nil
}

// readControlFile reads a file a step left for Machinist. A missing file is empty.
func readControlFile(directory, name string) (string, error) {
	path := filepath.Join(directory, name)
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%s is not a regular file", name)
	}
	if info.Size() > maxControlFile {
		return "", fmt.Errorf("%s is larger than %d bytes", name, maxControlFile)
	}
	body, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(string(body)), nil
}

// runStep starts one step with sh -c and waits for it. The step gets the
// prompt on stdin too, so a command such as claude -p can read it there.
// freshToken returns the step environment with a new GitHub token, when the
// run's token came from the control plane and it can make another. If it
// cannot, it returns false and the step keeps the token it had, which may still
// be valid.
func freshToken(ctx context.Context, request RunRequest, workspace Workspace) ([]string, bool) {
	if workspace.githubDirectory == "" {
		return workspace.Environment, false
	}
	token, err := request.RefreshToken(ctx)
	if err != nil || githubauth.ReplaceToken(workspace.githubDirectory, token) != nil || githubauth.SetStepToken(workspace.githubDirectory, token) != nil {
		return workspace.Environment, false
	}
	fresh := make([]string, len(workspace.Environment))
	for index, entry := range workspace.Environment {
		switch {
		case strings.HasPrefix(entry, "GH_TOKEN="):
			entry = "GH_TOKEN=" + token
		case strings.HasPrefix(entry, "GITHUB_TOKEN="):
			entry = "GITHUB_TOKEN=" + token
		}
		fresh[index] = entry
	}
	return fresh, true
}

// keepTokenFresh replaces the token that git and gh read while a step runs, so
// a step can outlast the hour one token lasts. It compares wall clock times,
// because a token also ages while the machine sleeps. The returned function
// stops it and waits for it.
func keepTokenFresh(ctx context.Context, request RunRequest, workspace Workspace, replacedAt time.Time) func() {
	if workspace.githubDirectory == "" {
		return func() {}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(tokenCheckInterval)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			now := time.Now()
			if now.Round(0).Sub(replacedAt.Round(0)) < tokenMaxAge {
				continue
			}
			token, err := request.RefreshToken(ctx)
			if err == nil && githubauth.ReplaceToken(workspace.githubDirectory, token) == nil {
				replacedAt = now
			}
		}
	}()
	return func() {
		cancel()
		<-done
	}
}

// stepOverrideEnvironment builds a step's environment from the workspace base,
// replacing any inherited MACHINIST_HARNESS, MACHINIST_MODEL,
// MACHINIST_EFFORT, MACHINIST_TRANSPORT or
// MACHINIST_MAX_TOKENS with the step's own (or omitting them when unset). The checkpoint retry marker
// and the owner's test amendment are always removed here and may only be added
// for the restored step itself.
func stepOverrideEnvironment(base []string, step Step) []string {
	env := make([]string, 0, len(base)+4)
	for _, entry := range base {
		if strings.HasPrefix(entry, "MACHINIST_HARNESS=") || strings.HasPrefix(entry, "MACHINIST_MODEL=") || strings.HasPrefix(entry, "MACHINIST_EFFORT=") || strings.HasPrefix(entry, "MACHINIST_TRANSPORT=") || strings.HasPrefix(entry, harness.MaxTokensEnv+"=") || strings.HasPrefix(entry, checkpointRetryEnv+"=") || strings.HasPrefix(entry, ownerTestAmendmentEnv+"=") {
			continue
		}
		env = append(env, entry)
	}
	if step.Harness != "" {
		env = append(env, "MACHINIST_HARNESS="+step.Harness)
	}
	if step.Model != "" {
		env = append(env, "MACHINIST_MODEL="+step.Model)
	}
	if step.Effort != "" {
		env = append(env, "MACHINIST_EFFORT="+step.Effort)
	}
	if step.Transport != "" {
		env = append(env, "MACHINIST_TRANSPORT="+step.Transport)
	}
	if step.MaxTokens > 0 {
		env = append(env, harness.MaxTokensEnv+"="+strconv.FormatInt(step.MaxTokens, 10))
	}
	return env
}

func runStep(ctx context.Context, request RunRequest, step Step, workspace Workspace, dataDirectory string, log *eventLog, remaining time.Duration, stderr io.Writer, checkpointRetry bool) (Result, error) {
	if remaining <= 0 {
		return Result{State: StateTimedOut}, errors.New("the run timed out before this step started")
	}
	timeout := remaining
	if step.TimeoutMillis > 0 {
		timeout = min(timeout, time.Duration(step.TimeoutMillis)*time.Millisecond)
	}
	idle := DefaultIdleTimeout
	if step.IdleTimeoutMillis > 0 {
		idle = time.Duration(step.IdleTimeoutMillis) * time.Millisecond
	}
	if idle >= timeout {
		idle = 0
	}
	if err := log.append("step.started", "", "name="+step.Name); err != nil {
		return Result{}, err
	}
	environment := stepOverrideEnvironment(workspace.Environment, step)
	if checkpointRetry {
		environment = append(environment, checkpointRetryEnv+"=1")
		if request.OwnerTestAmendment != "" {
			environment = append(environment, ownerTestAmendmentEnv+"="+request.OwnerTestAmendment)
		}
	}
	if step.RevisionGate && request.ResumeFromStep == step.Name {
		switch {
		case request.RevisionReviewRetry:
			environment = append(environment, revisionReviewRetryEnv+"=1")
		case request.RevisionContinuation:
			environment = append(environment, revisionContinuationEnv+"=1")
		}
	}
	return Execute(ctx, Options{
		Environment:   environment,
		Prompt:        request.Prompt,
		RunID:         request.RunID,
		Command:       Command{Name: step.Name, Args: []string{"sh", "-e", "-c", step.Run}, Timeout: timeout, IdleTimeout: idle, ActivityFile: filepath.Join(workspace.Control, harness.ActivityFile)},
		Directory:     workspace.Directory,
		DataDirectory: dataDirectory,
		Stdout:        io.Discard,
		Stderr:        stderr,
		log:           log,
	})
}

const (
	// lastLineKept is how much of a step's stderr is kept to find its last line.
	lastLineKept = 4096
	// lastLineShown caps the last line a failed step's error carries.
	lastLineShown = 300
)

// lastLine keeps the end of what a step writes, so a failed step's error can
// carry the last line it wrote.
type lastLine struct {
	mu   sync.Mutex
	tail []byte
}

func (l *lastLine) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.tail = append(l.tail, p...)
	if extra := len(l.tail) - lastLineKept; extra > 0 {
		l.tail = append(l.tail[:0], l.tail[extra:]...)
	}
	return len(p), nil
}

// String is the last line that is not blank, or "" when there is none. A long
// line keeps its end, where a message usually says what went wrong.
func (l *lastLine) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	text := strings.TrimRight(string(l.tail), " \t\r\n")
	if index := strings.LastIndexByte(text, '\n'); index >= 0 {
		text = text[index+1:]
	}
	text = strings.TrimSpace(text)
	if len(text) > lastLineShown {
		text = "…" + strings.ToValidUTF8(text[len(text)-lastLineShown:], "")
	}
	return text
}
