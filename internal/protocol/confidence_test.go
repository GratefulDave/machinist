package protocol

import (
	"strings"
	"testing"
)

const validConfidence = `{"confidence_pct":62,"band":"low","hold":true,"axes":{
"blast_radius":{"score":2,"status":"ok","reason":"One package."},
"drift":{"score":1,"status":"ok","reason":"As asked."},
"reversibility":{"score":5,"status":"ok","reason":"A revert."},
"security":{"score":2,"status":"critical","reason":"Logs a token."},
"performance":{"score":4,"status":"ok","reason":"No change."},
"extra":{"score":9,"status":"nope","reason":"ignored"}}}`

func TestParseConfidence(t *testing.T) {
	got, err := ParseConfidence([]byte(validConfidence))
	if err != nil {
		t.Fatal(err)
	}
	if got.Percent != 62 || got.Band != "low" || !*got.Hold || got.Axes.Security.Status != "critical" || got.Axes.BlastRadius.Score != 2 {
		t.Fatalf("confidence = %+v", got)
	}
	long := strings.Replace(validConfidence, "Logs a token.", strings.Repeat("é", 1000), 1)
	if got, err = ParseConfidence([]byte(long)); err != nil || len([]rune(got.Axes.Security.Reason)) != maxConfidenceReason {
		t.Fatalf("long reason: %v", err)
	}
}

func TestParseConfidenceRejectsWhatItCannotTrust(t *testing.T) {
	for name, body := range map[string]string{
		"not JSON":     "90%",
		"percent":      strings.Replace(validConfidence, `"confidence_pct":62`, `"confidence_pct":101`, 1),
		"no percent":   strings.Replace(validConfidence, `"confidence_pct":62,`, "", 1),
		"band":         strings.Replace(validConfidence, `"band":"low"`, `"band":"sure"`, 1),
		"score":        strings.Replace(validConfidence, `"score":2`, `"score":0`, 1),
		"status":       strings.Replace(validConfidence, `"critical"`, `"fine"`, 1),
		"no hold":      strings.Replace(validConfidence, `"hold":true,`, "", 1),
		"null hold":    strings.Replace(validConfidence, `"hold":true`, `"hold":null`, 1),
		"missing axis": strings.Replace(validConfidence, `"drift"`, `"draft"`, 1),
		"too large":    validConfidence + strings.Repeat(" ", MaxControlFileBytes),
	} {
		if got, err := ParseConfidence([]byte(body)); err == nil {
			t.Errorf("%s: accepted %+v", name, got)
		}
	}
}
