package recaps

import (
	"math"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// The noise filter: everything here is free, and decides what a model is
// ever shown. It leans to leaving things out, since a recap that missed a
// joke is fine and one made of small talk is the thing it exists to avoid,
// except where the room said otherwise: reactions and replies keep a
// message whatever it says.

var (
	linkRe = regexp.MustCompile(`https?://\S+`)
	// commandRe is a message to a bot: anything after !, $, ; or %, and one
	// word after . or ? (".rank", "?help"; ".net is great" is talk). Not
	// ">", which is greentext.
	commandRe = regexp.MustCompile(`^([!$;%][a-zA-Z]|[.?][a-zA-Z]\w*$)`)
	// tokenRe is a custom emoji, mention or channel link, which carry no
	// words of their own.
	tokenRe = regexp.MustCompile(`<a?:\w+:\d+>|<[@#][!&]?\d+>`)
)

// filler is what a channel says between things being said. A message made
// only of these, with nobody reacting or answering, is noise.
var filler = map[string]bool{
	"lol": true, "lmao": true, "lmfao": true, "rofl": true, "haha": true, "hahaha": true, "hehe": true, "xd": true,
	"ok": true, "okay": true, "k": true, "kk": true, "yes": true, "yeah": true, "yea": true, "ya": true, "yep": true, "yup": true,
	"no": true, "nah": true, "nope": true, "same": true, "true": true, "fr": true, "real": true, "based": true, "facts": true,
	"ty": true, "thx": true, "thanks": true, "np": true, "gm": true, "gn": true, "hi": true, "hey": true, "hello": true, "yo": true,
	"sup": true, "bye": true, "cya": true, "wb": true, "welcome": true, "nice": true, "cool": true, "wow": true, "omg": true,
	"bruh": true, "damn": true, "rip": true, "w": true, "l": true, "f": true, "oof": true, "ikr": true, "idk": true, "imo": true,
	"wait": true, "what": true, "huh": true, "hm": true, "hmm": true, "oh": true, "ah": true, "lmk": true, "brb": true,
	"good": true, "morning": true, "night": true, "everyone": true, "all": true, "guys": true, "yall": true, "u": true, "too": true, "me": true, "this": true, "it": true, "is": true,
}

// words is the letter words in text, lowercased, with links, emoji and
// mentions taken out.
func words(text string) []string {
	text = tokenRe.ReplaceAllString(linkRe.ReplaceAllString(text, " "), " ")
	return strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r) && r != '\''
	})
}

// onlyFiller is whether every word is filler, as typed or squashed back to
// its word ("goood", "lolll", "hahahaha").
func onlyFiller(ws []string) bool {
	for _, w := range ws {
		if !filler[w] && !filler[squash(w, 2)] && !filler[squash(w, 1)] {
			return false
		}
	}
	return true
}

// squash collapses a run of one letter to at most n ("sooo" to "so" at 1,
// "goood" to "good" at 2) and a laugh of any length to "haha".
func squash(w string, n int) string {
	if strings.Count(w, "ha") >= 2 && strings.Trim(w, "ha") == "" {
		return "haha"
	}
	var b strings.Builder
	var last rune
	run := 0
	for _, r := range w {
		if r == last {
			run++
		} else {
			last, run = r, 1
		}
		if run <= n {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// sift is the messages worth a model's attention, scored, in the order they
// were said. Repeats, opted-out authors and anything noise is dropped.
func sift(all []message, optedOut []string) []message {
	byID := make(map[string]int, len(all))
	for i, m := range all {
		byID[m.id] = i
	}
	// Answers count for what they answer, even when the answer is "lol".
	for _, m := range all {
		// Somebody opted out shapes nothing, their answers included.
		if i, ok := byID[m.replyTo]; ok && m.authorID != "" && m.authorID != all[i].authorID && !slices.Contains(optedOut, m.authorID) {
			all[i].replies++
		}
	}
	seen := map[string]bool{}
	var out []message
	for _, m := range all {
		if m.authorID == "" || slices.Contains(optedOut, m.authorID) {
			continue
		}
		text := strings.TrimSpace(m.text)
		// A bot command, unless the room made something of it.
		if commandRe.MatchString(text) && m.reactions < 2 && m.replies == 0 {
			continue
		}
		ws := words(text)
		m.words = len(ws)
		dup := m.channelID + "\x00" + m.authorID + "\x00" + strings.Join(ws, " ")
		// What the room took up is no repeat, and wordless posts share a key.
		if seen[dup] && m.reactions == 0 && m.replies == 0 && len(ws) > 0 {
			continue
		}
		seen[dup] = true
		if !worth(m, ws) {
			continue
		}
		m.score = score(m)
		out = append(out, m)
	}
	slices.SortStableFunc(out, func(a, b message) int { return a.at.Compare(b.at) })
	return out
}

// worth is whether one message is more than noise on its own.
func worth(m message, ws []string) bool {
	// The room decided: two reactions or an answer from somebody else.
	if m.reactions >= 2 || m.replies > 0 {
		return true
	}
	switch {
	case len(ws) == 0:
		// Emoji, a sticker, a bare link or picture: nothing said about it,
		// and nobody took it up.
		return false
	case onlyFiller(ws):
		// "yes" to a question is the answer; alone it is noise.
		return m.replyTo != ""
	case len(ws) < 3 && m.replyTo == "" && m.attachments == 0:
		return false
	}
	return true
}

// score is how much one message is likely to matter: what it says, then
// what the room made of it.
func score(m message) float64 {
	s := math.Min(float64(m.words), 60) / 12
	if strings.Contains(m.text, "?") {
		s += 0.5
	}
	if m.attachments > 0 {
		s += 0.5
	}
	return s + 2*math.Log2(1+float64(m.reactions)) + 1.5*math.Min(float64(m.replies), 6)
}
