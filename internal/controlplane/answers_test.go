package controlplane

import (
	"testing"

	"github.com/owainlewis/machinist/internal/tickets"
)

func TestOnlyWebAnswersCount(t *testing.T) {
	said := "The question was: Who ends it?\nMy answer: The firm."
	got := answers([]tickets.Entry{{Kind: tickets.EntryComment, Body: said, SourceKey: "github:1"}, {Kind: tickets.EntryComment, Body: said}})
	if len(got) != 1 || got[0] != (answer{"Who ends it?", "The firm."}) {
		t.Fatalf("answers = %+v", got)
	}
}
