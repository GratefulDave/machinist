package maintenance

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFleetMaintenanceAttestsOnlyAfterAdmittedWorkFinishes(t *testing.T) {
	path := filepath.Join(t.TempDir(), "maintenance")
	fence, err := New(path)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithFence(t.Context(), fence)
	finish, ok := Begin(ctx)
	if !ok {
		t.Fatal("open fence refused work")
	}
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if done, ok := Begin(ctx); ok {
		done()
		t.Fatal("fenced operation admitted")
	}
	if got, err := fence.Status(); err != nil || got != (Status{Configured: true, Fenced: true, InFlight: 1}) {
		t.Fatalf("fence did not count existing work: %+v, %v", got, err)
	}
	finish()
	if got, err := fence.Status(); err != nil || got != (Status{Configured: true, Fenced: true}) {
		t.Fatalf("finished operation still counted: %+v, %v", got, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if done, ok := Begin(ctx); !ok {
		t.Fatal("admission did not resume")
	} else {
		done()
	}
}

func TestFleetMaintenanceCannotAttestMissingDirectory(t *testing.T) {
	parent := filepath.Join(t.TempDir(), "lost")
	fence, err := New(filepath.Join(parent, "maintenance"))
	if err != nil {
		t.Fatal(err)
	}
	if got, err := fence.Status(); err == nil || !got.Fenced {
		t.Fatalf("missing directory treated as available: %+v, %v", got, err)
	}
	if done, ok := Begin(WithFence(t.Context(), fence)); ok {
		done()
		t.Fatal("admitted work without marker directory")
	}
}
