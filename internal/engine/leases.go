package engine

import (
	"context"
	"time"
)

// LeaseDuration is how long a run survives without a heartbeat. It is stored in
// the database, so runs outlive a control plane restart. It is long because losing
// it stops the agent: a runner that sleeps or loses its network for a while keeps
// its run, at the cost of a dead runner's job waiting this long to move.
const LeaseDuration = time.Hour

const (
	// leaseGap is a time between ticks long enough for leases to have run out
	// only because nothing here could renew them.
	leaseGap = LeaseDuration / 2
	// leaseGrace is how long runners then get to renew. They send a heartbeat
	// every 30 seconds.
	leaseGrace = 2 * time.Minute
)

// noteTick holds off lease expiry when the control plane was down or its
// machine asleep, so a run that is still going is not given to another runner.
// It compares wall clock times, because a sleeping machine can stop the
// monotonic clock.
func (e *Engine) noteTick() {
	now := e.now().Round(0)
	if now.Sub(e.lastTick) > leaseGap {
		e.leasesHeldUntil = now.Add(leaseGrace)
	}
	e.lastTick = now
}

func (e *Engine) expireLeases(ctx context.Context) error {
	if e.now().Round(0).Before(e.leasesHeldUntil) {
		return nil
	}
	expired, err := e.Store.ExpireLeases(ctx)
	if err != nil {
		return err
	}
	if expired > 0 {
		e.logf("machinist: %d runs lost their lease and were interrupted\n", expired)
	}
	if expiredScorers, err := e.Store.ExpireScorerLeases(ctx); err != nil {
		e.logf("machinist: scorer: expire leases: %v\n", err)
	} else if expiredScorers > 0 {
		e.logf("machinist: %d scorer evaluations lost their lease and were marked unavailable\n", expiredScorers)
	}
	e.pruneRunConfigs(ctx)
	return nil
}
