package harness

import (
	"github.com/owainlewis/machinist/internal/prices"
	"github.com/owainlewis/machinist/internal/protocol"
)

// Split is an agent's tokens by the kinds that are priced apart.
type Split struct{ Input, CacheRead, CacheWrite, Output int64 }

func (s Split) use(model string) protocol.TokenUse {
	return protocol.TokenUse{Model: model, Input: s.Input, CacheRead: s.CacheRead, CacheWrite: s.CacheWrite, Output: s.Output}
}

// estimate is what split costs at model's list price, if it has one. The
// control plane prices it again with the current list.
func estimate(model string, split Split) (float64, bool) {
	price, ok := prices.Builtin().Find(model)
	if !ok {
		return 0, false
	}
	return price.Cost(split.use(model)), true
}
