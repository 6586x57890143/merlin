package recaps

import (
	"cmp"
	"fmt"
	"maps"
	"math"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

const (
	// burstGap splits one channel's day into conversations.
	burstGap = 30 * time.Minute
	// heavyReactions makes one message a moment on its own.
	heavyReactions = 5
	// shortWindow is used when it already holds recentEnough conversations;
	// longWindow otherwise.
	shortWindow  = 12 * time.Hour
	longWindow   = 24 * time.Hour
	recentEnough = 4
	// lineMax is the most of one message a model is shown, in runes.
	lineMax = 280
	// joinWithin folds one author's run of messages into one line.
	joinWithin = 3 * time.Minute
	// lineOverhead is what a line carries besides its words: "m123 somebodyslong: ",
	// " [+12]", " [img]", " (to m99)".
	lineOverhead = 50
	// quoteMax is how much of an unsent reply target a line quotes.
	quoteMax = 80
)

// tier is how much a recap says, from how much happened.
type tier struct {
	name string
	// highlights is the most asked for, chars the most of the window
	// sent and tokens the ceiling on what comes back. The ceiling counts
	// thinking, which the recap is given room for: who said what to whom is
	// worked out, not skimmed. How long the recap is comes from the prompt.
	highlights, chars, tokens int
	detail                    string
}

// The room is generous: a model shown a twentieth of a busy channel's day
// joins the fragments into stories nobody told. A recap costs well under a
// cent at busy.
var (
	quiet  = tier{name: "quiet"}
	light  = tier{name: "light", highlights: 4, chars: 10000, tokens: 8000, detail: "two to four sentences each"}
	normal = tier{name: "normal", highlights: 6, chars: 28000, tokens: 12000, detail: "three to five sentences each"}
	busy   = tier{name: "busy", highlights: 8, chars: 64000, tokens: 16000,
		detail: "in detail: what was said, by whom, to whom, how it went and how it ended"}
)

// tierFor is how much to say about n conversations of substance holding
// kept messages between them. Both count: one channel busy all day is a
// single conversation by the clock and a busy day by any other measure.
func tierFor(n, kept int) tier {
	switch {
	case n == 0:
		return quiet
	case n > 8 || kept > 400:
		return busy
	case n > 3 || kept > 100:
		return normal
	}
	return light
}

// cluster is one conversation: a channel's messages with no long silence.
type cluster struct {
	channelID  string
	messages   []message
	people     map[string]bool
	weight     float64
	start, end time.Time
	top        int // the most reactions on one message
}

func (c cluster) substantive() bool {
	return (len(c.messages) >= 3 && len(c.people) >= 2) || c.top >= heavyReactions
}

// clusters is ms as conversations, heaviest first.
func clusters(ms []message) []cluster {
	ms = slices.Clone(ms)
	slices.SortStableFunc(ms, func(a, b message) int { return a.at.Compare(b.at) })
	open := map[string]int{} // channel ID -> index in out
	var out []cluster
	for _, m := range ms {
		i, ok := open[m.channelID]
		if !ok || m.at.Sub(out[i].end) > burstGap {
			out = append(out, cluster{channelID: m.channelID, people: map[string]bool{}, start: m.at})
			i = len(out) - 1
			open[m.channelID] = i
		}
		c := &out[i]
		c.messages = append(c.messages, m)
		c.people[m.authorID] = true
		c.end = m.at
		c.weight += m.score
		c.top = max(c.top, m.reactions)
	}
	for i := range out {
		out[i].weight *= math.Sqrt(float64(len(out[i].people)))
	}
	slices.SortStableFunc(out, func(a, b cluster) int { return cmp.Compare(b.weight, a.weight) })
	return out
}

// plan is what one recap covers and how much it says.
type plan struct {
	window time.Duration
	tier   tier
	// clusters are the conversations of substance, heaviest first.
	clusters []cluster
	kept     int // messages through the filter, in the window
}

// choose picks the window: the last twelve hours when they hold enough on
// their own, the last day otherwise.
func choose(ms []message, now time.Time) plan {
	cut := now.Add(-shortWindow)
	recent := slices.DeleteFunc(slices.Clone(ms), func(m message) bool { return m.at.Before(cut) })
	if p := planFor(recent, shortWindow); len(p.clusters) >= recentEnough {
		return p
	}
	return planFor(ms, longWindow)
}

func planFor(ms []message, window time.Duration) plan {
	p := plan{window: window, kept: len(ms)}
	for _, c := range clusters(ms) {
		if c.substantive() {
			p.clusters = append(p.clusters, c)
		}
	}
	p.tier = tierFor(len(p.clusters), p.kept)
	return p
}

// packed is a window as a model reads it. People and messages go by short
// aliases, which cost little and can't be made up: an alias the model
// writes that isn't here is dropped.
type packed struct {
	text  string
	users map[string]string  // alias -> user ID
	refs  map[string]message // alias -> message
	// grounds is who each ref may name: its author, whom it answers, and
	// whom it mentions, as user IDs.
	grounds map[string][]string
	sent    int
	legend  []string
	// cluster is the conversation each sent message was in, by message ID.
	cluster map[string]int
	// lines are the lines as sent, by ref, and to is the ref each answers,
	// for the check of an answer against what it cites (check.go).
	lines map[string]string
	to    map[string]string
	// names are people's names as shown, by user ID, and near who took part
	// in each conversation sent (wrote, was answered or mentioned), by its
	// index: someone a highlight names without citing them is named plainly
	// if they were in its conversation.
	names map[string]string
	near  map[int]map[string]bool
	// pronouns are what people asked to be called, by user ID, and gaps how
	// many messages were left out just before a ref, where any were.
	pronouns map[string]string
	gaps     map[string]int
	// others is the alias behind each other name in the legend, by nameKey,
	// or "" for one two people share. Apart from users, which judged turns
	// around.
	others map[string]string
}

// shown is id's name as a reader sees it, made safe to post.
func (pk packed) shown(id string) string {
	n := pk.names[id]
	if !strings.ContainsFunc(n, unicode.IsLetter) {
		return "someone"
	}
	return markdown.Replace(strings.TrimSpace(spaceRe.ReplaceAllString(punctuation.Replace(n), " ")))
}

// aliasOf is the alias of whoever name means: the alias itself, or another
// name the legend gives one person only, read by its letters and digits.
func (pk packed) aliasOf(name string) (string, bool) {
	k := nameKey(name)
	if _, ok := pk.users[k]; ok {
		return k, true
	}
	a := pk.others[k]
	return a, a != ""
}

// nameKey is name's letters and digits, lowercased.
func nameKey(name string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, strings.ToLower(name))
}

// nameAlias is how a model reads someone: their name, lowercased, in letters
// and digits only, so a member who says "steve" in a message and the lines
// steve wrote read alike. An opaque u37 was told apart from u73 across
// hundreds of lines by a legend at the top, and models put words on the
// wrong one. A name with nothing usable, or one that reads as a ref, is
// u and its number; a taken one gets a number.
func nameAlias(name string, taken map[string]string, n int) string {
	var b []rune
	for _, r := range strings.ToLower(name) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b = append(b, r)
		}
		if len(b) == aliasMax {
			break
		}
	}
	a := string(b)
	if len(b) < 2 || reservedAlias.MatchString(a) || !strings.ContainsFunc(a, unicode.IsLetter) {
		a = fmt.Sprintf("u%d", n)
	}
	for base, i := a, 2; taken[a] != ""; i++ {
		a = fmt.Sprintf("%s%d", base, i)
	}
	return a
}

// aliasMax is the longest alias, in runes.
const aliasMax = 16

// reservedAlias is what a name may not be: a message ref, a fallback alias,
// or a word the prompt gives a meaning.
var reservedAlias = regexp.MustCompile(`^(?:[um]\d+|someone|img|role)$`)

// pack writes p's conversations into the tier's room, heaviest first, each
// given room by its weight. Inside one, the messages that matter most are
// kept, in the order they were said. stated is the pronouns members set for
// themselves, or nil if that could not be read (pronouns.go).
func pack(p plan, names map[string]string, optedOut []string, stated map[string]string) packed {
	out := packed{users: map[string]string{}, refs: map[string]message{}, grounds: map[string][]string{}, cluster: map[string]int{},
		lines: map[string]string{}, to: map[string]string{}, names: map[string]string{}, near: map[int]map[string]bool{},
		pronouns: map[string]string{}, gaps: map[string]int{}, others: map[string]string{}}
	alias := map[string]string{} // user ID -> alias
	handles := map[string]string{}
	for _, c := range p.clusters {
		for _, m := range c.messages {
			if m.handle != "" {
				handles[m.authorID] = m.handle
			}
		}
	}
	user := func(id, name string) string {
		if a, ok := alias[id]; ok {
			return a
		}
		// Pronouns in a name are no part of it: the alias is sam, not samsheher.
		name, inName := splitName(name)
		a := nameAlias(name, out.users, len(alias)+1)
		alias[id], out.users[a] = a, id
		if s := pronounsOf(id, inName, stated); s != "" {
			out.pronouns[id] = s
		}
		out.names[id] = clean(name, 32)
		// The name as shown and the username, for a message that calls
		// them that: "william" for someone shown as Justitsministeriet.
		var also []string
		for _, n := range []string{clean(name, 32), clean(handles[id], 32)} {
			if n != "" && !strings.EqualFold(n, a) && !slices.ContainsFunc(also, func(s string) bool { return strings.EqualFold(s, n) }) {
				also = append(also, n)
			}
		}
		for _, n := range also {
			k := nameKey(n)
			if k == "" || reservedAlias.MatchString(k) {
				continue
			}
			if had, ok := out.others[k]; ok && had != a {
				out.others[k] = ""
			} else {
				out.others[k] = a
			}
		}
		entry := out.entry(a)
		if len(also) > 0 {
			entry += " (" + strings.Join(also, ", ") + ")"
		}
		out.legend = append(out.legend, entry)
		return a
	}
	var total float64
	for _, c := range p.clusters {
		total += c.weight
	}
	var body strings.Builder
	room := p.tier.chars
	for ci, c := range p.clusters {
		if room <= 0 {
			break
		}
		share := min(room, max(500, int(float64(p.tier.chars)*c.weight/math.Max(total, 1))))
		head := fmt.Sprintf("\n## #%s, %s to %s utc, %d people, %d messages\n",
			clean(names[c.channelID], 40), c.start.UTC().Format("15:04"), c.end.UTC().Format("15:04"), len(c.people), len(c.messages))
		lines := pick(c.messages, share-len(head), func(t string) int {
			return len(unmention(t, names, func(string) string { return "u000" }))
		})
		if len(lines) == 0 {
			continue
		}
		body.WriteString(head)
		room -= len(head)
		ref := map[string]string{} // message ID -> alias
		mentioned := map[string]string{}
		pos := make(map[string]int, len(c.messages))
		for i, m := range c.messages {
			maps.Copy(mentioned, m.mentions)
			pos[m.id] = i
		}
		next := 0 // the first message of c not yet written or marked
		for _, l := range lines {
			a := fmt.Sprintf("m%d", len(out.refs)+1)
			// What was left out between two lines is marked, so the model
			// doesn't read them as said one after the other and join them.
			if skipped := pos[l.first.id] - next; skipped > 0 {
				n, _ := fmt.Fprintf(&body, "(%d not shown)\n", skipped)
				room -= n
				out.gaps[a] = skipped
			}
			next = pos[l.ids[len(l.ids)-1]] + 1
			// What a run drew counts for the run: its reactions, and a run of
			// several is never weak (teach).
			m := l.first
			m.reactions = l.reactions
			if l.count > 1 {
				m.words = max(m.words, 8)
			}
			out.refs[a], out.cluster[l.first.id] = m, ci
			for _, id := range l.ids {
				ref[id] = a
			}
			grounds := []string{l.first.authorID}
			person := func(id string) string {
				if name, ok := mentioned[id]; ok && !slices.Contains(optedOut, id) {
					grounds = append(grounds, id)
					return user(id, name)
				}
				return "someone"
			}
			s := a + " " + user(l.first.authorID, l.first.author) + ": " + unmention(l.text, names, person)
			if l.reactions > 0 {
				s += fmt.Sprintf(" [+%d]", l.reactions)
			}
			if l.attachments > 0 {
				s += " [img]"
			}
			// Who a reply answers, always: by ref when that was sent, else by
			// who wrote it and what they said, so "you" has someone to mean.
			if to, ok := ref[l.first.replyTo]; ok {
				grounds = append(grounds, out.refs[to].authorID)
				s += " (to " + to + ")"
				out.to[a] = to
			} else if id := l.first.replyAuthorID; id != "" && !slices.Contains(optedOut, id) {
				grounds = append(grounds, id)
				s += fmt.Sprintf(" (to %s: %q)", user(id, l.first.replyAuthor), unmention(clean(l.first.replyText, quoteMax), names, func(string) string { return "someone" }))
			} else if l.first.replyTo != "" {
				s += " (to someone)"
			}
			out.grounds[a], out.lines[a] = grounds, s
			if out.near[ci] == nil {
				out.near[ci] = map[string]bool{}
			}
			for _, id := range grounds {
				out.near[ci][id] = true
			}
			body.WriteString(s + "\n")
			room -= len(s) + 1
			out.sent += l.count
		}
	}
	out.text = "people: " + strings.Join(out.legend, ", ") + "\n" + body.String()
	return out
}

// line is one author's run of messages, folded into one.
type line struct {
	first message
	// ids are every message folded in, so a reply to any of them points here.
	ids                           []string
	text                          string
	reactions, attachments, count int
}

// pick is the lines of one conversation that fit in room characters, as
// size measures them once sent: the highest scored first, then put back in
// order.
func pick(ms []message, room int, size func(string) int) []line {
	var runs []line
	for _, m := range ms {
		t := clean(m.text, lineMax)
		if n := len(runs); n > 0 && runs[n-1].first.authorID == m.authorID && m.replyTo == "" &&
			m.at.Sub(runs[n-1].first.at) < joinWithin && len(runs[n-1].text)+len(t) < lineMax {
			r := &runs[n-1]
			r.text += " / " + t
			r.reactions += m.reactions
			r.attachments += m.attachments
			r.count++
			r.ids = append(r.ids, m.id)
			r.first.score += m.score
			continue
		}
		runs = append(runs, line{first: m, ids: []string{m.id}, text: t, reactions: m.reactions, attachments: m.attachments, count: 1})
	}
	order := make([]int, len(runs))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int { return cmp.Compare(runs[b].first.score, runs[a].first.score) })
	keep := make([]bool, len(runs))
	for _, i := range order {
		cost := size(runs[i].text) + lineOverhead
		if f := runs[i].first; f.replyAuthorID != "" {
			// The quote of what it answers, if that is not sent itself.
			cost += size(clean(f.replyText, quoteMax)) + 12
		}
		if cost > room {
			continue
		}
		room -= cost
		keep[i] = true
	}
	var out []line
	for i, r := range runs {
		if keep[i] {
			out = append(out, r)
		}
	}
	return out
}

// clean is s on one line, without braces (which are the model's for
// people), clipped to n runes.
func clean(s string, n int) string {
	s = strings.Join(strings.Fields(strings.NewReplacer("{", "(", "}", ")").Replace(s)), " ")
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}

var (
	userMention    = regexp.MustCompile(`<@!?(\d+)>`)
	roleMention    = regexp.MustCompile(`<@&\d+>`)
	channelMention = regexp.MustCompile(`<#(\d+)>`)
	customEmoji    = regexp.MustCompile(`<a?:(\w+):\d+>`)
)

// unmention is text with no IDs in it: people as their aliases, channels by
// name, roles and custom emoji by what they are.
func unmention(text string, names map[string]string, person func(id string) string) string {
	text = userMention.ReplaceAllStringFunc(text, func(t string) string {
		return person(userMention.FindStringSubmatch(t)[1])
	})
	text = channelMention.ReplaceAllStringFunc(text, func(t string) string {
		if n := names[channelMention.FindStringSubmatch(t)[1]]; n != "" {
			return "#" + clean(n, 40)
		}
		return "#channel"
	})
	return customEmoji.ReplaceAllString(roleMention.ReplaceAllString(text, "@role"), ":$1:")
}
