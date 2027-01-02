package harness

import "io"

// Omp runs Oh My Pi (omp) in print mode and reads its --mode json events.
// The task is the last argument, since omp reads its message from the command
// line.
type Omp struct{}

func (Omp) Name() string { return "omp" }

func (Omp) Command(request Request) ([]string, string) {
	args := []string{"omp", "--print", "--mode", "json", "--no-session", "--append-system-prompt", request.System}
	if request.Model != "" {
		args = append(args, "--model", request.Model)
	}
	if request.Effort != "" {
		args = append(args, "--thinking", request.Effort)
	}
	return append(args, "--", request.Prompt), ""
}

// Format copies Oh My Pi's JSON events from r to w as readable lines.
func (Omp) Format(r io.Reader, w io.Writer, cwd string, report ModelReport, spent Spent) (*Usage, error) {
	return formatPiEvents(r, w, cwd, report, spent, "Oh My Pi started")
}
