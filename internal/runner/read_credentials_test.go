package runner

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/githubauth"
	"github.com/owainlewis/machinist/internal/protocol"
)

func TestRefreshCredentialsRotatesAndRevokesReads(t *testing.T) {
	base, err := githubauth.GitHubEnvironmentWithReads("primary-old", "owner/main", map[string]string{"owner/old": "read-old"})
	if err != nil {
		t.Fatal(err)
	}
	request := RunRequest{Repository: "owner/main", GitHubToken: "primary-old", GitHubReadTokens: map[string]string{"owner/old": "read-old"}}
	calls := 0
	request.RefreshCredentials = func(context.Context) (protocol.GitHubToken, error) {
		calls++
		if calls == 2 {
			return protocol.GitHubToken{}, errors.New("unreachable")
		}
		return protocol.GitHubToken{Token: "primary-new", ReadTokens: map[string]string{"owner/new": "read-new"}}, nil
	}
	base = append(base, "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1")
	fresh := freshToken(t.Context(), request, base)
	fresh = freshToken(t.Context(), request, fresh)
	if lastEnvValue(fresh, "GIT_CONFIG_GLOBAL") != "/dev/null" || lastEnvValue(fresh, "GIT_CONFIG_NOSYSTEM") != "1" {
		t.Fatal("refresh lost Git configuration isolation")
	}
	for _, tc := range []struct{ path, want string }{{"owner/main", "primary-new"}, {"owner/new", ""}, {"owner/old", ""}} {
		cmd := exec.Command("git", "credential", "fill")
		cmd.Env = append(os.Environ(), append([]string{"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, fresh...)...)
		cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=" + tc.path + "\n\n")
		out, err := cmd.Output()
		if tc.want == "" {
			if err == nil || strings.Contains(string(out), "password=") {
				t.Fatalf("revoked repository got a credential")
			}
		} else if err != nil || !strings.Contains(string(out), "password="+tc.want+"\n") {
			t.Fatalf("wrong credential for %s: %v", tc.path, err)
		}
	}
}

func TestCheckpointFetchDoesNotUseReadCredentials(t *testing.T) {
	env, err := githubauth.GitHubEnvironmentWithReads("primary", "owner/main", map[string]string{"owner/other": "read-secret"})
	if err != nil {
		t.Fatal(err)
	}
	workspace := Workspace{Environment: env, githubRepository: "owner/main"}
	fetch := checkpointFetchGitEnv(checkpointGitEnv(env), workspace)
	for _, tc := range []struct{ path, want string }{{"owner/main", "primary"}, {"owner/other", ""}} {
		cmd := exec.Command("git", "credential", "fill")
		cmd.Env = append(os.Environ(), append([]string{"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, fetch...)...)
		cmd.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=" + tc.path + "\n\n")
		out, err := cmd.Output()
		if tc.want == "" {
			if err == nil || strings.Contains(string(out), "password=") {
				t.Fatal("checkpoint fetch received a dependency credential")
			}
		} else if err != nil || !strings.Contains(string(out), "password="+tc.want+"\n") {
			t.Fatalf("checkpoint primary credential unavailable: %v", err)
		}
	}
}

func TestMountedWorkspaceReadOnlyAndReservedEnvironment(t *testing.T) {
	request := stepsRequest(Step{Name: "test", Run: "true"})
	request.GitHubReadTokens = map[string]string{"owner/other": "read-secret"}
	root := t.TempDir()
	workspace, err := PrepareWorkspace(WorkspaceOptions{Request: request, Root: root, Home: filepath.Join(root, "home"), Environment: []string{"MACHINIST_GITHUB_READ_999=inherited-secret", "GH_TOKEN=inherited-secret"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range workspace.Environment {
		if strings.Contains(entry, "inherited-secret") {
			t.Fatal("inherited credential survived")
		}
	}
	if lastEnvValue(workspace.Environment, "GH_TOKEN") != "" || lastEnvValue(workspace.Environment, "MACHINIST_GITHUB_READ_0") != "read-secret" {
		t.Fatal("read-only environment not applied")
	}
}
