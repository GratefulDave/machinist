package githubauth

import (
	"os"
	"os/exec"
	"strings"
	"testing"
)

func TestReadCredentialsGitFill(t *testing.T) {
	for _, primary := range []string{"primary-token", ""} {
		env, err := GitHubEnvironmentWithReads(primary, "owner/main", map[string]string{"owner/dependency": "read-$'token"})
		if err != nil {
			t.Fatal(err)
		}
		for _, tc := range []struct{ host, path, want string }{
			{"github.com", "owner/main", primary},
			{"github.com", "OwNeR/MaIn.GiT", ""},
			{"github.com", "owner/dependency", "read-$'token"},
			{"github.com", "Owner/Dependency.git", "read-$'token"},
			{"github.com", "owner/dependency.git", "read-$'token"},
			{"github.com", "owner/unrelated", ""},
			{"elsewhere.example", "owner/dependency", ""},
		} {
			cmd := exec.Command("git", "credential", "fill")
			cmd.Env = append(os.Environ(), append([]string{"HOME=" + t.TempDir(), "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null"}, env...)...)
			cmd.Stdin = strings.NewReader("protocol=https\nhost=" + tc.host + "\npath=" + tc.path + "\n\n")
			out, err := cmd.Output()
			if tc.want == "" {
				if err == nil || strings.Contains(string(out), "password=") {
					t.Fatalf("unexpected credential for %s/%s", tc.host, tc.path)
				}
			} else if err != nil || !strings.Contains(string(out), "password="+tc.want+"\n") {
				t.Fatalf("wrong credential for %s/%s: %v", tc.host, tc.path, err)
			}
		}
	}
}

func TestReadCredentialsRejectInvalidAndAmbiguousInputs(t *testing.T) {
	for _, reads := range []map[string]string{
		{"Owner/dependency": "token"},
		{"owner/dependency": "bad\ntoken"},
		{"owner/main.git": "token"},
		{"owner/dep": "one", "owner/dep.git": "two"},
		{"owner/$(bad)": "token"},
	} {
		if _, err := GitHubEnvironmentWithReads("primary", "owner/main", reads); err == nil {
			t.Fatal("accepted invalid read credentials")
		}
	}
}
