// Package prices turns token counts into list-price dollars for agents that
// report tokens and no cost. Nothing here is what anyone was charged.
package prices

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"regexp"
	"strings"

	"github.com/owainlewis/machinist/internal/protocol"
)

// URL is where the current list prices are published.
const URL = "https://models.dev/api.json"

// MaxBytes bounds a downloaded price file, and maxPerMillion a price in it.
const (
	MaxBytes      = 20 << 20
	maxPerMillion = 10_000
)

// Price is a model's standard list price in dollars per million tokens.
// Long-context tiers are per request, which a run's totals cannot tell apart,
// so they are not applied.
type Price struct {
	Input      float64 `json:"input"`
	CacheRead  float64 `json:"cache_read"`
	CacheWrite float64 `json:"cache_write"`
	Output     float64 `json:"output"`
}

// List holds prices by "provider/model", as providers name them.
type List map[string]Price

// Cost is what use costs at p.
func (p Price) Cost(use protocol.TokenUse) float64 {
	return (float64(use.Input)*p.Input + float64(use.CacheRead)*p.CacheRead +
		float64(use.CacheWrite)*p.CacheWrite + float64(use.Output)*p.Output) / 1e6
}

// https://aistudio.google.com/docs/whats-new-gemini-helium
var heliumPrice = Price{Input: 1.5, CacheRead: 0.075, CacheWrite: 1.875, Output: 7.5}

// Builtin is the list used until one has been downloaded, read 2026-12-31
// from each provider's pricing page.
func Builtin() List {
	return List{
		"google/gemini-4-neon":     {3, 0.15, 3.75, 15},
		"google/gemini-4-hydrogen": {1.5, 0.075, 1.875, 7.5},
		"google/gemini-4-helium":   heliumPrice,
		"google/gemini-helium":     heliumPrice,
		"openai/gpt-6.3-astra":     {8, 0.40, 10, 40},
		"openai/gpt-6.2-sol":       {2, 0.10, 2.5, 10},
		"openai/gpt-6.1-terra":     {1, 0.05, 1.25, 5},
		"openai/gpt-6-luna":        {0.10, 0.01, 0.125, 0.50},
		"xai/grok-4.7":             {2, 0.50, 2, 6},
	}
}

// Parse reads a models.dev api.json. The file is not trusted: a price that is
// not a sensible number drops its model, and a file without the providers the
// factory runs on is refused, so the last good list stays.
func Parse(body []byte) (List, error) {
	if len(body) > MaxBytes {
		return nil, errors.New("price file exceeds size limit")
	}
	var providers map[string]struct {
		Models map[string]struct {
			Cost json.RawMessage `json:"cost"`
		} `json:"models"`
	}
	if err := json.Unmarshal(body, &providers); err != nil {
		return nil, fmt.Errorf("price file is not valid: %w", err)
	}
	list, builtin := List{}, Builtin()
	found := map[string]bool{}
	for provider, entry := range providers {
		for model, described := range entry.Models {
			var cost struct {
				Input      *float64 `json:"input"`
				Output     *float64 `json:"output"`
				CacheRead  *float64 `json:"cache_read"`
				CacheWrite *float64 `json:"cache_write"`
			}
			if json.Unmarshal(described.Cost, &cost) != nil || cost.Input == nil || cost.Output == nil {
				continue
			}
			key := strings.ToLower(provider + "/" + model)
			// A cache price a provider does not list is the input price, or
			// for writes the built-in one when there is one.
			price := Price{Input: *cost.Input, Output: *cost.Output, CacheRead: *cost.Input, CacheWrite: *cost.Input}
			if known, ok := builtin[key]; ok {
				price.CacheWrite = known.CacheWrite
			}
			if cost.CacheRead != nil {
				price.CacheRead = *cost.CacheRead
			}
			if cost.CacheWrite != nil {
				price.CacheWrite = *cost.CacheWrite
			}
			if !sensible(price.Input) || !sensible(price.Output) || !sensible(price.CacheRead) || !sensible(price.CacheWrite) {
				continue
			}
			list[key] = price
			found[provider] = true
		}
	}
	for _, provider := range []string{"openai", "google", "anthropic", "xai"} {
		if !found[provider] {
			return nil, fmt.Errorf("price file has no prices for %s", provider)
		}
	}
	return list, nil
}

func sensible(value float64) bool {
	return !math.IsNaN(value) && value >= 0 && value <= maxPerMillion
}

// providerNames maps the provider a harness reports to the one that sells.
var providerNames = map[string]string{
	"openai-codex": "openai", "google-antigravity": "google", "google-gemini-cli": "google",
	"google-vertex": "google", "xai-oauth": "xai",
}

// families names who sells a model reported without a provider.
var families = map[string]string{"gpt": "openai", "gemini": "google", "claude": "anthropic", "grok": "xai", "deepseek": "deepseek"}

// thinkingLevel ends a model name that also says how hard the model thinks,
// which does not change its price.
var thinkingLevel = regexp.MustCompile(`-(low|medium|high|xhigh)$`)

// listedAs names the models the price list knows by another name: a label that
// leaves the version out, or a version the list leaves out.
var listedAs = map[string]string{
	"gemini-neon":     "gemini-4-neon",
	"gemini-4-helium": "gemini-helium",
	"gemini-helium":   "gemini-4-helium",
}

// labelled names the Gemini models that agent labels spell differently.
var labelled = map[string]string{"gemini-neon": "gemini-4-neon", "orchestrator-neon": "gemini-4-neon", "gemini-helium": "gemini-4-helium"}

// Name is the one name of a model that is recorded in several ways: a Gemini
// label such as "Gemini Neon (High)" becomes "gemini-4-neon". Other names are
// returned as they are.
func Name(model string) string {
	name := strings.ToLower(strings.TrimSpace(model))
	name = strings.NewReplacer("(", "", ")", "", " ", "-").Replace(name)
	if _, rest, named := strings.Cut(name, "/"); named {
		name = rest
	}
	if !strings.HasPrefix(name, "gemini-") && !strings.HasPrefix(name, "orchestrator-") {
		return model
	}
	name = thinkingLevel.ReplaceAllString(name, "")
	return cmp.Or(labelled[name], name)
}

// Find is model's price. model may name its provider
// ("openai-codex/gpt-6.2-sol") or be a label, such as "Gemini 4 Neon (High)".
func (l List) Find(model string) (Price, bool) {
	name := strings.ToLower(strings.TrimSpace(model))
	name = strings.NewReplacer("(", "", ")", "", " ", "-").Replace(name)
	provider, rest, named := strings.Cut(name, "/")
	if !named {
		family, _, _ := strings.Cut(name, "-")
		provider, rest = families[family], name
	}
	if alias, ok := providerNames[provider]; ok {
		provider = alias
	}
	price, ok := l[provider+"/"+rest]
	if !ok {
		base := thinkingLevel.ReplaceAllString(rest, "")
		if base != rest {
			price, ok = l[provider+"/"+base]
		}
		if alias := listedAs[base]; !ok && alias != "" {
			price, ok = l[provider+"/"+alias]
		}
		// A downloaded catalog may omit Helium; use the verified rate only
		// when neither spelling has a catalog entry.
		if !ok && provider == "google" && (base == "gemini-4-helium" || base == "gemini-helium") {
			return heliumPrice, true
		}
	}
	// A model listed at nothing has no list price.
	return price, ok && (price.Input > 0 || price.Output > 0)
}
