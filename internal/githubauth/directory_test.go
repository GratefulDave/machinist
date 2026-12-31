package githubauth

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestAgentEnvironmentSwapsTheStepsTokenForGhConfiguration(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "with 'quotes' and spaces")
	if err := CreateDirectory(directory, "ghs_step"); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name string
		env  map[string]string
		want []string
	}{
		{"one token for the run", map[string]string{"GH_TOKEN": "ghs_step"}, nil},
		{"the step's token", map[string]string{DirectoryVariable: directory, "GH_TOKEN": "ghs_step"}, []string{"GH_TOKEN=", "GITHUB_TOKEN=", "GH_CONFIG_DIR=" + directory}},
		{"no token", map[string]string{DirectoryVariable: directory}, []string{DirectoryVariable + "="}},
		{"another token", map[string]string{DirectoryVariable: directory, "GH_TOKEN": "ghp_own"}, nil},
		{"inside an agent", map[string]string{DirectoryVariable: directory, "GH_CONFIG_DIR": directory}, nil},
	} {
		if got := AgentEnvironment(func(name string) string { return test.env[name] }); !slices.Equal(got, test.want) {
			t.Errorf("%s: %q, want %q", test.name, got, test.want)
		}
	}
}

// An agent that has been running since before the token was replaced uses the
// new one, whatever its shells do to PATH.
func TestAnAgentUsesTheReplacedToken(t *testing.T) {
	directory := filepath.Join(t.TempDir(), "github")
	if err := CreateDirectory(directory, "ghs_step"); err != nil {
		t.Fatal(err)
	}
	environment, err := GitHubEnvironment("ghs_step", "owner/repo")
	if err != nil {
		t.Fatal(err)
	}
	environment = append(environment, DirectoryVariable+"="+directory)
	environment = append(environment, AgentEnvironment(func(name string) string {
		return map[string]string{DirectoryVariable: directory, "GH_TOKEN": "ghs_step"}[name]
	})...)
	environment = append(environment, "PATH="+os.Getenv("PATH"), "HOME="+t.TempDir())
	if err := ReplaceToken(directory, "ghs_next"); err != nil {
		t.Fatal(err)
	}
	if err := ReplaceToken(directory, ""); err == nil {
		t.Fatal("an empty token replaced a good one")
	}

	fill := exec.Command("git", "credential", "fill")
	fill.Env = environment
	fill.Dir = t.TempDir()
	fill.Stdin = strings.NewReader("protocol=https\nhost=github.com\npath=owner/repo.git\n\n")
	if output, err := fill.CombinedOutput(); err != nil || !strings.Contains(string(output), "password=ghs_next\n") {
		t.Fatalf("git credential fill: %v\n%s", err, output)
	}

	gh, err := exec.LookPath("gh")
	if err != nil {
		t.Skip("gh is not installed")
	}
	command := exec.Command(gh, "auth", "token")
	command.Env = environment
	if output, err := command.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != "ghs_next" {
		t.Fatalf("gh auth token: %v\n%s", err, output)
	}
}
