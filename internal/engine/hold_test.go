package engine

import (
	"context"

	"github.com/owainlewis/machinist/internal/ship"
)

// NoHold is a pull request nobody holds.
type NoHold struct{}

func (NoHold) CheckHold(context.Context) error       { return nil }
func (NoHold) RemoveHold(context.Context) error      { return nil }
func (NoHold) Body(context.Context) (string, error)  { return "", nil }
func (NoHold) SetBody(context.Context, string) error { return nil }

func (NoHold) DefaultBranch(context.Context) (string, error) { return "main", nil }

func (NoHold) NotConflictFix(context.Context, ship.PullRequest, string) (string, error) {
	return "the branch has commits pushed after the review", nil
}
func (NoHold) BrokenBase(context.Context, ship.PullRequest, string) (string, error) { return "", nil }
