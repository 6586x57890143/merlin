package english

import "testing"

func TestWords(t *testing.T) {
	if len(Words) < 40000 || !Words["post"] || Words["munki"] {
		t.Fatalf("%d words", len(Words))
	}
}
