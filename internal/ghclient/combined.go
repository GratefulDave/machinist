package ghclient

import (
	"context"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Combined is the merged pull request that carried a closed one's changes in.
type Combined struct {
	Number   int
	MergedAt time.Time
	MergeSHA string
}

// reference is a pull request named in text, by URL or as #n. A name with a
// repository in front, such as other/repo#7, is not one.
var reference = regexp.MustCompile(`(?:github\.com/([\w.-]+/[\w.-]+)/pull/|(?:^|[^\w/#&])#)(\d+)\b`)

func references(text, repository string) []int {
	var found []int
	for _, match := range reference.FindAllStringSubmatch(text, -1) {
		if match[1] != "" && !strings.EqualFold(match[1], repository) {
			continue
		}
		if number, err := strconv.Atoi(match[2]); err == nil {
			found = append(found, number)
		}
	}
	return found
}

type combinedView struct {
	State    string     `json:"state"`
	Base     string     `json:"baseRefName"`
	Body     string     `json:"body"`
	MergedAt *time.Time `json:"mergedAt"`
	Comments []struct {
		Body string `json:"body"`
	} `json:"comments"`
	MergeCommit *struct {
		OID string `json:"oid"`
	} `json:"mergeCommit"`
}

// maxCandidates bounds the requests one closed pull request costs.
const maxCandidates = 5

// MergedIn finds the pull request that a closed one went in with: one its
// comments or text name, which is merged into the same base branch and names it
// back. It returns a zero Combined when there is none.
func (c *Client) MergedIn(ctx context.Context, repository string, number int) (Combined, error) {
	if err := validRepository(repository); err != nil {
		return Combined{}, err
	}
	view := func(number int) (combinedView, error) {
		var pr combinedView
		output, err := c.run(ctx, repository, "read pull request", nil, "pr", "view", strconv.Itoa(number), "--repo", repository, "--json", "state,baseRefName,body,comments,mergedAt,mergeCommit")
		if err != nil {
			return pr, err
		}
		return pr, decode("read pull request", output, &pr)
	}
	closed, err := view(number)
	if err != nil {
		return Combined{}, err
	}
	// The newest comment says how it ended, so it is read first.
	var named []int
	for _, comment := range slices.Backward(closed.Comments) {
		named = append(named, references(comment.Body, repository)...)
	}
	named = append(named, references(closed.Body, repository)...)
	tried := map[int]bool{number: true}
	for _, candidate := range named {
		if tried[candidate] || len(tried) > maxCandidates {
			continue
		}
		tried[candidate] = true
		pr, err := view(candidate)
		if IsRateLimit(err) || IsTransient(err) {
			return Combined{}, err
		}
		// The number may be an issue's, which is no pull request.
		if err != nil || pr.State != StateMerged || pr.Base != closed.Base || pr.MergedAt == nil || pr.MergeCommit == nil || !slices.Contains(references(pr.Body, repository), number) {
			continue
		}
		return Combined{Number: candidate, MergedAt: *pr.MergedAt, MergeSHA: pr.MergeCommit.OID}, nil
	}
	return Combined{}, nil
}
