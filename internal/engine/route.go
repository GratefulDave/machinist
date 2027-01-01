package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/owainlewis/machinist/internal/factory"
	"github.com/owainlewis/machinist/internal/protocol"
	"github.com/owainlewis/machinist/internal/tickets"
)

// routePolicy identifies the routing authority independently of the run's
// report. Only the named preset and its allowed decisions matter at completion.
func routePolicy(preset factory.Preset) string {
	if len(preset.RouteTargets) == 0 {
		return ""
	}
	targets := slices.Clone(preset.RouteTargets)
	slices.Sort(targets)
	return preset.Name + ":" + strings.Join(targets, ",")
}

func (e *Engine) completeRoute(ctx context.Context, runID string, fac *factory.Factory, preset factory.Preset, policyUnchanged bool, completion protocol.Completion) error {
	status := completion.State
	var transition tickets.Transition
	forbidden := completion.Ship != nil || len(completion.Patch) > 0 || completion.Checkpoint != nil ||
		completion.GateStep != "" || completion.GateDetails != "" || len(completion.Triggers) > 0 ||
		slices.ContainsFunc(completion.Stages, func(stage protocol.StageResult) bool {
			return stage.State == protocol.StageWaiting
		})
	switch {
	case status == tickets.RunCancelled || status == tickets.RunTimedOut:
		// Cancellation and timeout take precedence over classifier output.
	case !policyUnchanged:
		status = tickets.RunFailed
		transition = routeFailure("the assigned routing preset was removed or changed; restore it or retry with an explicit execution preset")
	case forbidden || status == tickets.RunWaiting:
		status = tickets.RunFailed
		transition = routeFailure("triage cannot ship, return a patch, wait at a gate, save a checkpoint, or trigger work")
	case status == tickets.RunSucceeded:
		transition = routeTransition(preset, completion.Report)
		if transition.NextPreset != "" {
			target, ok := fac.Preset(transition.NextPreset)
			if !ok {
				transition = routeFailure(fmt.Sprintf("destination preset %q no longer exists", transition.NextPreset))
			} else if vars, err := target.ResolveVars(nil); err != nil {
				transition = routeFailure(fmt.Sprintf("cannot resolve inputs for destination preset %q: %v", transition.NextPreset, err))
			} else {
				transition.NextVars = vars
			}
		}
		if transition.State == tickets.StateFailed {
			status = tickets.RunFailed
		}
	}
	// Retain the original report and usage history, but never persist a
	// routing artifact that a later run could restore or apply.
	return e.completeRun(ctx, tickets.RunCompletion{
		RunID: runID, Status: status, Report: completion.Report, Tokens: completion.Tokens,
		Cost: completion.Cost, Stages: completion.Stages, FailedStep: completion.FailedStep,
	}, func(_ tickets.Ticket, effectiveStatus string) tickets.Transition {
		if effectiveStatus == status && transition.State != "" {
			return transition
		}
		return decide(effectiveStatus, nil, completion.Error, nil)
	})
}

func routeFailure(reason string) tickets.Transition {
	return tickets.Transition{State: tickets.StateFailed, Message: "Auto routing stopped: " + reason}
}

func routeTransition(preset factory.Preset, report *protocol.Report) tickets.Transition {
	if report == nil || report.Outcome != protocol.OutcomeNoChange || report.FailedStep != "" {
		return routeFailure("expected a successful triage report containing the routing decision")
	}
	tier, risk, ready, confidence, reason, err := decodeRouteDecision(report.Summary)
	if err != nil {
		return routeFailure(err.Error())
	}
	if !ready {
		transition := routeFailure(reason)
		transition.ReclassifyOnInput = true
		return transition
	}
	if risk == "high" {
		tier = "critical"
	} else if confidence == "low" && tier != "critical" {
		tier = "complex"
	} else if risk == "medium" && tier == "simple" {
		tier = "standard"
	}
	if !slices.Contains(preset.RouteTargets, tier) {
		return routeFailure(fmt.Sprintf("tier %q is not an allowed target of preset %q", tier, preset.Name))
	}
	return tickets.Transition{
		State: tickets.StateWorking, NextPreset: tier,
		Message: fmt.Sprintf("Auto → %s: %s risk; %s", tier, risk, reason),
	}
}

func decodeRouteDecision(summary string) (tier, risk string, ready bool, confidence, reason string, err error) {
	if len(summary) > 4096 || !utf8.ValidString(summary) {
		err = errors.New("routing decision must be valid UTF-8 and at most 4 KiB")
		return
	}
	d := json.NewDecoder(strings.NewReader(summary))
	if token, tokenErr := d.Token(); tokenErr != nil || token != json.Delim('{') {
		err = errors.New("expected a single JSON object from triage")
		return
	}
	const allFields = 1<<5 - 1
	seen := 0
	for d.More() {
		key, keyErr := d.Token()
		if keyErr != nil {
			err = errors.New("malformed routing decision field")
			return
		}
		var bit int
		switch key {
		case "tier":
			bit, err = 1<<0, d.Decode(&tier)
		case "risk":
			bit, err = 1<<1, d.Decode(&risk)
		case "ready":
			var value *bool
			bit, err = 1<<2, d.Decode(&value)
			if err == nil {
				if value == nil {
					err = errors.New("ready must be a boolean")
				} else {
					ready = *value
				}
			}
		case "confidence":
			bit, err = 1<<3, d.Decode(&confidence)
		case "reason":
			bit, err = 1<<4, d.Decode(&reason)
		default:
			err = errors.New("unexpected routing decision field")
			return
		}
		if err != nil || seen&bit != 0 {
			err = fmt.Errorf("invalid or repeated routing decision field %q", key)
			return
		}
		seen |= bit
	}
	if token, tokenErr := d.Token(); tokenErr != nil || token != json.Delim('}') {
		err = errors.New("malformed routing decision object")
		return
	}
	if _, trailing := d.Token(); trailing != io.EOF {
		err = errors.New("expected only one JSON object from triage")
		return
	}
	if seen != allFields {
		err = errors.New("routing decision requires tier, risk, ready, confidence, and reason")
		return
	}
	if err = factory.ValidateRouteTier(tier); err != nil {
		return
	}
	switch {
	case risk != "low" && risk != "medium" && risk != "high":
		err = errors.New("routing risk must be low, medium, or high")
	case confidence != "low" && confidence != "high":
		err = errors.New("routing confidence must be low or high")
	case strings.ContainsRune(reason, '\x00'):
		err = errors.New("routing reason must not contain NUL characters")
	case strings.TrimSpace(reason) == "" || strings.ContainsAny(reason, "\r\n\u0085\u2028\u2029") || utf8.RuneCountInString(reason) > 300:
		err = errors.New("routing reason must be a nonempty single line of at most 300 characters")
	}
	return
}
