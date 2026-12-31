package engine

import "context"

// NoHold is a pull request nobody holds.
type NoHold struct{}

func (NoHold) CheckHold(context.Context) error       { return nil }
func (NoHold) RemoveHold(context.Context) error      { return nil }
func (NoHold) Body(context.Context) (string, error)  { return "", nil }
func (NoHold) SetBody(context.Context, string) error { return nil }

func (NoHold) DefaultBranch(context.Context) (string, error) { return "main", nil }
