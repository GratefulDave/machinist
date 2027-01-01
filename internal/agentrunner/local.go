package agentrunner

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"time"

	"github.com/owainlewis/machinist/internal/config"
	"github.com/owainlewis/machinist/internal/runner"
)

// The only variables a step inherits from the runner, besides the runner's env.
var environmentAllowlist = []string{"PATH", "LANG", "TMPDIR", "HTTP_PROXY", "HTTPS_PROXY", "NO_PROXY", "http_proxy", "https_proxy", "no_proxy", "SSL_CERT_FILE", "SSL_CERT_DIR", "NODE_EXTRA_CA_CERTS"}

// A login run keeps the OS user's identity, so a tool can find its login.
var loginAllowlist = []string{"USER", "LOGNAME"}

// Local runs each step as a process on this machine, in a private directory.
type Local struct {
	config config.Runner
	getenv func(string) string
}

// NewLocal checks that every variable this runner passes to steps is set.
// GH_TOKEN is optional: a control plane with a GitHub App sends each run a
// token of its own.
func NewLocal(runnerConfig config.Runner) (*Local, error) {
	local := &Local{config: runnerConfig, getenv: os.Getenv}
	for _, name := range runnerConfig.Env {
		if local.getenv(name) == "" {
			return nil, fmt.Errorf("env: %s is not set; export %s, remove it from env in runner.yaml, or set env: [] and login: true in runner.yaml to use a local CLI login", name, name)
		}
	}
	return local, nil
}

func (l *Local) environment(names []string) []string {
	environment := []string{}
	for _, name := range names {
		if value := l.getenv(name); value != "" {
			environment = append(environment, name+"="+value)
		}
	}
	return environment
}

func (l *Local) workspaceOptions(request runner.RunRequest, root string) (runner.WorkspaceOptions, error) {
	token, err := runner.RunToken(request, l.getenv("GH_TOKEN"))
	if err != nil {
		return runner.WorkspaceOptions{}, err
	}
	options := runner.WorkspaceOptions{Request: request, Root: root, GitHubToken: token, Home: filepath.Join(root, "home")}
	options.Environment = append(l.environment(environmentAllowlist), l.environment(l.config.Env)...)
	if l.config.Login {
		options.Environment = append(options.Environment, l.environment(loginAllowlist)...)
		home, err := os.UserHomeDir()
		if err != nil {
			return options, fmt.Errorf("find user home directory: %w", err)
		}
		options.Home = home
	}
	return options, nil
}

// Execute prepares an empty workspace, runs the steps and removes the
// workspace and private home, including anything a step wrote there.
func (l *Local) Execute(ctx context.Context, request runner.RunRequest) runner.RunResult {
	failure := func(err error) runner.RunResult {
		state := runner.StateFailed
		if ctx.Err() != nil {
			state = runner.StateCancelled
		}
		return runner.RunResult{State: state, Error: err.Error()}
	}
	if !runner.ValidRunID(request.RunID) {
		return failure(fmt.Errorf("invalid run ID %q", request.RunID))
	}
	// Recovery must be able to find a run even if the daemon dies while
	// preparing its workspace, before RunSteps opens the event log.
	if err := os.MkdirAll(filepath.Join(l.config.DataDirectory, "runs", request.RunID), 0o700); err != nil {
		return failure(err)
	}
	root := filepath.Join(l.config.DataDirectory, "work", request.RunID)
	if err := os.MkdirAll(root, 0o700); err != nil {
		return failure(err)
	}
	defer os.RemoveAll(root)
	launcher := l.cloudLauncher()
	var lease *os.File
	if launcher != "" {
		var err error
		lease, err = holdCloudLease(root)
		if err != nil {
			return failure(fmt.Errorf("start Claude cloud lease: %w", err))
		}
		defer lease.Close()
		defer func() {
			finish, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
			defer cancel()
			if err := runHostCommand(finish, launcher, "--finish", request.TicketID, request.RunID); err != nil {
				fmt.Fprintf(os.Stderr, "machinist: could not finalize Claude cloud lease for %s: %v\n", request.RunID, err)
			}
		}()
	}
	options, err := l.workspaceOptions(request, root)
	if err != nil {
		return failure(err)
	}
	workspace, err := runner.PrepareWorkspace(options)
	if err != nil {
		return failure(err)
	}
	if lease != nil {
		workspace.Environment = append(workspace.Environment,
			runner.CloudLauncherEnv+"="+launcher,
			runner.CloudLeaseEnv+"="+lease.Name(),
		)
	}
	return runner.RunSteps(ctx, request, workspace, l.config.DataDirectory)
}

// Only the explicit launcher probe opts a local runner into lease management.
func (l *Local) cloudLauncher() string {
	argv := l.config.LabelProbes["claude-cloud"]
	if len(argv) == 2 && filepath.IsAbs(argv[0]) && argv[1] == "--probe" {
		return argv[0]
	}
	return ""
}

func holdCloudLease(root string) (*os.File, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	file, err := os.CreateTemp(root, ".claude-cloud-lease-*")
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		_ = file.Close()
		return nil, err
	}
	return file, nil
}

// runHostCommand is bounded even if the probe or finalizer starts children.
func runHostCommand(ctx context.Context, argv ...string) error {
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
	return cmd.Run()
}
