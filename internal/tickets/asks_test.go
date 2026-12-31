package tickets

import "testing"

func TestAsksOwnerLeavesOutWhatWaitsForCI(t *testing.T) {
	held := MergeHold{PR: 1, Reason: "label"}
	for name, tc := range map[string]struct {
		ticket Ticket
		want   bool
	}{
		"gate":    {Ticket{State: StateWaiting}, true},
		"held":    {Ticket{State: StatePRReady, PRNumber: 1, MergeHold: held}, true},
		"ci":      {Ticket{State: StatePRReady, PRNumber: 1, Shipping: "{}"}, false},
		"closed":  {Ticket{State: StatePRReady, PRNumber: 1, PRState: PRClosed}, false},
		"working": {Ticket{State: StateWorking}, false},
	} {
		if got := tc.ticket.AsksOwner(); got != tc.want {
			t.Errorf("%s: AsksOwner() = %v, want %v", name, got, tc.want)
		}
	}
}
