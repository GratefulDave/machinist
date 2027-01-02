package harness

import (
	"bytes"
	"context"
	"math"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestEstimateUsesEachTokenKind(t *testing.T) {
	split := Split{Input: 1e6, CacheRead: 1e6, CacheWrite: 1e6, Output: 1e6}
	for model, want := range map[string]float64{
		"openai-codex/gpt-6.3-astra": 8 + 0.40 + 10 + 40,
		"gemini-4-neon-high":         3 + 0.15 + 3.75 + 15,
		"Gemini 4 Neon (High)":       3 + 0.15 + 3.75 + 15,
	} {
		if got, ok := estimate(split.use(model)); !ok || math.Abs(got-want) > 1e-9 {
			t.Errorf("%s: %v %v, want %v", model, got, ok, want)
		}
	}
	for _, model := range []string{"", "Gemini Pro (High)", "gemini-pro-orchestrator-neon", "gpt-6.3-astra-mini"} {
		if _, ok := estimate(split.use(model)); ok {
			t.Errorf("%q has no list price", model)
		}
	}
}

// A call that falls back to another model prices each model's tokens at its own.
func TestRunPricesEachModelOfOneCall(t *testing.T) {
	path := filepath.Join(t.TempDir(), UsageFile)
	RecordAgent(path, protocol.Agent{Name: "work", Harness: "pi"})
	var out bytes.Buffer
	message := func(model string) string {
		return `echo '{"type":"message_end","message":{"role":"assistant","provider":"openai","model":"` + model + `","usage":{"input":1000000}}}';`
	}
	script := message("gpt-6.3-astra") + message("gpt-6-luna") + message("gpt-6.3-astra")
	if _, err := Run(context.Background(), Pi{}.Format, Budget{}, []string{"sh", "-c", script}, strings.NewReader(""), &out, &out, path); err != nil {
		t.Fatal(err)
	}
	usage := readUsage(path)
	want := []protocol.TokenUse{{Model: "openai/gpt-6.3-astra", Input: 2_000_000}, {Model: "openai/gpt-6-luna", Input: 1_000_000}}
	if !slices.Equal(usage.Unpriced, want) || math.Abs(usage.Estimate-16.1) > 1e-9 || usage.NoListPrice {
		t.Fatalf("usage = %+v", usage)
	}
}

func TestRunEstimatesTheCostAnAgentLeavesOut(t *testing.T) {
	for model, priced := range map[string]bool{"gpt-6.2-sol": true, "mystery-model": false} {
		path := filepath.Join(t.TempDir(), UsageFile)
		RecordAgent(path, protocol.Agent{Name: "work", Harness: "codex", Model: model})
		var out bytes.Buffer
		script := `echo '{"type":"turn.completed","usage":{"input_tokens":1000000,"cached_input_tokens":400000,"cache_write_input_tokens":200000,"output_tokens":100000}}'`
		if _, err := Run(context.Background(), Codex{}.Format, Budget{}, []string{"sh", "-c", script}, strings.NewReader(""), &out, &out, path); err != nil {
			t.Fatal(err)
		}
		usage := readUsage(path)
		// 400k input at $2, 400k cached at $0.10, 200k written at $2.50 and
		// 100k output at $10.
		want := 0.0
		if priced {
			want = 0.8 + 0.04 + 0.5 + 1.0
		}
		if math.Abs(usage.Estimate-want) > 1e-9 || usage.NoListPrice == priced || usage.Cost != 0 || !usage.CostUnknown || usage.Tokens != 1100000 ||
			!slices.Equal(usage.Unpriced, []protocol.TokenUse{{Model: model, Input: 400_000, CacheRead: 400_000, CacheWrite: 200_000, Output: 100_000}}) {
			t.Errorf("%s: %+v", model, usage)
		}
	}
}
