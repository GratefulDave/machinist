package ghclient

import (
	"context"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
)

func isChangelog(name string) bool { return path.Base(name) == "CHANGELOG.md" }

// ChangelogConflict says whether head and base both changed the same
// CHANGELOG.md since they parted. GitHub does not say which files conflict, but
// only a file both sides changed can.
func (c *Client) ChangelogConflict(ctx context.Context, repository, base, head string) (bool, error) {
	base = url.PathEscape(base)
	ours, err := c.compare(ctx, repository, base, head)
	if err != nil {
		return false, err
	}
	theirs, err := c.compare(ctx, repository, head, base)
	if err != nil {
		return false, err
	}
	for _, file := range ours.Files {
		if isChangelog(file.Filename) && slices.ContainsFunc(theirs.Files, func(other comparedFile) bool { return other.Filename == file.Filename }) {
			return true, nil
		}
	}
	return false, nil
}

// sameChangelogChange says whether head changes the changelog file as reviewed
// did, although their patches differ. Every pull request adds to the same place
// there, so resolving a conflict moves the entries around it.
func (c *Client) sameChangelogChange(ctx context.Context, repository, file string, before comparison, reviewed, merged, head string) (bool, error) {
	var texts [4]string
	for i, commit := range []string{before.MergeBase.SHA, reviewed, merged, head} {
		output, err := c.run(ctx, repository, "read changelog", nil, "api", "--method", "GET", "-H", "Accept: application/vnd.github.raw+json",
			"repos/"+repository+"/contents/"+(&url.URL{Path: file}).EscapedPath()+"?ref="+url.QueryEscape(commit))
		if IsNotFound(err) {
			// One side added or removed the whole file.
			return false, nil
		}
		if err != nil {
			return false, err
		}
		texts[i] = string(output)
	}
	return keepsBothChanges(texts[0], texts[1], texts[2], texts[3]), nil
}

// keepsBothChanges says whether head is the changelog base with the change from
// ancestor to reviewed made to it, and nothing else. The entries of each side
// must be in their own order and under their own release.
func keepsBothChanges(ancestor, reviewed, base, head string) bool {
	old, ours, theirs, result := changelogEntries(ancestor), changelogEntries(reviewed), changelogEntries(base), changelogEntries(head)
	added, removed := without(ours, old), without(old, ours)
	kept := without(theirs, removed)
	if len(kept) != len(theirs)-len(removed) {
		return false
	}
	// A release heading both sides added is there once.
	added = slices.DeleteFunc(added, func(entry changelogEntry) bool {
		return entry.line == entry.release && slices.Contains(kept, entry)
	})
	return slices.Equal(without(result, added), kept) && slices.Equal(without(result, kept), added)
}

// changelogEntry is a line of a changelog and the release heading above it.
type changelogEntry struct{ release, line string }

var changeKind = regexp.MustCompile(`^### (Added|Changed|Deprecated|Removed|Fixed|Security)$`)

// changelogEntries lists the lines of a changelog, without blank lines, the
// standard headings for a kind of change and repeated release headings.
func changelogEntries(text string) []changelogEntry {
	var entries []changelogEntry
	release := ""
	seen := map[string]bool{}
	for line := range strings.Lines(text) {
		line = strings.TrimRight(line, " \t\r\n")
		if line == "" || changeKind.MatchString(line) {
			continue
		}
		if strings.HasPrefix(line, "## ") {
			release = line
			if seen[release] {
				continue
			}
			seen[release] = true
		}
		entries = append(entries, changelogEntry{release, line})
	}
	return entries
}

// without returns entries with the first of each entry in taken left out.
func without(entries, taken []changelogEntry) []changelogEntry {
	count := map[changelogEntry]int{}
	for _, entry := range taken {
		count[entry]++
	}
	var left []changelogEntry
	for _, entry := range entries {
		if count[entry] > 0 {
			count[entry]--
			continue
		}
		left = append(left, entry)
	}
	return left
}
