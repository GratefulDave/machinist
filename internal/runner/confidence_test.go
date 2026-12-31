package runner

import "testing"

func TestARunCarriesTheMergeConfidenceAStepLeft(t *testing.T) {
	axis := `{"score":5,"status":"ok","reason":"Fine."}`
	body := `{"confidence_pct":90,"band":"high","hold":false,"axes":{"blast_radius":` + axis + `,"drift":` + axis + `,"reversibility":` + axis + `,"security":` + axis + `,"performance":` + axis + `}}`
	result, _ := run(t, stepsRequest(Step{Name: "confidence", Run: `printf '%s' '` + body + `' > "$MACHINIST_DIR/confidence.json"`}))
	if result.Confidence == nil || result.Confidence.Percent != 90 {
		t.Fatalf("result = %+v", result)
	}
	result, _ = run(t, stepsRequest(Step{Name: "confidence", Run: `echo nonsense > "$MACHINIST_DIR/confidence.json"`}))
	if result.State != StateSucceeded || result.Confidence != nil {
		t.Fatalf("result = %+v", result)
	}
}
