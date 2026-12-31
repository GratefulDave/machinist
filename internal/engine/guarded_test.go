package engine

import (
	"context"
	"errors"
	"testing"

	"github.com/owainlewis/machinist/internal/ship"
)

type mergeCounter struct {
	ship.GitHub
	merges int
}

func (m *mergeCounter) Merge(context.Context, ship.PullRequest) (string, error) {
	m.merges++
	return "merged", nil
}

// The head can move between the check of an approval and the merge.
func TestAnApprovedMergeRefusesAnotherHead(t *testing.T) {
	store := newEngine(t).Store
	github := &mergeCounter{}
	guarded := &guardedPull{inner: github, store: store, approved: "seen"}
	_, err := guarded.Merge(t.Context(), ship.PullRequest{HeadRefOid: "pushed"})
	if transient := (*ship.TransientError)(nil); !errors.As(err, &transient) || guarded.stopped || github.merges != 0 {
		t.Fatalf("err = %v, stopped = %v, merges = %d", err, guarded.stopped, github.merges)
	}
}
