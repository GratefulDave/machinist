package cli

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/harness"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/runner"
	"github.com/spf13/cobra"
)

// newAgentCommand runs one of the factory's agents inside a step. A preset
// step with agent: <name> runs it.
func newAgentCommand(options *commandOptions) *cobra.Command {
	return &cobra.Command{
		Use:   "agent <name>",
		Short: "Run one of the factory's agents inside a step",
		Long: "Run the agent in $MACHINIST_DIR/agents/<name>.md on the job's prompt. Its system prompt is where it is working, " +
			"then prompts/rules.md if there is one, then the agent file's prompt. MACHINIST_HARNESS and MACHINIST_MODEL, when set, " +
			"override the harness and model from the agent file. Progress prints as readable lines, " +
			"and the tokens and cost the agent reports are recorded. It exits with the agent's exit code.",
		Args: cobra.ExactArgs(1),
		RunE: func(command *cobra.Command, args []string) error {
			control := os.Getenv("MACHINIST_DIR")
			if control == "" {
				return errors.New("machinist agent runs inside a step, where MACHINIST_DIR is set")
			}
			system, task, agent, err := agentTurn(control, args[0])
			if err != nil {
				return err
			}
			budget, err := agentBudget(agent)
			if err != nil {
				return err
			}
			if agent.Harness == "agy" {
				agent.LogFile = filepath.Join(control, "agy-cli.log")
				// An earlier agent's log would name its model, not this one's.
				_ = os.Remove(agent.LogFile)
			}
			argv, stdin := agent.Command(system, task)
			if agent.IsClaudeCloud() {
				useProgram := false
				if agent.Program != "" {
					if agent.Program != harness.CloudStageScript {
						useProgram = true
					} else if _, statErr := os.Stat(filepath.Join(control, "scripts", harness.CloudStageScript)); statErr == nil {
						useProgram = true
					} else if _, lookErr := exec.LookPath(agent.Program); lookErr == nil {
						useProgram = true
					}
				}
				if !useProgram {
					launcher := strings.TrimSpace(os.Getenv(runner.CloudLauncherEnv))
					if launcher == "" {
						return fmt.Errorf("agent %s requires Claude VM launcher (%s is not set)", agent.Name, runner.CloudLauncherEnv)
					}
					argv, stdin = (harness.Claude{}).CloudCommand(launcher, harness.Request{
						System: system,
						Prompt: task,
						Model:  agent.Model,
						Effort: agent.Effort,
					})
				}
			}
			usagePath := filepath.Join(control, harness.UsageFile)
			harness.RecordAgent(usagePath, protocol.Agent{Name: agent.Name, Harness: agent.Harness, Model: agent.Model, Effort: agent.Effort, Transport: agent.Transport, Command: agent.Program})
			// Claude can stop background work after ten minutes and still exit
			// successfully. Leave the deadline to the runner unless overridden.
			env := []string{"MACHINIST_AGENT=" + agent.Name}
			const wait = "CLAUDE_CODE_PRINT_BG_WAIT_CEILING_MS"
			if _, set := os.LookupEnv(wait); agent.Harness == "claude" && !set {
				env = append(env, wait+"=0")
			}
			if agent.Harness == "claude" {
				env = append(env, harness.CodeModeEnv)
			}
			env = append(env, githubauth.AgentEnvironment(os.Getenv)...)
			code, err := harness.Run(command.Context(), agent.Format(), budget, argv, strings.NewReader(stdin), options.stdout, options.stderr, usagePath, env...)
			if err != nil {
				return fmt.Errorf("agent %s: %w", agent.Name, err)
			}
			if code != 0 {
				if code == runner.CloudUnavailableExitCode && agent.IsClaudeCloud() && os.Getenv(runner.CloudLauncherEnv) != "" {
					if err := os.WriteFile(filepath.Join(control, runner.CloudUnavailableFile), nil, 0o600); err != nil {
						return fmt.Errorf("mark Claude cloud stage unavailable: %w", err)
					}
				}
				return &runner.OutcomeError{State: runner.State(fmt.Sprintf("agent %s exited with status %d", agent.Name, code)), ExitCode: code}
			}
			return nil
		},
	}
}

// agentBudget enforces max_tokens for an agent, also refusing Claude VM
// execution selected via transport: vm without a claude-cloud-* wrapper.
func agentBudget(agent harness.Agent) (harness.Budget, error) {
	if os.Getenv(harness.MaxTokensEnv) != "" && agent.IsClaudeCloud() {
		return harness.Budget{}, harness.ErrCloudBudget
	}
	return stepBudget(agent.Program)
}

// stepBudget is the step's max_tokens budget for program, which the runner
// passes in the environment. One that cannot be read or kept stops the agent
// rather than lifting the limit.
func stepBudget(program string) (harness.Budget, error) {
	value := os.Getenv(harness.MaxTokensEnv)
	if value == "" {
		return harness.Budget{}, nil
	}
	limit, err := strconv.ParseInt(value, 10, 64)
	if err != nil || limit <= 0 {
		return harness.Budget{}, fmt.Errorf("%s must be a positive number of tokens, not %q", harness.MaxTokensEnv, value)
	}
	// A factory does not load with a budget on a cloud agent it can find. This
	// stops one it cannot.
	if harness.CloudProgram(program) {
		return harness.Budget{}, harness.ErrCloudBudget
	}
	return harness.Budget{Max: limit, Kill: runner.KillProcessTree}, nil
}

// agentTurn reads the agent file and builds its system prompt and task.
func agentTurn(control, name string) (system, task string, agent harness.Agent, err error) {
	body, err := os.ReadFile(filepath.Join(control, "agents", name+".md"))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("agent %s is not in the factory's agents/: %w", name, err)
	}
	agent, err = harness.ParseAgent(name, string(body))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("agents/%s.md: %w", name, err)
	}
	agent, err = agent.OverrideWithOptions(
		strings.TrimSpace(os.Getenv("MACHINIST_HARNESS")),
		strings.TrimSpace(os.Getenv("MACHINIST_TRANSPORT")),
		strings.TrimSpace(os.Getenv("MACHINIST_MODEL")),
		strings.TrimSpace(os.Getenv("MACHINIST_EFFORT")),
	)
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("MACHINIST_HARNESS: %w", err)
	}
	header := fmt.Sprintf("You are working in a clone of %s on branch %s.",
		os.Getenv("MACHINIST_REPO"), os.Getenv("MACHINIST_BRANCH"))
	if baseBranch := os.Getenv("MACHINIST_BASE_BRANCH"); baseBranch != "" {
		baseRef := os.Getenv("MACHINIST_BASE_REF")
		if baseRef == "" {
			baseRef = protocol.BaseRef(baseBranch)
		}
		header += fmt.Sprintf("\nThe target base branch is %s (base ref: %s).", baseBranch, baseRef)
	}
	header += fmt.Sprintf("\nThe control directory is %s. Files named below without a path are there.", control)
	parts := []string{header}
	if rules, err := os.ReadFile(filepath.Join(control, "prompts", "rules.md")); err == nil && strings.TrimSpace(string(rules)) != "" {
		parts = append(parts, strings.TrimSpace(string(rules)))
	}
	parts = append(parts, agent.Prompt)
	prompt, err := os.ReadFile(filepath.Join(control, "prompt.md"))
	if err != nil {
		return "", "", harness.Agent{}, fmt.Errorf("read the job's prompt: %w", err)
	}
	return strings.Join(parts, "\n\n"), string(prompt), agent, nil
}
