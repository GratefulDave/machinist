package ghclient

import (
	"context"
	"fmt"
	"strings"
)

// ManagedChecks reads the aggregate from its trusted App, plus independent
// checks, for the current PR head. A head change during collection retries once.
func (c *Client) ManagedChecks(ctx context.Context, repository string, number int, appID int64, name string) ([]Check, error) {
	return c.managedChecks(ctx, repository, number, appID, name, "")
}

// ManagedChecksAtHead is ManagedChecks pinned to the head previously read by
// the watcher. If it changes, the next look must apply the review/SHA guard
// again before any result can cause a merge or a repair.
func (c *Client) ManagedChecksAtHead(ctx context.Context, repository string, number int, appID int64, name, head string) ([]Check, error) {
	if !commitSHAPattern.MatchString(head) {
		return []Check{{Name: name, Bucket: "pending"}}, nil
	}
	return c.managedChecks(ctx, repository, number, appID, name, head)
}

func (c *Client) managedChecks(ctx context.Context, repository string, number int, appID int64, name, head string) ([]Check, error) {
	pending := Check{Name: name, Bucket: "pending"}
	if appID <= 0 || name == "" {
		return nil, fmt.Errorf("invalid managed CI check policy for %s", repository)
	}
	pr, err := c.PullRequest(ctx, repository, number)
	if err != nil {
		return nil, err
	}
	for range 2 {
		if pr.State != StateOpen || pr.Number != number || !commitSHAPattern.MatchString(pr.HeadRefOid) || head != "" && pr.HeadRefOid != head {
			break
		}
		// Read the native rollup first so a same-SHA rerun noticed by the
		// aggregate lookup can never be hidden by a prior successful attempt.
		checks, err := c.Checks(ctx, repository, number)
		if err != nil {
			return nil, err
		}
		aggregate, err := c.managedAggregate(ctx, repository, number, appID, pending, pr.HeadRefOid)
		if err != nil {
			return nil, err
		}
		latest, err := c.PullRequest(ctx, repository, number)
		if err != nil {
			return nil, err
		}
		if latest.Number == pr.Number && latest.HeadRefOid == pr.HeadRefOid && latest.State == StateOpen {
			if aggregate.Bucket != "pass" {
				return []Check{aggregate}, nil
			}
			// The verified aggregate is the sole check that can request an
			// automated repair. Independent unresolved checks still block a
			// merge; native GitHub protection continues to enforce them.
			independent := checks[:0]
			for _, check := range checks {
				if check.Name == name {
					continue
				}
				if check.Bucket != "pass" && check.Bucket != "skipping" {
					check.Bucket = "pending"
				}
				independent = append(independent, check)
			}
			return append(independent, aggregate), nil
		}
		pr = latest
	}
	return []Check{pending}, nil
}

type managedCheckRun struct {
	ID          int64  `json:"id"`
	Name        string `json:"name"`
	ExternalID  string `json:"external_id"`
	HeadSHA     string `json:"head_sha"`
	Status      string `json:"status"`
	Conclusion  string `json:"conclusion"`
	DetailsURL  string `json:"details_url"`
	App         struct {
		ID int64 `json:"id"`
	} `json:"app"`
}

func (c *Client) managedAggregate(ctx context.Context, repository string, number int, appID int64, pending Check, head string) (Check, error) {
	const operation = "read checks"
	endpoint := fmt.Sprintf("repos/%s/commits/%s/check-runs?app_id=%d&filter=all&per_page=100", repository, head, appID)
	output, err := c.run(ctx, repository, operation, nil, "api", "--paginate", "--slurp", endpoint)
	if err != nil {
		return pending, err
	}
	var pages []struct {
		Total *int              `json:"total_count"`
		Runs  []managedCheckRun `json:"check_runs"`
	}
	if err := decode(operation, output, &pages); err != nil {
		return pending, err
	}
	if len(pages) == 0 || pages[0].Total == nil {
		return pending, nil
	}
	wantID := fmt.Sprintf("fleet:v1:%s:%d:%s", strings.ToLower(repository), number, strings.ToLower(head))
	ids := make(map[int64]struct{})
	var latest managedCheckRun
	for _, page := range pages {
		if page.Total == nil || *page.Total != *pages[0].Total || page.Runs == nil {
			return pending, nil
		}
		for _, run := range page.Runs {
			if _, duplicate := ids[run.ID]; run.ID <= 0 || duplicate {
				return pending, nil
			}
			ids[run.ID] = struct{}{}
			// The publisher creates a fresh check run for each same-head
			// retry, with a new ID and the same external identity.
			if run.ID > latest.ID && run.App.ID == appID && run.Name == pending.Name && (run.ExternalID == wantID || run.ExternalID == "") {
				latest = run
			}
		}
	}
	// A more recent run without its identity is incomplete evidence, not a
	// reason to fall back to an older green result.
	if len(ids) != *pages[0].Total || latest.ExternalID != wantID || !strings.EqualFold(latest.HeadSHA, head) {
		return pending, nil
	}
	pending.Link = latest.DetailsURL
	if latest.Status == "completed" {
		switch latest.Conclusion {
		case "success":
			pending.Bucket = "pass"
		case "failure":
			// The enrolled App uses failure only for proven test/code failures.
			pending.Bucket = "fail"
		}
	}
	return pending, nil
}
