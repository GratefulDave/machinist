package runner

import (
	"context"
	"io"
	"path/filepath"
	"testing"
	"time"
)

func TestActivityFileKeepsAQuietStepRunning(t *testing.T) {
	activity := filepath.Join(t.TempDir(), "activity")
	result, err := Execute(context.Background(), Options{
		Command: Command{Name: "quiet", Args: []string{"sh", "-c", "for i in 1 2 3 4 5 6 7 8; do touch \"$0\"; sleep 0.2; done", activity},
			Timeout: time.Minute, IdleTimeout: time.Second, ActivityFile: activity},
		Directory: t.TempDir(), DataDirectory: t.TempDir(), Stdout: io.Discard, Stderr: io.Discard,
	})
	if err != nil || result.State != StateSucceeded {
		t.Fatalf("state %s, error %v", result.State, err)
	}
}
