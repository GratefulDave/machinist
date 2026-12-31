package engine

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/owainlewis/machinist/internal/ghclient"
	"github.com/owainlewis/machinist/internal/tickets"
)

// CIRunReader reads what a repository's CI runs cost.
type CIRunReader interface {
	CompletedRuns(ctx context.Context, repository string, day time.Time) ([]ghclient.WorkflowRun, error)
	RunCost(ctx context.Context, repository string, run int64) (int, float64, error)
}

const (
	ciInterval = 10 * time.Minute
	// ciDays is how far back the first read goes.
	ciDays = 14
	// ciReads caps the runs read for one repository in one pass, to leave
	// GitHub's request allowance to the jobs.
	ciReads = 200
)

// runCI reads CI costs at start and then every ciInterval until ctx ends. It
// runs on its own: catching up takes minutes, which pull request checks must
// not wait for.
func (e *Engine) runCI(ctx context.Context) {
	if e.CI == nil {
		return
	}
	for {
		if err := e.checkCI(ctx); err != nil && ctx.Err() == nil {
			e.logf("machinist: CI costs: %v\n", err)
		}
		if !e.wait(ctx, ciInterval) {
			return
		}
	}
}

// checkCI stores the cost of CI runs that completed since the last pass. It
// reads the oldest first, so that the newest stored run marks how far it got.
func (e *Engine) checkCI(ctx context.Context) error {
	now := time.Now().UTC()
	repos, err := e.Store.Repos(ctx)
	if err != nil {
		return err
	}
	var failures []error
	for _, repo := range repos {
		if err := e.readCI(ctx, repo, now); err != nil {
			failures = append(failures, fmt.Errorf("%s: %w", repo, err))
			// The allowance is shared: asking on would only use more of it.
			if ghclient.IsRateLimit(err) {
				break
			}
		}
	}
	return errors.Join(failures...)
}

func (e *Engine) readCI(ctx context.Context, repo string, now time.Time) error {
	read, newest, err := e.Store.CIRead(ctx, repo, now.AddDate(0, 0, -ciDays))
	if err != nil {
		return err
	}
	// A day back again, for runs that were still going at the last pass.
	from := now.AddDate(0, 0, 1-ciDays)
	if !newest.IsZero() {
		from = newest.AddDate(0, 0, -1)
	}
	left := ciReads
	for day := from.Truncate(24 * time.Hour); !day.After(now) && left > 0; day = day.AddDate(0, 0, 1) {
		runs, err := e.CI.CompletedRuns(ctx, repo, day)
		if err != nil {
			return err
		}
		slices.SortFunc(runs, func(a, b ghclient.WorkflowRun) int { return a.Created.Compare(b.Created) })
		for _, run := range runs {
			if attempt, ok := read[run.ID]; ok && attempt >= run.Attempt {
				continue
			}
			if left == 0 {
				break
			}
			left--
			minutes, usd, err := e.CI.RunCost(ctx, repo, run.ID)
			if err != nil {
				return err
			}
			if err := e.Store.SaveCIRun(ctx, tickets.CIRun{Repo: repo, ID: run.ID, Attempt: run.Attempt, Branch: run.Branch, Created: run.Created, Minutes: minutes, USD: usd}); err != nil {
				return err
			}
		}
	}
	return nil
}
