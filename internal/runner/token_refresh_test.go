package runner

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// A step that outlasts its first token keeps reaching GitHub: git and gh, in a
// shell that started with the old token, get the new one.
func TestARunningStepOutlastsItsGitHubToken(t *testing.T) {
	const (
		repo  = "owner/repo"
		first = "ghs_first_token"
		next  = "ghs_next_token"
	)
	maxAge, checkInterval := tokenMaxAge, tokenCheckInterval
	tokenMaxAge, tokenCheckInterval = 50*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { tokenMaxAge, tokenCheckInterval = maxAge, checkInterval })

	server := newAuthGitHTTPSServer(t, repo, first, true)
	output := t.TempDir()
	expired := filepath.Join(output, "expired")
	started := filepath.Join(output, "started")
	// This gh stands in for the real one, which reads GH_TOKEN.
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "gh"), []byte("#!/bin/sh\nprintf '%s %s %s' \"$GH_TOKEN\" \"$GITHUB_TOKEN\" \"$*\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}

	request := stepsRequest(Step{Name: "long", Run: `
out='` + output + `'
remote='https://github.com/` + repo + `.git'
git ls-remote "$remote" HEAD
touch "$out/started"
while [ ! -f "$out/expired" ]; do sleep 0.02; done
tries=0
until git ls-remote "$remote" HEAD 2>/dev/null; do
  tries=$((tries + 1))
  [ "$tries" -lt 200 ]
  sleep 0.02
done
gh pr view "two words" > "$out/gh"
GH_TOKEN=their-own gh > "$out/gh-own"
(unset GH_TOKEN GITHUB_TOKEN; gh > "$out/gh-none")
if (unset GH_TOKEN GITHUB_TOKEN; git ls-remote "$remote" HEAD) 2>/dev/null; then exit 8; fi
if git ls-remote https://github.com/owner/other.git 2>/dev/null; then exit 9; fi
ls -l "$MACHINIST_GITHUB_DIR/token" "$MACHINIST_GITHUB_DIR/hosts.yml" "$MACHINIST_GITHUB_DIR/step-token" > "$out/modes"
`})
	request.Repository = repo
	request.GitHubToken = first
	calls := 0
	request.RefreshToken = func(context.Context) (string, error) {
		calls++
		switch calls {
		case 1:
			return first, nil
		case 2:
			// The step uses the first token once. Then it stops working, and the
			// first try for another fails.
			for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
				if _, err := os.Stat(started); err == nil {
					break
				}
			}
			server.setExpectedToken(next)
			if err := os.WriteFile(expired, nil, 0o600); err != nil {
				t.Error(err)
			}
			return "", errors.New("control plane unreachable")
		default:
			return next, nil
		}
	}
	root, data := t.TempDir(), t.TempDir()
	environment := server.baseEnv()
	environment[0] = "PATH=" + bin + ":" + os.Getenv("PATH")
	workspace, err := PrepareWorkspace(WorkspaceOptions{Request: request, Root: root, GitHubToken: first, Environment: environment, Home: filepath.Join(root, "home")})
	if err != nil {
		t.Fatal(err)
	}
	if result := RunSteps(t.Context(), request, workspace, data); result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	for name, want := range map[string]string{
		"gh":      next + " " + next + " pr view two words",
		"gh-own":  "their-own " + first + " ",
		"gh-none": "  ",
	} {
		if got, err := os.ReadFile(filepath.Join(output, name)); err != nil || string(got) != want {
			t.Errorf("%s = %q, err = %v, want %q", name, got, err, want)
		}
	}
	if leaked := server.leakedAuthCount.Load(); leaked != 0 {
		t.Errorf("the token reached another repository %d times", leaked)
	}
	modes, _ := os.ReadFile(filepath.Join(output, "modes"))
	if strings.Count(string(modes), "-rw-------") != 3 {
		t.Errorf("token files are not private:\n%s", modes)
	}
	// No token is left in the workspace, the control directory or the run's log.
	for _, directory := range []string{workspace.Directory, workspace.Control, data} {
		err := filepath.WalkDir(directory, func(path string, entry os.DirEntry, err error) error {
			if err != nil || !entry.Type().IsRegular() {
				return err
			}
			body, err := os.ReadFile(path)
			if strings.Contains(string(body), "ghs_") {
				t.Errorf("%s holds a token", path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// Only a runner that can get new tokens stores one.
func TestARunThatKeepsOneTokenStoresNone(t *testing.T) {
	request := stepsRequest(Step{Name: "look", Run: `test -z "${MACHINIST_GITHUB_DIR+set}"`})
	request.GitHubToken = "ghs_only"
	result, workspace := run(t, request)
	if result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(workspace.Control), "github")); !os.IsNotExist(err) {
		t.Fatalf("err = %v", err)
	}
}

func TestAStepWithNoLimitsIsNotStopped(t *testing.T) {
	step := Step{Name: "quiet", Run: "sleep 0.5", TimeoutMillis: protocol.NoLimit.Milliseconds(), IdleTimeoutMillis: protocol.NoLimit.Milliseconds()}
	request := stepsRequest(step)
	request.TimeoutMillis = protocol.NoLimit.Milliseconds()
	if result, _ := run(t, request); result.State != StateSucceeded {
		t.Fatalf("result = %+v", result)
	}
	// No time limit does not turn off the silence limit.
	request.Steps[0].IdleTimeoutMillis = 100
	if result, _ := run(t, request); result.State != StateTimedOut || !strings.Contains(result.Error, "printing nothing") {
		t.Fatalf("result = %+v", result)
	}
}
