package sources

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/owainlewis/machinist/internal/tickets"
)

// shortReads answers at most max replies at once.
type shortReads struct {
	Tracker
	max int
}

func (s shortReads) Replies(ctx context.Context, since, until time.Time) ([]Reply, error) {
	replies, err := s.Tracker.Replies(ctx, since, until)
	if err == nil && len(replies) > s.max {
		return nil, ErrTooManyReplies
	}
	return replies, err
}

func TestAReplyToARunningJobDoesNotDelayOtherJobs(t *testing.T) {
	for name, limit := range map[string]int{"one read": 0, "too many replies for one read": 1} {
		t.Run(name, func(t *testing.T) {
			p := newGHPolling(t, "owner/repo")
			if limit > 0 {
				p.poller.Tracker = shortReads{Tracker: p.tracker, max: limit}
			}
			p.poll(t)
			p.now = p.now.Add(time.Minute)
			ids := map[int]string{}
			for number, title := range map[int]string{1: "Running", 2: "Ended"} {
				p.fake.addIssue("owner/repo", number, title, "Details", "machinist", "alice", p.now)
			}
			p.poll(t)
			for _, job := range p.tickets(t) {
				ids[map[string]int{"Running": 1, "Ended": 2}[job.Title]] = job.ID
			}
			end := func(id string) {
				t.Helper()
				if _, _, err := p.store.Apply(t.Context(), id, tickets.StateWorking, tickets.Transition{State: tickets.StateFailed, Message: "Failed."}); err != nil {
					t.Fatal(err)
				}
			}
			times := func(id, text string) int {
				t.Helper()
				entries, err := p.store.Entries(t.Context(), id)
				if err != nil {
					t.Fatal(err)
				}
				return strings.Count(tickets.RenderLog(entries), text)
			}
			end(ids[2])

			say := func(number int, body string) {
				p.now = p.now.Add(time.Minute)
				p.fake.addComment("owner/repo", number, "alice", body, p.now)
			}
			say(1, "First for running.")
			say(2, "Only for ended.")
			say(1, "Second for running.")
			p.now = p.now.Add(time.Minute)
			p.poll(t)
			if got := p.state(t, ids[2]); got != tickets.StateWorking || times(ids[2], "Only for ended.") != 1 {
				t.Fatalf("the reply to the ended job waited: state = %q", got)
			}
			if times(ids[1], "for running.") != 0 {
				t.Fatal("the running job got a reply")
			}
			// Days later both are read again.
			end(ids[2])
			p.now = p.now.Add(48 * time.Hour)
			p.poll(t)
			if got := p.state(t, ids[2]); got != tickets.StateFailed || times(ids[2], "Only for ended.") != 1 {
				t.Fatalf("the reply ran twice: state = %q", got)
			}
			end(ids[1])
			p.poll(t)
			if got := p.state(t, ids[1]); got != tickets.StateWorking || times(ids[1], "First for running.") != 1 || times(ids[1], "Second for running.") != 1 {
				t.Fatalf("the replies to the running job: state = %q", got)
			}
			end(ids[1])
			p.poll(t)
			if p.state(t, ids[1]) != tickets.StateFailed || p.state(t, ids[2]) != tickets.StateFailed {
				t.Fatal("a reply ran twice")
			}
		})
	}
}
