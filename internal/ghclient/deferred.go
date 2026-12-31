package ghclient

import "strings"

// Deferred says whether a workflow left its tests for later, as a merge queue
// makes it do. It then skips jobs that offer the name "Deferred / <job>", and
// nothing of it passes but the jobs that choose what to run. GitHub names every
// skipped job by its unevaluated expression, such as
// mode == 'deferred' && 'Deferred / tests' || 'tests', so a run that skips a job
// the change does not touch offers that name too, but another of its jobs passes.
func Deferred(checks []Check) bool {
	offered := map[string]bool{}
	for _, check := range checks {
		if check.Bucket == "skipping" && strings.Contains(check.Name, "Deferred / ") {
			offered[check.Workflow] = true
		}
	}
	for _, check := range checks {
		if check.Bucket == "pass" && !choosesJobs(check.Name) {
			delete(offered, check.Workflow)
		}
	}
	return len(offered) > 0
}

// choosesJobs says whether a job only decides what runs, or stands for one that
// was deferred.
func choosesJobs(name string) bool {
	return name == "classify" || name == "route" || strings.HasPrefix(name, "route / ") || strings.HasPrefix(name, "Deferred / ")
}
