package recaps

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// errUnread is a window too little of which could be read to call it quiet.
var errUnread = errors.New("recaps: too little could be read")

// errUnusable is an answer with nothing in it that could be posted.
var errUnusable = errors.New("recaps: nothing in the answer could be posted")

// writeTimeout bounds one recap: reading, the call, and a tournament's two
// more when one is due (due needs that much left). The interaction's token
// lasts fifteen minutes.
const writeTimeout = 7 * time.Minute

// descriptionRoom is Discord's 4096 for an embed description, less a margin.
const descriptionRoom = 4000

// outcome is one recap written, or not, and what it took.
type outcome struct {
	plan    plan
	sent    int
	read    int
	partial bool
	recap   recap
	cost    float64
	// learning is the part of cost a tournament spent.
	learning float64
	// pk is what was sent, and written what the model wrote before any
	// check, for teaching once the recap is posted.
	pk      packed
	written recap
	// check is what the check did, for the audit: "not run", or how many
	// highlights it rewrote and dropped. Counts only, never text.
	check string
	// slips is how many highlights used a pronoun nobody in them asked for.
	slips int
}

// compose reads the window, as far as whoever reads dest may see it, sifts
// it, and asks for the recap if anything of substance happened, into o as
// it goes: what was paid for is in o however compose ends, a panic included.
func (p *Plugin) compose(ctx context.Context, guildID, dest string, cfg Config, o *outcome) error {
	now := p.now()
	rd, err := p.read(ctx, guildID, dest, cfg, now.Add(-longWindow))
	if err != nil {
		return err
	}
	kept := p.prefilter(ctx, guildID, sift(rd.messages, cfg.OptOutUserIDs))
	o.plan, o.read, o.partial = choose(kept, now), rd.read, rd.partial
	if o.plan.tier == quiet {
		// "Nothing happened" is said only of a window read to the end, and
		// of one where something could be seen at all.
		if rd.partial || (rd.channels > 0 && rd.unseen == rd.channels) {
			return errUnread
		}
		return nil
	}
	stated, err := p.store.Pronouns(ctx, guildID)
	if err != nil {
		// Nobody's are known, so everyone is their name or they.
		p.log.Error("recaps: read pronouns", "guild", guildID, "err", err)
		stated = nil
	}
	pk := pack(o.plan, rd.names, cfg.OptOutUserIDs, stated)
	o.sent = pk.sent
	a, err := p.engine.Ask(ctx, guildID, prompt(o.plan, pk, cfg.Focus, cfg.Notes))
	o.cost = a.Cost
	if err != nil {
		return err
	}
	text := a.Text
	if _, err := parse(text, pk, o.plan.tier.highlights); err == nil && p.due(ctx, guildID, cfg) {
		text = p.tournament(ctx, guildID, cfg, o, pk, text)
	}
	// What the writer wrote is what it mentioned, for teaching: a topic the
	// check dropped was still one it saw.
	written, err := parse(text, pk, o.plan.tier.highlights)
	if err != nil {
		return err
	}
	o.written = written
	checked, ran := p.check(ctx, guildID, o, pk, text)
	r, err := parse(checked, pk, o.plan.tier.highlights)
	if err != nil {
		return err
	}
	o.check, o.slips = checkSummary(written, r, ran), pronounSlips(checked, pk)
	if o.recap, err = p.publishable(ctx, guildID, r); err != nil {
		return err
	}
	// Nothing left to post is a quiet day only if the model said so of a
	// window read to the end; if it wrote highlights and none survived, the
	// check included, or the read was cut, it is a failed recap.
	if len(o.recap.highlights) == 0 && (o.recap.offered > 0 || written.offered > 0 || o.partial) {
		// Counts and refs only, never a word of the recap or the chat.
		p.log.Info("recaps: nothing postable", "guild", guildID, "ran_check", ran,
			"written", written.offered, "written_kept", len(written.highlights), "written_unlinked", written.unlinked, "written_unread", written.unread,
			"checked", r.offered, "checked_kept", len(r.highlights), "checked_unlinked", r.unlinked, "postable", len(o.recap.highlights))
		return errUnusable
	}
	o.pk = pk
	return nil
}

// post writes and posts a recap for ix, which has been deferred, on its own
// time: a recap takes longer than a handler is given.
func (p *Plugin) post(ix *core.Ix, cfg Config) {
	defer p.release(ix.GuildID)
	var o outcome
	var posted string
	defer func() {
		if r := recover(); r != nil {
			p.log.Error("recaps: panic", "guild", ix.GuildID, "value", r)
			// Never leave the channel a "thinking" placeholder, and never
			// write a failure over a recap that is already up.
			if posted == "" {
				p.failed(ix, o, fmt.Errorf("recaps: panic: %v", r))
			}
		}
	}()
	ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
	defer cancel()
	// What was paid for is booked whether or not anything is posted, and
	// registered first so a panic after the call books it too. Booked once:
	// as soon as a recap is up, so a vote on it a moment later finds it.
	book := context.WithoutCancel(ctx)
	booked := false
	bookRun := func() {
		if booked {
			return
		}
		booked = true
		run := Run{
			GuildID: ix.GuildID, ChannelID: ix.ChannelID, MessageID: posted, CreatedAt: p.now(), WindowHours: int(o.plan.window.Hours()),
			Tier: o.plan.tier.name, Read: o.read, Kept: o.plan.kept, Sent: o.sent, Highlights: len(o.recap.highlights), Cost: o.cost - o.learning,
		}
		if run.Cost > 0 || run.MessageID != "" {
			if err := p.store.AddRun(book, run); err != nil {
				p.log.Error("recaps: book run", "guild", ix.GuildID, "err", err)
			}
		}
		// What a tournament spent is learning, booked as its own.
		p.bookLearning(book, ix.GuildID, o.learning)
	}
	defer bookRun()
	err := p.compose(ctx, ix.GuildID, ix.ChannelID, cfg, &o)
	ctx = book
	if err != nil {
		p.failed(ix, o, err)
		return
	}
	whole := len(o.recap.highlights)
	o.recap.highlights = fit(ix.GuildID, o.recap)
	cut := whole - len(o.recap.highlights)
	id, err := ix.FollowUpEmbedPosted(p.embed(ctx, ix.GuildID, o), feedback(o))
	if err != nil {
		// Never leave the channel a "thinking" placeholder.
		p.failed(ix, o, err)
		return
	}
	posted = id
	bookRun()
	// Taught from what was posted, after fit, never from what was cut; and
	// what the model wrote before any check, so a topic blocked by aimod's
	// check is not mistaken for one it left out.
	p.teach(ctx, ix.GuildID, o.pk, o.recap, o.written, o.written.offered >= o.plan.tier.highlights)
	// A quiet line costs nothing, so it counts against nobody.
	if o.cost > 0 {
		p.asked(ix.GuildID, ix.UserID)
	}
	p.record(ctx, ix.GuildID, core.ActorSystem, "recaps.posted", "", fmt.Sprintf(
		"channel=%s window=%q tier=%q read=%d kept=%d sent=%d highlights=%d cut=%d check=%q pronoun_slips=%d cost=%q asked_by=%s message=%q",
		core.MentionChannel(ix.ChannelID), windowName(o.plan.window), o.plan.tier.name, o.read, o.plan.kept, o.sent,
		len(o.recap.highlights), cut, o.check, o.slips, dollars(o.cost), core.MentionUser(ix.UserID),
		"[recap]("+core.MessageLink(ix.GuildID, ix.ChannelID, id)+")"))
}

// failed answers a recap that could not be written, and logs why.
func (p *Plugin) failed(ix *core.Ix, o outcome, err error) {
	log := p.log.With("guild", ix.GuildID, "cost", o.cost)
	var u interface{ Unavailable() bool }
	key := voice.KeyRecapFailed
	switch {
	case errors.As(err, &u) && u.Unavailable():
		log.Info("recaps: no model", "err", err)
		key = voice.KeyRecapUnavailable
	case errors.Is(err, errNotHere):
		log.Info("recaps: not here", "channel", ix.ChannelID)
		key = voice.KeyRecapNotHere
	case errors.Is(err, errNoAccess), errors.Is(err, errUnread):
		log.Info("recaps: unreadable guild", "err", err)
	default:
		log.Error("recaps: not written", "err", err)
	}
	msg := p.speaker.Line(context.Background(), ix.GuildID, key, nil)
	if o.cost > 0 {
		msg += fmt.Sprintf("\n-# the attempt cost %s", dollars(o.cost))
	}
	if ferr := ix.FollowUpEmbed(core.Embed(core.ColorWarning, "no recap", msg)); ferr != nil {
		log.Error("recaps: answer failure", "err", ferr)
	}
}

// embed is the recap as posted: a record, so an embed, lowercase, with what
// it cost on every one.
func (p *Plugin) embed(ctx context.Context, guildID string, o outcome) discord.Embed {
	title := "recap: the last " + windowName(o.plan.window)
	var b strings.Builder
	if len(o.recap.highlights) == 0 {
		b.WriteString(p.speaker.Line(ctx, guildID, voice.KeyRecapQuiet, nil))
		if o.recap.headline != "" {
			b.WriteString("\n-# " + o.recap.headline)
		}
	} else {
		b.WriteString(o.recap.headline)
	}
	for _, h := range fit(guildID, o.recap) {
		b.WriteString(part(guildID, h))
	}
	e := core.Embed(core.ColorInfo, title, core.TruncateEmbedDescription(b.String()))
	e.Footer = &discord.EmbedFooter{Text: footer(o)}
	return e
}

// fit is the highlights that go into the embed: whole ones, in the order
// written, to Discord's limit, since one cut in half loses its links. The
// noise picker and the booked count are these, never the rest.
func fit(guildID string, r recap) []highlight {
	size := len(r.headline) + 200 // the quiet line or headline, with room
	for i, h := range r.highlights {
		if size += len(part(guildID, h)); size > descriptionRoom {
			return r.highlights[:i]
		}
	}
	return r.highlights
}

// part is one highlight as the embed shows it, with one jump link, to the
// message it rests on most: a link costs a hundred characters of the
// embed's four thousand, and three each left the words a quarter of it.
func part(guildID string, h highlight) string {
	m := h.links[0]
	return "\n\n**" + h.title + "**\n" + h.body + "\n-# " + core.MentionChannel(m.channelID) + " · [jump](" + core.MessageLink(guildID, m.channelID, m.id) + ")"
}

// footer is what one recap read and what it cost.
func footer(o outcome) string {
	cost := dollars(o.cost)
	if o.learning > 0 {
		cost += " (" + dollars(o.learning) + " of it learning)"
	}
	s := fmt.Sprintf("recaps · cost %s · %s read, %s kept, %s sent · %s", cost,
		count(o.read), count(o.plan.kept), count(o.sent), o.plan.tier.name)
	if o.partial {
		s += " · partly read"
	}
	return s
}

func windowName(d time.Duration) string {
	return fmt.Sprintf("%d hours", int(d.Hours()))
}

// dollars is a cost to the hundredth of a cent, which is where recaps live.
func dollars(v float64) string { return fmt.Sprintf("$%.4f", v) }

// count is n with thousands marked.
func count(n int) string {
	s := fmt.Sprint(n)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	return s
}

func (p *Plugin) record(ctx context.Context, guildID, actor, action, was, now string) {
	if err := p.audit.Record(ctx, guildID, actor, action, was, now); err != nil {
		p.log.Error("recaps: audit failed", "guild", guildID, "action", action, "err", err)
	}
}
