// Package maintenance fences new control-plane work without interrupting work
// that was already admitted.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

var ErrFenced = errors.New("control plane is in maintenance; retry after it resumes")

// Fence observes a local marker in an operator-controlled directory. Any
// directory entry at the marker path holds admission closed, as does an error
// establishing that the marker is absent.
type Fence struct {
	marker   string
	mu       sync.Mutex
	inFlight int
}

type Status struct {
	Configured bool `json:"configured"`
	Fenced     bool `json:"fenced"`
	InFlight   int  `json:"in_flight"`
}

func New(marker string) (*Fence, error) {
	if marker == "" {
		return nil, nil
	}
	if !filepath.IsAbs(marker) {
		return nil, fmt.Errorf("maintenance marker must be an absolute path")
	}
	return &Fence{marker: filepath.Clean(marker)}, nil
}

func (f *Fence) fenced() (bool, error) {
	if _, err := os.Lstat(f.marker); err == nil {
		return true, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return true, err
	}
	// A missing directory (for example, a mount that disappeared) is not
	// evidence that the operator removed the marker to resume admission.
	parent, err := os.Stat(filepath.Dir(f.marker))
	if err != nil {
		return true, err
	}
	if !parent.IsDir() {
		return true, fmt.Errorf("maintenance marker parent is not a directory")
	}
	return false, nil
}

// Status takes a single admission snapshot. InFlight counts admitted control
// plane operations, not active runner leases or host processes.
func (f *Fence) Status() (Status, error) {
	if f == nil {
		return Status{}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	fenced, err := f.fenced()
	return Status{Configured: true, Fenced: fenced, InFlight: f.inFlight}, err
}

type fenceKey struct{}

func WithFence(ctx context.Context, f *Fence) context.Context {
	if f == nil {
		return ctx
	}
	return context.WithValue(ctx, fenceKey{}, f)
}

func noop() {}

// Begin admits a single operation. The caller must defer the returned finish
// function when admitted. Marker changes never cancel admitted operations.
func Begin(ctx context.Context) (finish func(), admitted bool) {
	f, _ := ctx.Value(fenceKey{}).(*Fence)
	if f == nil {
		return noop, true
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if fenced, _ := f.fenced(); fenced {
		return nil, false
	}
	f.inFlight++
	return f.finish, true
}

func (f *Fence) finish() {
	f.mu.Lock()
	f.inFlight--
	f.mu.Unlock()
}
