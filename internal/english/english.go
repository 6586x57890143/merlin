// Package english is the 40,000 commonest words of English, from SCOWL (its
// licence is english.LICENSE). Regenerated from the wordlist-english npm
// package, sizes 10 to 35: lowercase, letters only, and of the two-letter
// entries only the words.
package english

import (
	_ "embed"
	"strings"
)

//go:embed english.txt
var list string

// Words is the list as a set.
var Words = func() map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(list) {
		out[w] = true
	}
	return out
}()
