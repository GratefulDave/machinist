package ghclient

import (
	"cmp"
	"slices"
	"strings"
	"time"

	"github.com/owainlewis/machinist/internal/protocol"
)

// rollupCheck is one entry of gh's statusCheckRollup: a check run, or a commit
// status, which has a context and a state instead.
type rollupCheck struct {
	Name         string `json:"name"`
	Context      string `json:"context"`
	WorkflowName string `json:"workflowName"`
	Status       string `json:"status"`
	Conclusion   string `json:"conclusion"`
	State        string `json:"state"`
	DetailsURL   string `json:"detailsUrl"`
	TargetURL    string `json:"targetUrl"`
	StartedAt    string `json:"startedAt"`
}

func (c rollupCheck) state() string {
	switch {
	case c.Context != "":
		switch c.State {
		case "SUCCESS":
			return "passed"
		case "PENDING", "EXPECTED":
			return "running"
		}
		return "failed"
	case c.Status == "IN_PROGRESS":
		return "running"
	case c.Status != "COMPLETED":
		return "waiting"
	case c.Conclusion == "SUCCESS" || c.Conclusion == "NEUTRAL":
		return "passed"
	case c.Conclusion == "SKIPPED":
		return "skipped"
	case c.Conclusion == "CANCELLED":
		return "cancelled"
	}
	return "failed"
}

// order sorts the runs of a check by start. One that has not finished and has
// no start yet is the newest.
func (c rollupCheck) order() string {
	if c.Status != "COMPLETED" && (c.StartedAt == "" || strings.HasPrefix(c.StartedAt, "0001-")) {
		return "~"
	}
	return c.StartedAt
}

// summarizeCI says where a pull request's checks stand. A check that ran again
// counts once, as its latest run.
func summarizeCI(rollup []rollupCheck, draft bool) *protocol.CI {
	rollup = slices.Clone(rollup)
	slices.SortStableFunc(rollup, func(a, b rollupCheck) int { return cmp.Compare(a.order(), b.order()) })
	latest := map[[2]string]rollupCheck{}
	for _, check := range rollup {
		latest[[2]string{check.WorkflowName, cmp.Or(check.Name, check.Context)}] = check
	}
	ci := &protocol.CI{Draft: draft, AsOf: time.Now().UTC()}
	var named []Check
	for key, check := range latest {
		bucket := ""
		switch check.state() {
		case "passed":
			bucket = "pass"
		case "skipped":
			bucket = "skipping"
		}
		named = append(named, Check{Name: key[1], Workflow: key[0], Bucket: bucket})
		link := cmp.Or(check.DetailsURL, check.TargetURL)
		if !strings.HasPrefix(link, "https://") {
			link = ""
		}
		ci.Checks = append(ci.Checks, protocol.CICheck{Name: key[1], State: check.state(), URL: link})
	}
	slices.SortFunc(ci.Checks, func(a, b protocol.CICheck) int { return cmp.Or(cmp.Compare(a.Name, b.Name), cmp.Compare(a.URL, b.URL)) })
	ci.Deferred = Deferred(named)
	skipped, running, waiting := 0, 0, 0
	cancelled := false
	for _, check := range ci.Checks {
		switch check.State {
		case "skipped":
			skipped++
			continue
		case "passed":
			ci.Passed++
		case "running":
			running++
		case "waiting":
			waiting++
		case "failed", "cancelled":
			// A failure is named before a cancellation.
			if ci.Failed == "" || (cancelled && check.State == "failed") {
				ci.Failed, ci.URL, cancelled = check.Name, check.URL, check.State == "cancelled"
			}
		}
		ci.Total++
	}
	switch {
	case cancelled:
		ci.State = "cancelled"
	case ci.Failed != "":
		ci.State = "failed"
	// Checks that only choose what to run must not read as a pass.
	case ci.Deferred:
		ci.State = "not started"
	// A draft that skips its heavy jobs has not had its CI yet.
	case ci.Total == 0 || (draft && skipped > 0 && running+waiting == 0):
		ci.State = "not started"
	case ci.Passed == ci.Total:
		ci.State = "passed"
	case running == 0 && ci.Passed == 0:
		ci.State = "waiting in line"
	default:
		ci.State = "running"
	}
	return ci
}
