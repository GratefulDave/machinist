package ghclient

import (
	"context"
	"fmt"
	"math"
	"regexp"
	"strconv"
	"time"
)

// WorkflowRun is one completed workflow run of a repository.
type WorkflowRun struct {
	ID      int64
	Attempt int
	Branch  string
	Created time.Time
}

// CompletedRuns lists the completed workflow runs created on a UTC day. GitHub
// lists no more than 1000 for one filter.
func (c *Client) CompletedRuns(ctx context.Context, repository string, day time.Time) ([]WorkflowRun, error) {
	var all []WorkflowRun
	for page := 1; page <= 10; page++ {
		found, err := c.findRuns(ctx, repository, fmt.Sprintf("status=completed&created=%s&page=%d", day.UTC().Format(time.DateOnly), page))
		if err != nil {
			return nil, err
		}
		for _, run := range found {
			all = append(all, WorkflowRun{ID: run.ID, Attempt: run.Attempt, Branch: run.HeadBranch, Created: run.CreatedAt})
		}
		if len(found) < 100 {
			break
		}
	}
	return all, nil
}

// ubicloud labels a paid runner and names its size.
var ubicloud = regexp.MustCompile(`^ubicloud(?:-standard-(\d+))?(?:-arm)?(?:-ubuntu-\d+)?$`)

// ubicloudCPUMinute is Ubicloud's list price for a minute of one vCPU of a
// premium x64 runner: ubicloud-standard-2 is $0.002 a minute.
const ubicloudCPUMinute = 0.001

// RunCost is the minutes a run's jobs spent on Ubicloud runners, each job
// billed by the started minute, and their list price.
func (c *Client) RunCost(ctx context.Context, repository string, run int64) (int, float64, error) {
	if err := validRepository(repository); err != nil {
		return 0, 0, err
	}
	output, err := c.run(ctx, repository, "read CI jobs", nil, "api", "--method", "GET", fmt.Sprintf("repos/%s/actions/runs/%d/jobs?filter=all&per_page=100", repository, run))
	if err != nil {
		return 0, 0, err
	}
	var found struct {
		Jobs []struct {
			Name      string    `json:"name"`
			Labels    []string  `json:"labels"`
			Runner    string    `json:"runner_name"`
			Started   time.Time `json:"started_at"`
			Completed time.Time `json:"completed_at"`
		} `json:"jobs"`
	}
	if err := decode("read CI jobs", output, &found); err != nil {
		return 0, 0, err
	}
	minutes, usd := 0, 0.0
	// Running only the failed jobs again lists the others once more under the
	// new attempt, unchanged.
	billedOnce := map[[2]string]bool{}
	for _, job := range found.Jobs {
		if job.Runner == "" || job.Started.IsZero() || !job.Completed.After(job.Started) {
			continue
		}
		ran := [2]string{job.Name + "\x00" + job.Runner, job.Started.String() + job.Completed.String()}
		if billedOnce[ran] {
			continue
		}
		billedOnce[ran] = true
		for _, label := range job.Labels {
			match := ubicloud.FindStringSubmatch(label)
			if match == nil {
				continue
			}
			cpus := 2
			if match[1] != "" {
				cpus, _ = strconv.Atoi(match[1])
			}
			billed := int(math.Ceil(job.Completed.Sub(job.Started).Minutes()))
			minutes += billed
			usd += float64(billed*cpus) * ubicloudCPUMinute
			break
		}
	}
	return minutes, usd, nil
}
