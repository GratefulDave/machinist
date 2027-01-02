package harness

import (
	"fmt"
	"os"
)

// MaxTokensEnv carries a step's max_tokens budget to the agents it runs.
const MaxTokensEnv = "MACHINIST_MAX_TOKENS"

// Budget limits the tokens one step's agents may spend together. The zero
// value is no limit.
type Budget struct {
	Max int64
	// Kill stops a running agent and everything it started.
	Kill func(*os.Process) error
}

// BudgetError says a step spent its max_tokens budget.
func BudgetError(used, budget int64) error {
	return fmt.Errorf("max_tokens budget of %d reached: the step used %d tokens", budget, used)
}

// Spent takes what an agent has used so far, as each of its messages reports
// it. A harness that reports usage only at the end never calls it.
type Spent func(Usage)
