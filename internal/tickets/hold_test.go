package tickets

import "testing"

func TestTheMergeHoldIsStoredCarriedAndApproved(t *testing.T) {
	store := openStore(t)
	ticket, _, err := store.CreateTicket(t.Context(), NewTicket{Source: "api", Repo: "owner/repo", Title: "T", Body: "Do it", Agent: "default", CreatedBy: "alice", SourceKey: "k"})
	if err != nil {
		t.Fatal(err)
	}
	set := func(shipping string) {
		t.Helper()
		if _, err := store.q().ExecContext(t.Context(), `UPDATE tickets SET state=?,pr_number=7,pr_state=?,shipping=?,merge_hold='' WHERE id=?`, StatePRReady, PROpen, shipping, ticket.ID); err != nil {
			t.Fatal(err)
		}
		if err := store.carryMergeHolds(t.Context()); err != nil {
			t.Fatal(err)
		}
		if ticket, err = store.Ticket(t.Context(), ticket.ID); err != nil {
			t.Fatal(err)
		}
	}
	for shipping, want := range map[string]MergeHold{
		`{"hold":""}`:                  {},
		`{"hold":"auto-merge is off"}`: {},
		`{"hold":"the review"}`:        {PR: 7, Reason: "the review"},
		`broken`:                       {PR: 7, Reason: UnknownHold},
	} {
		if set(shipping); ticket.MergeHold != want {
			t.Errorf("%s: hold = %+v, want %+v", shipping, ticket.MergeHold, want)
		}
	}
	set(`{"hold":"the review"}`)
	stale := ticket
	approved, err := store.ApproveMerge(t.Context(), ticket.ID, 7, MergeApproval{By: "ann", Head: "abc"}, "held: the review", `{"since":"new"}`, "ann approved")
	if err != nil || approved.MergeHold.Held() || approved.MergeHold.Reason != "the review" || approved.ApprovedBy != "ann" || approved.MergeState != "waiting for CI" {
		t.Fatalf("approved = %+v, %v", approved, err)
	}
	// A look that began before the approval must not end the new wait.
	if _, changed, err := store.SetShipping(t.Context(), stale, Shipped{}); err != nil || changed {
		t.Fatalf("changed = %v, %v", changed, err)
	}
	stale.PRStateAt = approved.PRStateAt
	if _, changed, err := store.SetShipping(t.Context(), stale, Shipped{}); err != nil || changed {
		t.Fatalf("same time: changed = %v, %v", changed, err)
	}
	if _, requeued, err := store.StewardRequeue(t.Context(), stale, StewardRequeueRequest{MaxRetries: 2, Prompt: "Fix it"}); err != nil || requeued {
		t.Fatalf("requeued = %v, %v", requeued, err)
	}
}
