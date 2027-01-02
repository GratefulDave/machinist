package harness

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// MaxTokensEnv carries a step's max_tokens budget to the agents it runs.
const MaxTokensEnv = "MACHINIST_MAX_TOKENS"

// CloudStageScript is the default wrapper script for Claude VM execution.
const CloudStageScript = "claude-cloud-stage.sh"

// Budget limits the tokens one step's agents may spend together. The zero
// value is no limit.
type Budget struct {
	Max int64
	// Kill stops a running agent and everything it started.
	Kill func(*os.Process) error
}

// CloudProgram reports whether program runs on Claude Cloud. The launcher's
// path is configured on each runner, so the claude-cloud- name of a program or
// its wrapper is all that an agent file says about it.
func CloudProgram(program string) bool {
	return strings.HasPrefix(filepath.Base(program), "claude-cloud-")
}

// ErrCloudBudget refuses a budget on Claude Cloud. The launcher fetches the
// session's work only when Claude exits successfully, so a stop at the budget
// would lose that work.
var ErrCloudBudget = errors.New("max_tokens is not supported on Claude Cloud, where a stop at the budget would lose the session's work; remove max_tokens from this step")

// BudgetError says a step spent its max_tokens budget.
func BudgetError(used, budget int64) error {
	return fmt.Errorf("max_tokens budget of %d reached: the step used %d tokens", budget, used)
}

// Spent takes what an agent has used so far, as each of its messages reports
// it. A harness that reports usage only at the end never calls it.
type Spent func(Usage)
