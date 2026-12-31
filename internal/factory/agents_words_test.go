package factory

import (
	"slices"
	"testing"
)

// A space inside ${...} stays in one word, which must not be split into itself
// for ever.
func TestCommandsKeepASpaceInsideAVariable(t *testing.T) {
	for text, want := range map[string][]string{
		`"${X:-two words}"`:       {"${X:-two words}"},
		`run "${X:-two words}" b`: {"run", "${X:-two words}", "b"},
	} {
		if got := commands(text); len(got) == 0 || !slices.Equal(got[0], want) {
			t.Errorf("commands(%s) = %q, want first %q", text, got, want)
		}
	}
}
