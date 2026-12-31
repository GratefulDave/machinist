package ghclient

import "testing"

// The jobs of real lexgenius-pipeline runs.
func TestDeferred(t *testing.T) {
	const ruff, unit, epa = "ruff (cmo top-level)", "pytest (ingestion unit)", "pytest (EPA publish, MinIO)"
	run := func(passed, skipped []string) []Check {
		checks := []Check{{Name: "route / pick", Bucket: "pass", Workflow: "CI"}, {Name: "classify", Bucket: "pass", Workflow: "CI"}}
		for _, name := range passed {
			checks = append(checks, Check{Name: name, Bucket: "pass", Workflow: "CI"})
		}
		for _, name := range skipped {
			checks = append(checks, Check{Name: "needs.classify.outputs.mode == 'deferred' && 'Deferred / " + name + "' || '" + name + "'", Bucket: "skipping", Workflow: "CI"})
		}
		return checks
	}
	left := run(nil, []string{"changed paths", ruff, unit, epa, "pipeline CI"})
	done := []string{"changed paths", "pipeline CI"}
	for name, tc := range map[string]struct {
		checks []Check
		want   bool
	}{
		"1925, 1930, #1205 and #1207: every test skipped by path": {run(done, []string{ruff, unit, epa}), false},
		"1932 without its failures":                               {run([]string{"changed paths", ruff, unit}, nil), false},
		"1935: two skipped by path":                               {run(append([]string{epa}, done...), []string{ruff, unit}), false},
		"1938: one skipped by path":                               {run(append([]string{ruff, unit}, done...), []string{epa}), false},
		"left for later":                                          {left, true},
		"left for later, then run":                                {append(run(done, []string{epa}), left...), false},
		"left for later, another workflow passed":                 {append([]Check{{Name: "deploy", Bucket: "pass", Workflow: "Preview"}}, left...), true},
		"left for later under evaluated names":                    {[]Check{{Name: "classify", Bucket: "pass"}, {Name: "Deferred / tests", Bucket: "skipping"}}, true},
		"left for later, reported as passed":                      {[]Check{{Name: "Deferred / lint", Bucket: "pass"}, {Name: "Deferred / tests", Bucket: "skipping"}}, true},
		"no checks":                                               {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Deferred(tc.checks); got != tc.want {
				t.Fatalf("Deferred = %v, want %v", got, tc.want)
			}
		})
	}
}
