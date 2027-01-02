package harness

import (
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func reportedModels(t *testing.T, format Formatter, stream string) []string {
	t.Helper()
	var reports []string
	if _, err := format(strings.NewReader(stream), io.Discard, "", func(model, source string) {
		reports = append(reports, source+" "+model)
	}, nil); err != nil {
		t.Fatal(err)
	}
	return slices.Compact(reports)
}

func writeTestFile(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestPiReportsTheProviderAndModelOfItsMessages(t *testing.T) {
	stream := `{"type":"message_start","message":{"role":"assistant","content":[],"provider":"openai-codex","model":"gpt-6.3-astra"}}` + "\n"
	for name, format := range map[string]Formatter{"pi": Pi{}.Format, "omp": Omp{}.Format} {
		got := reportedModels(t, format, stream)
		if !slices.Equal(got, []string{"reported openai-codex/gpt-6.3-astra"}) {
			t.Fatalf("%s reports = %q", name, got)
		}
	}
}

func TestAgyInitModelStandsForItsFamilyInTheLog(t *testing.T) {
	for _, c := range []struct {
		label string
		want  []string
	}{
		{"Gemini Neon (High)", []string{"reported gemini-4-neon-high"}},
		{"Gemini Hydrogen (Low)", []string{"reported gemini-4-neon-high", "reported Gemini Hydrogen (Low)"}},
		{"Orchestrator (Neon)", []string{"reported gemini-4-neon-high", "reported Orchestrator (Neon)"}},
	} {
		log := filepath.Join(t.TempDir(), "agy.log")
		writeTestFile(t, log, `I1227 23:08:53.425202     330 model_config_manager.go:507] Propagating selected model override to backend: label="`+c.label+`"`+"\n")
		got := reportedModels(t, Agent{Harness: "agy", LogFile: log}.Format(), `{"event":"init","init":{"model":"gemini-4-neon-high"}}`+"\n")
		if !slices.Equal(got, c.want) {
			t.Fatalf("%s: reports = %q, want %q", c.label, got, c.want)
		}
	}
}

func TestAgyReportsTheModelItsLogNames(t *testing.T) {
	log := filepath.Join(t.TempDir(), "agy.log")
	writeTestFile(t, log, `I1231 model_config_manager.go:568] Propagating selected model override to backend: label="Orchestrator (Neon)"`+"\n")
	args, _ := Agent{Harness: "agy", LogFile: log}.Command("s", "p")
	if !slices.Equal(args[len(args)-2:], []string{"--log-file", log}) {
		t.Fatalf("args = %q", args)
	}
	got := reportedModels(t, Agent{Harness: "agy", LogFile: log}.Format(), `{"event":"init","init":{}}`+"\n")
	if !slices.Equal(got, []string{"reported Orchestrator (Neon)"}) {
		t.Fatalf("reports = %q", got)
	}
}

func TestAgyFallsBackToItsSettingsFile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	writeTestFile(t, filepath.Join(home, ".gemini", "antigravity-cli", "settings.json"), `{"model":"Gemini Neon (High)"}`)
	got := reportedModels(t, Agy{}.Format, `{"event":"init","init":{}}`+"\n")
	if !slices.Equal(got, []string{"settings Gemini Neon (High)"}) {
		t.Fatalf("reports = %q", got)
	}
}

func TestCodexReportsTheModelOfItsSessionRecord(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODEX_HOME", home)
	writeTestFile(t, filepath.Join(home, "sessions", "2026", "12", "31", "rollout-2026-12-31T00-00-00-abc-1.jsonl"),
		`{"type":"session_meta","payload":{}}`+"\n"+`{"type":"turn_context","payload":{"model":"gpt-6-luna"}}`+"\n")
	writeTestFile(t, filepath.Join(home, "config.toml"), "model = \"configured\"\n[profiles.high]\nmodel = \"other\"\n")
	got := reportedModels(t, Codex{}.Format, `{"type":"thread.started","thread_id":"abc-1"}`+"\n"+`{"type":"turn.started"}`+"\n")
	if !slices.Equal(got, []string{"reported gpt-6-luna"}) {
		t.Fatalf("reports = %q", got)
	}
	got = reportedModels(t, Codex{}.Format, `{"type":"thread.started","thread_id":"no-record"}`+"\n")
	if !slices.Equal(got, []string{"settings configured"}) {
		t.Fatalf("reports without a session record = %q", got)
	}
}

func TestRecordModelKeepsWhatRan(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	RecordAgent(path, protocol.Agent{Name: "review", Harness: "claude", Model: "opus"})
	recordModel(path, "configured", protocol.ModelFromSettings)
	if got := readUsage(path).Agents[0]; got.Model != "opus" || got.ModelSource != "" {
		t.Fatalf("after settings = %+v", got)
	}
	recordModel(path, "claude-opus-5-5", protocol.ModelReported)
	if got := readUsage(path).Agents[0]; got.Model != "claude-opus-5-5" || got.ModelSource != protocol.ModelReported {
		t.Fatalf("after report = %+v", got)
	}
}
