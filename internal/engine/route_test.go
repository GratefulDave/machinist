package engine

import (
	"strings"
	"testing"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

func TestAutoRouteRejectsAmbiguousDecisions(t *testing.T) {
	const valid = `{"tier":"simple","risk":"low","ready":true,"confidence":"high","reason":"Fix one icon"}`
	preset := factory.Preset{Name: "auto", RouteTargets: []string{"simple", "critical"}}
	for name, summary := range map[string]string{
		"duplicate tier": strings.Replace(valid, `"tier":"simple"`, `"tier":"critical","tier":"simple"`, 1),
		"case variant":   strings.Replace(valid, `"ready"`, `"READY"`, 1),
		"null readiness": strings.Replace(valid, `true`, `null`, 1),
		"line separator": strings.Replace(valid, `Fix one icon`, `Fix\u2028one icon`, 1),
		"escaped NUL":    strings.Replace(valid, `Fix one icon`, `Fix\u0000one icon`, 1),
		"floor excluded": strings.Replace(valid, `"confidence":"high"`, `"confidence":"low"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			transition := routeTransition(preset, &protocol.Report{Outcome: protocol.OutcomeNoChange, Summary: summary})
			if transition.State != tickets.StateFailed || transition.NextPreset != "" {
				t.Fatalf("invalid decision dispatched: %+v", transition)
			}
		})
	}
}
