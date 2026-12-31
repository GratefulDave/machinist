package ship

import "strings"

// A merge queue reads these words in a pull request's "**Overall:" line to see
// whether a person must decide.
const (
	overallLine  = "**Overall:"
	heldWords    = "Held for human review"
	allowedWords = "Auto-merge eligible"
)

// HeldInBody returns the line of a pull request's text that says it is held for
// a person, or "".
func HeldInBody(body string) string {
	for line := range strings.Lines(body) {
		if strings.HasPrefix(line, overallLine) && strings.Contains(line, heldWords) && !strings.Contains(line, allowedWords) {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

// HeldReason says why a pull request's text holds it, or "" when it does not.
func HeldReason(body string) string {
	line := HeldInBody(body)
	if _, reason, _ := strings.Cut(line, heldWords+"."); strings.TrimSpace(reason) != "" {
		return strings.TrimSpace(reason)
	}
	return strings.TrimSpace(strings.ReplaceAll(strings.TrimPrefix(line, overallLine), "**", ""))
}

// HasOverall says whether a pull request's text says if it is held.
func HasOverall(body string) bool {
	_, found := replaceOverall(body, "")
	return found
}

// HeldBody is body with a line that says the pull request is held for reason.
func HeldBody(body, reason string) string {
	reason = strings.ReplaceAll(strings.Join(strings.Fields(reason), " "), allowedWords, "auto-merge")
	line := overallLine + "** " + heldWords + ". " + reason
	if replaced, found := replaceOverall(body, line); found {
		return replaced
	}
	return strings.TrimSpace(line+"\n\n"+body) + "\n"
}

// ApprovedBody is body with its line that says the pull request is held
// replaced by one that says who approved it.
func ApprovedBody(body, by, head string) string {
	if HeldInBody(body) == "" {
		return body
	}
	replaced, _ := replaceOverall(body, overallLine+"** "+allowedWords+". "+strings.Join(strings.Fields(by), " ")+" approved merging "+ShortSHA(head)+".")
	return replaced
}

func replaceOverall(body, line string) (string, bool) {
	found := false
	var b strings.Builder
	for old := range strings.Lines(body) {
		if !strings.HasPrefix(old, overallLine) {
			b.WriteString(old)
			continue
		}
		if !found {
			b.WriteString(line + "\n")
		}
		found = true
	}
	return b.String(), found
}

// ShortSHA is a commit as people read it.
func ShortSHA(sha string) string { return sha[:min(len(sha), 7)] }
