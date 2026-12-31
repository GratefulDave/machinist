package ghclient

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestRunCostBillsStartedMinutesOfPaidRunners(t *testing.T) {
	job := func(label, started, completed string) string {
		return `{"labels":["` + label + `"],"runner_name":"r","started_at":"` + started + `","completed_at":"` + completed + `"}`
	}
	body := `{"jobs":[` + job("ubicloud-standard-2", "2026-12-31T10:00:00Z", "2026-12-31T10:00:01Z") + `,` +
		job("ubicloud-standard-4", "2026-12-31T10:00:00Z", "2026-12-31T10:02:30Z") + `,` +
		job("ubicloud-standard-4", "2026-12-31T10:00:00Z", "2026-12-31T10:02:30Z") + `,` +
		job("self-hosted", "2026-12-31T10:00:00Z", "2026-12-31T11:00:00Z") + `]}`
	script := filepath.Join(t.TempDir(), "gh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\ncat <<'END'\n"+body+"\nEND\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	client := &Client{executable: script, timeout: time.Minute}
	minutes, usd, err := client.RunCost(t.Context(), "owner/repo", 7)
	if err != nil || minutes != 4 || usd < 0.01399 || usd > 0.01401 {
		t.Fatalf("minutes=%d usd=%v err=%v", minutes, usd, err)
	}
}
