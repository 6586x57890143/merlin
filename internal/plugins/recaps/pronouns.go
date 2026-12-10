package recaps

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/6586x57890143/merlin/internal/english"
)

// A recap writes he or she only for someone who said so themselves: with
// /recap pronouns, or in their own display name. Nothing is ever worked out
// from a given name or from what others call them, which is a guess at
// somebody's gender and an easy prank. Everyone else is their name, or they.

const (
	setHe    = "he/him"
	setShe   = "she/her"
	setThey  = "they/them"
	nameOnly = "name only"
)

// pronounSets is the closed set that may be stored, as the migration's CHECK.
var pronounSets = []string{setHe, setShe, setThey, nameOnly}

// nameSet is pronouns written in a display name: "she/her", "(they/she)",
// "| he/him/his". At least two, the first a subject, so a name that only
// holds "he" is never read as one.
var nameSet = regexp.MustCompile(`(?i)[(\[]?\s*\b(he|she|they)(?:\s*/\s*(?:him|his|he|hers|her|she|theirs|their|them|they|any|it|its))+\b\s*[)\]]?`)

// splitName is a display name without the pronouns in it, and the set they
// name: the first of a mixed one, "" for none. A name that is nothing else
// is kept whole.
func splitName(name string) (bare, set string) {
	m := nameSet.FindStringSubmatchIndex(name)
	if m == nil {
		return name, ""
	}
	switch strings.ToLower(name[m[2]:m[3]]) {
	case "he":
		set = setHe
	case "she":
		set = setShe
	default:
		set = setThey
	}
	bare = strings.Trim(strings.TrimSpace(name[:m[0]])+" "+strings.TrimSpace(name[m[1]:]), " |,-~/")
	if !strings.ContainsFunc(bare, unicode.IsLetter) {
		bare = name
	}
	return bare, set
}

// pronounsOf is what id asked to be called: what they set, else what their
// display name says (inName), else "". A nil stated is a lookup that failed,
// and then nobody's are known: a name must not override a choice that could
// not be read.
func pronounsOf(id, inName string, stated map[string]string) string {
	if stated == nil {
		return ""
	}
	if s := stated[id]; s != "" {
		return s
	}
	return inName
}

// entry is alias as the people list shows it: with the pronouns they asked
// for, if any.
func (pk packed) entry(alias string) string {
	if s := pk.pronouns[pk.users[alias]]; s != "" {
		return alias + " [" + s + "]"
	}
	return alias
}

// bareName is the person w names written without braces: an alias that is
// not also an English word, nor too short to be meant as one.
func (pk packed) bareName(w string) (id string, ok bool) {
	w = strings.ToLower(w)
	id, ok = pk.users[w]
	if !ok || english.Words[w] || utf8.RuneCountInString(w) < 3 && !fallbackAlias.MatchString(w) {
		return "", false
	}
	return id, true
}

// namedIn is the aliases of everyone a model's text names, as tidyFor reads
// it, in the order named.
func namedIn(s string, pk packed) []string {
	var out []string
	add := func(a string) {
		if a = strings.ToLower(a); pk.users[a] != "" && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	for _, g := range personRe.FindAllStringSubmatch(s, -1) {
		add(g[1] + g[2])
	}
	for _, w := range bareWord.FindAllString(s, -1) {
		if _, ok := pk.bareName(w); ok {
			add(w)
		}
	}
	return out
}

var (
	quoted = regexp.MustCompile(`"[^"]*"`)
	heRe   = regexp.MustCompile(`(?i)\b(?:he|him|his|himself)\b`)
	sheRe  = regexp.MustCompile(`(?i)\b(?:she|her|hers|herself)\b`)
)

// pronounSlips is how many of an answer's highlights, its headline counted
// as one, write he or she where nobody they name asked for it. A count for
// the audit and never a correction: "he" may be somebody who isn't a member,
// and swapping the word would break the sentence around it. Text that names
// no member is about somebody else.
func pronounSlips(text string, pk packed) int {
	var a answer
	if json.Unmarshal([]byte(text), &a) != nil {
		return 0
	}
	parts := []string{a.Headline}
	for _, h := range a.Highlights {
		parts = append(parts, h.Title+". "+h.Body)
	}
	n := 0
	for _, s := range parts {
		// What somebody is quoted saying is theirs.
		s = quoted.ReplaceAllString(punctuation.Replace(s), " ")
		named := namedIn(s, pk)
		asked := func(set string) bool {
			return slices.ContainsFunc(named, func(a string) bool { return pk.pronouns[pk.users[a]] == set })
		}
		if len(named) > 0 && (heRe.MatchString(s) && !asked(setHe) || sheRe.MatchString(s) && !asked(setShe)) {
			n++
		}
	}
	return n
}
