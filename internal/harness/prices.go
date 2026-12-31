package harness

import (
	"regexp"
	"strings"
)

// Split is the tokens of a turn by how they are priced. Input excludes what
// was read from or written to the cache.
type Split struct {
	Input, CacheRead, CacheWrite, Output int64
}

// price is a model's list price in US dollars per million tokens.
type price struct{ input, cacheRead, cacheWrite, output float64 }

// prices are standard-tier list prices from each provider's pricing page, read
// 2026-12-31. They estimate spend for agents that report tokens and no dollars;
// they are not what anyone was charged. Long-context tiers are per request,
// which a run's totals cannot tell apart, so they are not applied.
var prices = map[string]price{
	// https://cloud.google.com/vertex-ai/generative-ai/pricing
	"gemini-4-neon":     {3, 0.15, 3.75, 15},
	"gemini-4-hydrogen": {1.5, 0.075, 1.875, 7.5},
	// https://developers.openai.com/api/docs/pricing (30 minute cache writes)
	"gpt-6.3-astra": {8, 0.40, 10, 40},
	"gpt-6.2-sol":   {2, 0.10, 2.5, 10},
	"gpt-6.1-terra": {1, 0.05, 1.25, 5},
	"gpt-6-luna":    {0.10, 0.01, 0.125, 0.50},
	// https://docs.grok.com/developers/pricing (no cache-write price listed)
	"grok-4.7": {2, 0.50, 2, 6},
}

// thinkingLevel ends a model name that also says how hard the model thinks,
// which does not change its price.
var thinkingLevel = regexp.MustCompile(`-(low|medium|high|xhigh)$`)

// estimate is what split costs at model's list price, if it has one. model may
// name its provider ("openai-codex/gpt-6.2-sol") or be a label, such as
// "Gemini 4 Neon (High)".
func estimate(model string, split Split) (float64, bool) {
	name := strings.ToLower(model[strings.LastIndex(model, "/")+1:])
	name = strings.NewReplacer("(", "", ")", "", " ", "-").Replace(name)
	p, ok := prices[thinkingLevel.ReplaceAllString(name, "")]
	if !ok {
		return 0, false
	}
	return (float64(split.Input)*p.input + float64(split.CacheRead)*p.cacheRead +
		float64(split.CacheWrite)*p.cacheWrite + float64(split.Output)*p.output) / 1e6, true
}
