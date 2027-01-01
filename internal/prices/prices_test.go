package prices

import (
	"math"
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

// providers is a small models.dev file with every provider Parse requires.
const providers = `{
 "openai":{"models":{"gpt-6.2-sol":{"cost":{"input":2,"output":10,"cache_read":0.1,"cache_write":2.5}},
   "bad":{"cost":{"input":-1,"output":10}},"text":{"cost":{"input":"2","output":10}},"huge":{"cost":{"input":1e9,"output":1}},"free":{},"zero":{"cost":{"input":0,"output":0}}}},
 "google":{"models":{"gemini-4-neon":{"cost":{"input":3,"output":15,"cache_read":0.15}}}},
 "anthropic":{"models":{"claude-opus-5-6":{"cost":{"input":4,"output":20}}}},
 "xai":{"models":{"grok-4.7":{"cost":{"input":2,"output":6}}}},
 "reseller":{"models":{"gpt-6.2-sol":{"cost":{"input":99,"output":99}}}}}`

func TestParseKeepsOnlySensiblePrices(t *testing.T) {
	list, err := Parse([]byte(providers))
	if err != nil {
		t.Fatal(err)
	}
	for _, model := range []string{"openai/bad", "openai/text", "openai/huge", "openai/free"} {
		if _, ok := list[model]; ok {
			t.Errorf("kept %s", model)
		}
	}
	for model, want := range map[string]float64{
		"gpt-6.2-sol": 2, "openai-codex/gpt-6.2-sol": 2, "reseller/gpt-6.2-sol": 99,
		"gemini-4-neon-high": 3, "Gemini 4 Neon (Low)": 3, "claude-opus-5-6": 4, "xai-oauth/grok-4.7": 2,
	} {
		if price, ok := list.Find(model); !ok || price.Input != want {
			t.Errorf("%s: %v %v, want input %v", model, price, ok, want)
		}
	}
	// A cache write price that is not listed is the built-in one, else the
	// input price.
	if price, _ := list.Find("claude-opus-5-6"); price.CacheWrite != 4 || price.CacheRead != 4 {
		t.Errorf("opus = %+v", price)
	}
	// A model listed at nothing has no list price.
	if _, ok := list.Find("openai/zero"); ok {
		t.Error("a model listed at 0 has a price")
	}
	if price, _ := list.Find("gemini-4-neon"); price.CacheWrite != 3.75 || price.CacheRead != 0.15 {
		t.Errorf("neon = %+v", price)
	}
	if price, _ := list.Find("Gemini Neon (High)"); price.Input != 3 {
		t.Errorf("Gemini Neon = %+v", price)
	}
	// The list leaves the version out of the name a session records.
	list["google/gemini-helium"] = Price{Input: 1}
	if price, _ := list.Find("gemini-4-helium"); price.Input != 1 {
		t.Errorf("gemini-4-helium = %+v", price)
	}
	for _, model := range []string{"Gemini Pro (High)", "openrouter/gpt-6.2-sol", ""} {
		if _, ok := list.Find(model); ok {
			t.Errorf("%q has a price", model)
		}
	}
	for _, body := range []string{"", "[]", `{"openai":{"models":{}}}`, string(make([]byte, MaxBytes+1))} {
		if _, err := Parse([]byte(body)); err == nil {
			t.Errorf("accepted %d bytes", len(body))
		}
	}
}

func TestHeliumPriceLookup(t *testing.T) {
	// https://aistudio.google.com/docs/whats-new-gemini-helium
	builtIn := Price{Input: 1.50, CacheRead: 0.075, Output: 7.50}
	catalogRate := Price{Input: 2, CacheRead: 0.2, Output: 9}
	for _, tc := range []struct {
		name  string
		entry string
		want  Price
	}{
		{"built-in", "", builtIn},
		{"catalog override", "gemini-helium", catalogRate},
		{"versioned catalog override", "gemini-4-helium", catalogRate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			list := Builtin()
			if tc.entry != "" {
				rate := `"` + tc.entry + `":{"cost":{"input":2,"output":9,"cache_read":0.2}},`
				var err error
				list, err = Parse([]byte(strings.Replace(providers, `"gemini-4-neon":`, rate+`"gemini-4-neon":`, 1)))
				if err != nil {
					t.Fatal(err)
				}
			}
			for _, model := range []string{"gemini-helium-high", "gemini-4-helium-high"} {
				got, ok := list.Find(model)
				if !ok || got.Input != tc.want.Input || got.CacheRead != tc.want.CacheRead || got.Output != tc.want.Output {
					t.Errorf("%s: rates %+v, found=%v; want input=%v cached input=%v output=%v", model, got, ok, tc.want.Input, tc.want.CacheRead, tc.want.Output)
				}
			}
			if got, ok := list.Find("gemini-unlisted-high"); ok {
				t.Errorf("unlisted model has a price: %+v", got)
			}
		})
	}
}

func TestCost(t *testing.T) {
	price, ok := Builtin().Find("openai-codex/gpt-6.2-sol")
	got := price.Cost(protocol.TokenUse{Input: 400_000, CacheRead: 400_000, CacheWrite: 200_000, Output: 100_000})
	if !ok || math.Abs(got-2.34) > 1e-9 {
		t.Fatalf("cost = %v %v", got, ok)
	}
}
