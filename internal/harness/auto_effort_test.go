package harness

import (
	"slices"
	"strings"
	"testing"
)

func TestEffortAndCloudCommandArgs(t *testing.T) {
	// Local Claude with model + effort
	args, stdin := (Claude{}).Command(Request{System: "Rules.", Prompt: "Build.", Model: "sonnet", Effort: "high"})
	want := []string{"claude", "--settings", codeModeValue, "--print", "--verbose", "--output-format", "stream-json", "--dangerously-skip-permissions", "--append-system-prompt", "Rules.", "--model", "sonnet", "--effort", "high"}
	if !slices.Equal(args, want) || stdin != "Build." {
		t.Fatalf("claude local: got %q stdin=%q, want %q", args, stdin, want)
	}
	// Empty effort omits --effort
	if args, _ := (Claude{}).Command(Request{System: "Rules.", Model: "sonnet"}); slices.Contains(args, "--effort") {
		t.Fatalf("empty effort passed --effort: %q", args)
	}
	// VM Claude via launcher --machinist
	vmArgs, vmStdin := (Claude{}).CloudCommand("/usr/local/bin/claude-cloud-run", Request{System: "Rules.", Prompt: "Build.", Model: "opus", Effort: "max"})
	wantVM := []string{"/usr/local/bin/claude-cloud-run", "--machinist", "--settings", codeModeValue, "--print", "--verbose", "--output-format", "stream-json", "--dangerously-skip-permissions", "--append-system-prompt", "Rules.", "--model", "opus", "--effort", "max"}
	if !slices.Equal(vmArgs, wantVM) || vmStdin != "Build." {
		t.Fatalf("claude vm: got %q stdin=%q, want %q", vmArgs, vmStdin, wantVM)
	}

	// omp, pi, codex effort/thinking flags
	ompArgs, _ := (Omp{}).Command(Request{System: "R", Prompt: "P", Model: "m", Effort: "low"})
	if !slices.Equal(ompArgs, []string{"omp", "--print", "--mode", "json", "--no-session", "--append-system-prompt", "R", "--model", "m", "--thinking", "low", "--", "P"}) {
		t.Fatalf("omp: %q", ompArgs)
	}
	piArgs, _ := (Pi{}).Command(Request{System: "R", Prompt: "P", Model: "m", Effort: "medium"})
	if !slices.Equal(piArgs, []string{"pi", "--print", "--mode", "json", "--no-session", "--append-system-prompt", "R", "--model", "m", "--thinking", "medium", "--", "P"}) {
		t.Fatalf("pi: %q", piArgs)
	}
	codexArgs, _ := (Codex{}).Command(Request{System: "R", Prompt: "P", Model: "m", Effort: "high"})
	if !slices.Equal(codexArgs, []string{"codex", "exec", "--json", "--skip-git-repo-check", "--dangerously-bypass-approvals-and-sandbox", "--model", "m", "--effort", "high", "-"}) {
		t.Fatalf("codex: %q", codexArgs)
	}
}

func TestParseRenderAndOverrideWithOptions(t *testing.T) {
	body := "---\nharness: claude\nmodel: sonnet\neffort: high\ntransport: vm\n---\nBuild.\n"
	a, err := ParseAgent("impl", body)
	if err != nil {
		t.Fatal(err)
	}
	if a.Effort != "high" || a.Transport != "vm" || !a.IsClaudeCloud() {
		t.Fatalf("parsed agent = %+v", a)
	}
	rendered, err := a.Render()
	if err != nil {
		t.Fatal(err)
	}
	a2, err := ParseAgent("impl", rendered)
	if err != nil || a2 != a {
		t.Fatalf("round-trip = %+v, err=%v", a2, err)
	}

	// Reject invalid effort & transport
	if _, err := ParseAgent("x", "---\nharness: claude\neffort: turbo\n---\nDo.\n"); err == nil || !strings.Contains(err.Error(), "effort") {
		t.Fatalf("expected effort error, got %v", err)
	}
	if _, err := ParseAgent("x", "---\nharness: codex\ntransport: vm\n---\nDo.\n"); err == nil || !strings.Contains(err.Error(), "transport") {
		t.Fatalf("expected transport error, got %v", err)
	}

	// Override switching Claude VM wrapper to local clears Program
	cloudAgent := Agent{Name: "impl", Harness: "claude", Model: "sonnet", Program: "claude-cloud-stage.sh", Prompt: "Build."}
	local, err := cloudAgent.OverrideWithOptions("claude", "local", "opus", "max")
	if err != nil {
		t.Fatal(err)
	}
	if local.IsClaudeCloud() || local.Program != "" || local.Model != "opus" || local.Effort != "max" {
		t.Fatalf("switched local = %+v", local)
	}
	args, _ := local.Command("S", "P")
	if args[0] != "claude" || !slices.Contains(args, "--effort") || !slices.Contains(args, "max") {
		t.Fatalf("local command = %q", args)
	}

	// Override model on omp wrapper clears wrapper program so explicit --model is passed
	ompAgent := Agent{Name: "impl", Harness: "omp", Program: "omp-luna.sh", Prompt: "Build."}
	ompOver, err := ompAgent.OverrideWithOptions("omp", "", "openai-codex/gpt-6.2-sol", "high")
	if err != nil {
		t.Fatal(err)
	}
	if ompOver.Program != "" || ompOver.Model != "openai-codex/gpt-6.2-sol" || ompOver.Effort != "high" {
		t.Fatalf("omp over = %+v", ompOver)
	}

	// Effort-only override on pi+wrapper preserves implied omp harness and model
	piWrap := Agent{Name: "impl", Harness: "pi", Program: "omp-luna.sh", Prompt: "Build."}
	effortOnly, err := piWrap.OverrideWithOptions("", "", "", "high")
	if err != nil {
		t.Fatal(err)
	}
	if effortOnly.Program != "" || effortOnly.Harness != "omp" || effortOnly.Model != "openai-codex/gpt-6-luna" || effortOnly.Effort != "high" {
		t.Fatalf("effort-only wrapper = %+v", effortOnly)
	}
}
