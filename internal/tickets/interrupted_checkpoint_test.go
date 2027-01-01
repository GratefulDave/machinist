package tickets

import (
	"reflect"
	"testing"

	"github.com/owainlewis/machinist/internal/protocol"
)

func TestCloudStageInterruptionKeepsCheckpointAndNewInput(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	ticket := createTicket(t, store, "cloud:interrupted")
	run := claimRun(t, store, ticket).Run

	const body = "Use the newer requirements on retry."
	if _, added, err := store.AddInput(ctx, ticket.ID, Input{Kind: EntryComment, Body: body, SourceKey: "cloud:interrupted:comment"}); err != nil || !added {
		t.Fatalf("new input: added=%v err=%v", added, err)
	}
	checkpoint := &protocol.Checkpoint{
		FailedStep:   "review",
		BaseRef:      "origin/main",
		Patch:        []byte("patch from earlier successful work"),
		ControlFiles: map[string]string{"review.json": `{"verdict":"accepted"}`},
	}
	_, transitioned, err := store.CompleteRun(ctx, RunCompletion{RunID: run.ID, Status: RunCancelled, Checkpoint: checkpoint}, func(_ Ticket, status string) Transition {
		if status != RunInterrupted {
			t.Errorf("interrupted stage reported as %q", status)
		}
		return Transition{State: StateWorking}
	})
	if err != nil || !transitioned {
		t.Fatalf("interrupted completion: transitioned=%v err=%v", transitioned, err)
	}

	next := claimRun(t, store, ticket)
	if next.Run.ResumeFromStep != "" || next.Run.CheckpointRunID != "" {
		t.Fatalf("new requirements unexpectedly resumed at %q from %q", next.Run.ResumeFromStep, next.Run.CheckpointRunID)
	}
	found := false
	for _, entry := range next.Entries {
		if entry.Kind == EntryComment && entry.Body == body && entry.ConsumedByRun == next.Run.ID {
			found = true
		}
	}
	if !found {
		t.Fatal("retry did not claim the new requirements")
	}
	stored, err := store.RunCheckpoint(ctx, run.ID)
	if err != nil || !reflect.DeepEqual(stored, checkpoint) {
		t.Fatalf("interrupted run checkpoint = %#v, err=%v; want %#v", stored, err, checkpoint)
	}
}
