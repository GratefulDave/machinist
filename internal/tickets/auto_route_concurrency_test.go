package tickets

import (
	"errors"
	"testing"
)

func TestAutoRouteConcurrentCompletionAndInput(t *testing.T) {
	store := openStore(t)
	ctx := t.Context()
	spec := request("route:race")
	spec.Agent = "auto"
	ticket, _, err := store.CreateTicket(ctx, spec)
	if err != nil {
		t.Fatal(err)
	}

	// Keep one older claim in history to ensure routing does not release it.
	older := claimRun(t, store, ticket)
	if _, _, err := store.CompleteRun(ctx, RunCompletion{RunID: older.Run.ID, Status: RunInterrupted}, completeTo(StateWorking)); err != nil {
		t.Fatal(err)
	}
	if _, added, err := store.AddInput(ctx, ticket.ID, Input{Kind: EntryComment, Body: "Classify this", SourceKey: "route:triage-input"}); err != nil || !added {
		t.Fatalf("triage input: added=%v err=%v", added, err)
	}
	triage := claimRun(t, store, ticket)

	const message = "Auto → simple: low risk; localized edit"
	start := make(chan struct{})
	type result struct {
		ticket  Ticket
		changed bool
		err     error
	}
	completions := make(chan result, 2)
	for range 2 {
		go func() {
			<-start
			updated, transitioned, err := store.CompleteRun(ctx, RunCompletion{RunID: triage.Run.ID, Status: RunSucceeded}, func(Ticket, string) Transition {
				return Transition{State: StateWorking, NextPreset: "simple", Message: message}
			})
			completions <- result{updated, transitioned, err}
		}()
	}
	input := make(chan result, 1)
	go func() {
		<-start
		updated, added, err := store.AddInput(ctx, ticket.ID, Input{Kind: EntryComment, Body: "New context", SourceKey: "route:late-input"})
		input <- result{updated, added, err}
	}()
	close(start)

	comment := <-input
	first, second := <-completions, <-completions
	if !comment.changed || comment.err != nil {
		t.Fatalf("concurrent input: added=%v err=%v", comment.changed, comment.err)
	}
	if first.err != nil {
		first, second = second, first
	}
	if first.err != nil || !first.changed || second.changed || !errors.Is(second.err, ErrRunNotActive) {
		t.Fatalf("want one completion and one inactive replay; got (%v, %v) and (%v, %v)", first.changed, first.err, second.changed, second.err)
	}

	// AddInput sees the routed pipeline iff the successful completion ran
	// first. Otherwise its comment must invalidate that routing decision.
	wantMessages := 0
	switch comment.ticket.Agent {
	case "simple":
		wantMessages = 1
	case "auto":
	default:
		t.Fatalf("unexpected input pipeline %q", comment.ticket.Agent)
	}
	next := claimRun(t, store, ticket)
	if next.Ticket.Agent != comment.ticket.Agent || first.ticket.Agent != comment.ticket.Agent {
		t.Fatalf("pipeline disagrees: completion=%q, input=%q, next=%q", first.ticket.Agent, comment.ticket.Agent, next.Ticket.Agent)
	}
	claims := make(map[string]string)
	messages := 0
	for _, entry := range next.Entries {
		switch entry.Kind {
		case EntryRequest, EntryComment:
			claims[entry.Body] = entry.ConsumedByRun
		case EntryMessage:
			if entry.Body == message {
				messages++
			}
		}
	}
	if messages != wantMessages {
		t.Fatalf("route messages=%d, want %d", messages, wantMessages)
	}
	if len(claims) != 3 || claims[spec.Body] != older.Run.ID || claims["Classify this"] != next.Run.ID || claims["New context"] != next.Run.ID {
		t.Fatalf("input claims = %v; want original request kept by %s and both comments reclaimed by %s", claims, older.Run.ID, next.Run.ID)
	}
}
