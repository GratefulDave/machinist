package githubauth

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

// DirectoryVariable names a run's private GitHub directory in the step
// environment. It is set only for a run whose token is replaced while a step
// runs, because a process that is already running keeps the environment it
// started with. The directory holds:
//
//   - token: the run's current token, which the git credential helper reads
//   - step-token: the token the current step's environment holds
//   - hosts.yml and config.yml: the current token as a gh configuration
//   - bin/gh: runs the real gh with the current token
//
// The current token replaces only the one Machinist gave the step. A command
// with no GH_TOKEN, or with one of its own, does not get it.
const DirectoryVariable = "MACHINIST_GITHUB_DIR"

// ghWrapper looks for gh only after its own directory on PATH, so a factory
// script named gh, which comes before it, can still call gh.
const ghWrapper = `#!/bin/sh
bin=${0%/*}
if [ -n "$GH_TOKEN" ] && [ "$GH_TOKEN" = "$(cat "$bin/../step-token")" ]; then
  GH_TOKEN=$(cat "$bin/../token") || exit 1
  GITHUB_TOKEN=$GH_TOKEN
  export GH_TOKEN GITHUB_TOKEN
fi
after=
IFS=:
for directory in $PATH; do
  if [ "$directory" = "$bin" ]; then
    after=1
  elif [ -n "$after" ] && [ -f "$directory/gh" ] && [ -x "$directory/gh" ]; then
    exec "$directory/gh" "$@"
  fi
done
echo "gh: command not found" >&2
exit 127
`

// CreateDirectory makes a run's GitHub directory with its first token.
func CreateDirectory(directory, token string) error {
	if err := os.MkdirAll(filepath.Join(directory, "bin"), 0o700); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(directory, "bin", "gh"), []byte(ghWrapper), 0o700); err != nil {
		return err
	}
	// The version stops gh from migrating hosts.yml, which calls GitHub.
	if err := os.WriteFile(filepath.Join(directory, "config.yml"), []byte("version: \"1\"\n"), 0o600); err != nil {
		return err
	}
	if err := ReplaceToken(directory, token); err != nil {
		return err
	}
	return SetStepToken(directory, token)
}

// ReplaceToken makes token the one that git and gh use from now on, in
// processes that are already running too.
func ReplaceToken(directory, token string) error {
	if token == "" || strings.ContainsAny(token, "\r\n\x00") {
		return errors.New("invalid GitHub token")
	}
	if err := replaceFile(filepath.Join(directory, "token"), token); err != nil {
		return err
	}
	hosts := fmt.Sprintf("github.com:\n    oauth_token: %s\n    git_protocol: https\n", strconv.Quote(token))
	return replaceFile(filepath.Join(directory, "hosts.yml"), hosts)
}

// SetStepToken records the token that the next step's environment holds.
func SetStepToken(directory, token string) error {
	return replaceFile(filepath.Join(directory, "step-token"), token)
}

// replaceFile swaps in a whole new private file, so a reader never sees half
// of one.
func replaceFile(path, body string) error {
	file, err := os.CreateTemp(filepath.Dir(path), ".new-*")
	if err != nil {
		return err
	}
	defer os.Remove(file.Name())
	_, err = file.WriteString(body)
	if err := errors.Join(err, file.Close()); err != nil {
		return err
	}
	return os.Rename(file.Name(), path)
}

// AgentEnvironment is what an agent's environment changes for a run with a
// GitHub directory. The shells an agent opens can reorder PATH and so miss
// bin/gh, and gh prefers GH_TOKEN to its configuration. So the agent gets the
// configuration in place of the token. An agent started without a token does
// not learn where the token is.
func AgentEnvironment(getenv func(string) string) []string {
	directory, token := getenv(DirectoryVariable), getenv("GH_TOKEN")
	if directory == "" || getenv("GH_CONFIG_DIR") == directory {
		return nil
	}
	if token == "" {
		return []string{DirectoryVariable + "="}
	}
	if given, err := os.ReadFile(filepath.Join(directory, "step-token")); err != nil || string(given) != token {
		return nil
	}
	return []string{"GH_TOKEN=", "GITHUB_TOKEN=", "GH_CONFIG_DIR=" + directory}
}
