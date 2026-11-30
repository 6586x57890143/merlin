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
	// lineOverhead is what a line carries besides its words: "m123 u45: ",
	// " [+12]", " [img]", " (to m99)".
	lineOverhead = 40
)

// tier is how much a recap says, from how much happened.
type tier struct {
	name string
	// highlights is the most asked for, chars the most of the window
	// sent and tokens the ceiling on what comes back. The ceiling counts
	// thinking, which some models always do (see dragoman.maxTokens), so it
	// is roomy; how long the recap is comes from the prompt.
	highlights, chars, tokens int
	detail                    string
}

var (
	quiet  = tier{name: "quiet"}
	light  = tier{name: "light", highlights: 3, chars: 6000, tokens: 4000, detail: "a sentence or two each"}
	normal = tier{name: "normal", highlights: 6, chars: 16000, tokens: 6000, detail: "two to four sentences each"}
	busy   = tier{name: "busy", highlights: 10, chars: 32000, tokens: 8000,
		detail: "in detail: what was said, by whom, how it went and how it ended"}
)

// tierFor is how much to say about n conversations of substance.
func tierFor(n int) tier {
	switch {
	case n == 0:
		return quiet
	case n <= 3:
		return light
	case n <= 8:
		return normal
	}
	return busy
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
	p.tier = tierFor(len(p.clusters))
	return p
}

// packed is a window as a model reads it. People and messages go by short
// aliases, which cost little and can't be made up: an alias the model
// writes that isn't here is dropped.
type packed struct {
	text   string
	users  map[string]string  // alias -> user ID
	refs   map[string]message // alias -> message
	sent   int
	legend []string
	// cluster is the conversation each sent message was in, by message ID.
	cluster map[string]int
}

// pack writes p's conversations into the tier's room, heaviest first, each
// given room by its weight. Inside one, the messages that matter most are
// kept, in the order they were said.
func pack(p plan, names map[string]string, optedOut []string) packed {
	out := packed{users: map[string]string{}, refs: map[string]message{}, cluster: map[string]int{}}
	alias := map[string]string{} // user ID -> alias
	user := func(id, name string) string {
		if a, ok := alias[id]; ok {
			return a
		}
		a := fmt.Sprintf("u%d", len(alias)+1)
		alias[id], out.users[a] = a, id
		out.legend = append(out.legend, a+" "+clean(name, 32))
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
		for _, m := range c.messages {
			maps.Copy(mentioned, m.mentions)
		}
		for _, l := range lines {
			a := fmt.Sprintf("m%d", len(out.refs)+1)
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
			s := a + " " + user(l.first.authorID, l.first.author) + ": " + unmention(l.text, names, func(id string) string {
				if name, ok := mentioned[id]; ok && !slices.Contains(optedOut, id) {
					return user(id, name)
				}
				return "someone"
			})
			if l.reactions > 0 {
				s += fmt.Sprintf(" [+%d]", l.reactions)
			}
			if l.attachments > 0 {
				s += " [img]"
			}
			if to, ok := ref[l.first.replyTo]; ok {
				s += " (to " + to + ")"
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
