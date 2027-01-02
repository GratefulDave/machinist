package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/runner"
)

func TestAgentRespectsEffortAndTransportEnvOverrides(t *testing.T) {
	control := t.TempDir()
	if err := os.Mkdir(filepath.Join(control, "agents"), 0o700); err != nil {
		t.Fatal(err)
	}
	// Fake claude and launcher scripts that print their argv.
	fakeClaude := "#!/bin/sh\nprintf 'claude:%s\\n' \"$*\"\n"
	fakeLauncher := "#!/bin/sh\nprintf 'launcher:%s\\n' \"$*\"\n"
	launcherPath := filepath.Join(control, "fake-claude-cloud-run")
	for name, body := range map[string]string{
		"prompt.md":       "Do work.",
		"agents/build.md": "---\nharness: claude\nmodel: sonnet\n---\nBuild.\n",
		"claude":          fakeClaude,
	} {
		if err := os.WriteFile(filepath.Join(control, name), []byte(body), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(launcherPath, []byte(fakeLauncher), 0o700); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", control+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("MACHINIST_DIR", control)
	t.Setenv("MACHINIST_HARNESS", "claude")
	t.Setenv("MACHINIST_MODEL", "opus")
	t.Setenv("MACHINIST_EFFORT", "high")
	t.Setenv("MACHINIST_TRANSPORT", "local")

	var out, stderr bytes.Buffer
	if code := Execute(t.Context(), []string{"agent", "build"}, strings.NewReader(""), &out, &stderr, "test"); code != 0 {
		t.Fatalf("local claude code=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(out.String(), "claude:") || !strings.Contains(out.String(), "--model opus") || !strings.Contains(out.String(), "--effort high") {
		t.Fatalf("local claude stdout = %q", out.String())
	}

	// Switch transport to vm: must invoke MACHINIST_CLOUD_LAUNCHER --machinist with --model and --effort.
	t.Setenv("MACHINIST_TRANSPORT", "vm")
	t.Setenv("MACHINIST_EFFORT", "max")
	t.Setenv(runner.CloudLauncherEnv, launcherPath)
	out.Reset()
	stderr.Reset()
	if code := Execute(t.Context(), []string{"agent", "build"}, strings.NewReader(""), &out, &stderr, "test"); code != 0 {
		t.Fatalf("vm claude code=%d stderr=%q", code, stderr.String())
	}
	if !strings.Contains(out.String(), "launcher:--machinist") || !strings.Contains(out.String(), "--model opus") || !strings.Contains(out.String(), "--effort max") {
		t.Fatalf("vm claude stdout = %q", out.String())
	}
}
