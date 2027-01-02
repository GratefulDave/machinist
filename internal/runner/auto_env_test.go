package runner

import (
	"slices"
	"testing"
)

func TestStepOverrideEnvironmentSetsAndClearsEffortAndTransport(t *testing.T) {
	base := []string{"PATH=/usr/bin", "MACHINIST_HARNESS=stale", "MACHINIST_MODEL=stale", "MACHINIST_EFFORT=stale", "MACHINIST_TRANSPORT=stale"}
	env := stepOverrideEnvironment(base, Step{Name: "s1", Harness: "claude", Model: "opus", Effort: "high", Transport: "vm"})
	want := []string{"PATH=/usr/bin", "MACHINIST_HARNESS=claude", "MACHINIST_MODEL=opus", "MACHINIST_EFFORT=high", "MACHINIST_TRANSPORT=vm"}
	if !slices.Equal(env, want) {
		t.Fatalf("got %q, want %q", env, want)
	}
	cleared := stepOverrideEnvironment(base, Step{Name: "s2"})
	if !slices.Equal(cleared, []string{"PATH=/usr/bin"}) {
		t.Fatalf("cleared got %q", cleared)
	}
}
