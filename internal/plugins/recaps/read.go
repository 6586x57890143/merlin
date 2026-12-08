package recaps

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
)

const (
	// pageSize is Discord's own maximum for one page of messages.
	pageSize = 100
	// requestGap is one page request at a time across every recap, 40 a
	// second, under Discord's global 50 with room for the rest of the bot.
	// Per channel, disgo sleeps out the bucket itself (statistics/scan.go).
	requestGap = 25 * time.Millisecond
	// readers is how many channels are read at once.
	readers = 3
	// maxMessages bounds one recap to the newest this many of everyone's
	// messages. Reading stops starting channels once twice that is in hand,
	// so a server far busier than a recap can cover is not read to the end.
	maxMessages = 6000
	// maxPerChannel is people's messages from one channel, and maxPages
	// the pages read for them, so a channel a bot posts in all day is not
	// paged to its end for the few people in it.
	maxPerChannel = 1500
	maxPages      = 40
	// archivedPage is how many recently archived threads a channel is
	// asked for: a thread that went quiet an hour ago may hold the day.
	archivedPage = 25
	// archivedBudget is how long finding archived threads may take.
	archivedBudget = 10 * time.Second
	// readBudget is how long reading may take before the recap is written
	// from what has arrived.
	readBudget  = 60 * time.Second
	pageRetries = 2
	retryPause  = time.Second
)

// message is one message as a recap reads it, held only until the recap is
// posted.
type message struct {
	id, channelID, authorID, author string
	// handle is the author's username, which members often call them by
	// where it differs from the name shown.
	handle string
	at                              time.Time
	text                            string
	reactions, attachments          int
	replyTo                         string
	// replyAuthorID, replyAuthor and replyText are who the message answers
	// and what they said, from Discord's copy of the reply's target: the
	// target is often not among what is sent, and without it a model can only
	// guess who "you" is.
	replyAuthorID, replyAuthor, replyText string
	// mentions are the people it mentions, by ID, with their names.
	mentions map[string]string
	// replies is how many messages in the read answer this one.
	replies int
	words   int
	score   float64
}

// reading is what came back from Discord for one recap.
type reading struct {
	messages []message
	names    map[string]string // channel ID -> name
	// read is every message seen in the window, people's or not, before
	// any cap or filter.
	read int
	// partial is a channel that failed, or a cap that cut the window.
	partial bool
	// channels were read, and unseen of them showed nothing in the window
	// though they had a message in it: no history permission, or none for
	// merlin. All of them unseen is no reading at all.
	channels, unseen int
}

var (
	// errNoAccess is a guild whose channel list or roles could not be read,
	// so nothing can be told public from private.
	errNoAccess = errors.New("recaps: the channel list or roles could not be read")
	// errNotHere is a channel merlin can't find, so can't tell who reads it.
	errNotHere = errors.New("recaps: the channel asked from could not be found")
)

// guildView is a guild's channels and roles, and where a recap would land.
type guildView struct {
	access  access
	chans   []discord.GuildChannel
	threads []discord.GuildThread
	target  discord.GuildChannel
	partial bool
}

// where reads a guild's channels and roles and finds dest in them: errNoAccess
// if they can't be read, errNotHere if dest can't be found. Any channel may
// take a recap: who reads it decides what goes in (within). partial is a
// thread list that could not be read.
func (p *Plugin) where(ctx context.Context, guildID, dest string) (guildView, error) {
	in := rest.WithCtx(ctx)
	var g guildView
	gid, err := snowflake.Parse(guildID)
	if err != nil {
		return g, err
	}
	if g.chans, err = p.history.GetGuildChannels(gid, in); err != nil {
		return g, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	roles, err := p.history.GetRoles(gid, in)
	if err != nil {
		return g, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	g.access = newAccess(gid, core.ID(p.memberRole(guildID)), roles)
	active, aerr := p.history.GetActiveGuildThreads(gid, in)
	g.partial = aerr != nil
	if active != nil {
		g.threads = active.Threads
	}
	// Where the recap lands decides who reads it. A thread is seen by whoever
	// sees its parent, or fewer.
	parent := core.ID(dest)
	if !slices.ContainsFunc(g.chans, func(ch discord.GuildChannel) bool { return ch.ID() == parent }) {
		// A thread, archived or not: asked for itself.
		parent = 0
		if ch, err := p.history.GetChannel(core.ID(dest), in); err == nil {
			if th, ok := ch.(discord.GuildThread); ok && th.ParentID() != nil {
				parent = *th.ParentID()
			}
		}
	}
	for _, ch := range g.chans {
		if ch.ID() == parent {
			g.target = ch
		}
	}
	if g.target == nil {
		return g, errNotHere
	}
	return g, nil
}

// channels is what a recap posted in dest may read: channels and threads
// everyone who can see dest can read too, whatever else can or can't, that
// are not left out, and that have had a message since from. partial is
// a thread list that could not be read.
func (p *Plugin) channels(ctx context.Context, guildID, dest string, cfg Config, from time.Time) ([]discord.GuildChannel, map[string]string, bool, error) {
	g, err := p.where(ctx, guildID, dest)
	if err != nil {
		return nil, nil, g.partial, err
	}
	a, chans, threads, target, partial := g.access, g.chans, g.threads, g.target, g.partial
	left := func(ch discord.GuildChannel) bool {
		id := ch.ID().String()
		if slices.Contains(cfg.ExemptChannelIDs, id) {
			return true
		}
		// A channel left out takes its threads with it, and a category its
		// channels.
		parent := ch.ParentID()
		return parent != nil && slices.Contains(cfg.ExemptChannelIDs, parent.String())
	}
	readable := map[snowflake.ID]bool{}
	names := map[string]string{}
	var out []discord.GuildChannel
	for _, ch := range chans {
		if left(ch) || !a.within(target, ch) || (nsfw(ch) && !nsfw(target)) {
			continue
		}
		switch ch.Type() {
		case discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews:
			readable[ch.ID()] = true
			names[ch.ID().String()] = ch.Name()
			if since(ch, from) {
				out = append(out, ch)
			}
		case discord.ChannelTypeGuildForum, discord.ChannelTypeGuildMedia:
			readable[ch.ID()] = true
		}
	}
	// Threads archived since the window opened, of every channel that can
	// have them: a thread can be busy under a parent quiet for days. On their
	// own budget, busiest channels first, so a server of many channels still
	// leaves time to read, and says partly read if it ran out.
	actx, cancel := context.WithTimeout(ctx, archivedBudget)
	defer cancel()
	// Forums keep no last message in disgo, and all they hold is threads:
	// they go first.
	busiest := slices.Clone(chans)
	slices.SortStableFunc(busiest, func(x, y discord.GuildChannel) int { return cmp.Compare(threadKey(y), threadKey(x)) })
	for _, ch := range busiest {
		if !readable[ch.ID()] {
			continue
		}
		if actx.Err() != nil {
			partial = true
			break
		}
		select {
		case <-actx.Done():
			continue
		case <-p.tick:
		}
		got, err := p.history.GetPublicArchivedThreads(ch.ID(), time.Time{}, archivedPage, rest.WithCtx(actx))
		if err != nil {
			// A channel merlin may not read is skipped, as in readChannel.
			partial = partial || !unreadable(err)
			continue
		}
		threads = append(threads, got.Threads...)
	}
	seen := map[snowflake.ID]bool{}
	for _, th := range threads {
		t := th.Type()
		// A private thread is never read: its members are not the channel's.
		if seen[th.ID()] || (t != discord.ChannelTypeGuildPublicThread && t != discord.ChannelTypeGuildNewsThread) ||
			th.ParentID() == nil || !readable[*th.ParentID()] || left(th) {
			continue
		}
		seen[th.ID()] = true
		names[th.ID().String()] = th.Name()
		if since(th, from) {
			out = append(out, th)
		}
	}
	// The most recently busy first, so a cut falls on the quiet ones.
	slices.SortStableFunc(out, func(x, y discord.GuildChannel) int { return cmp.Compare(lastID(y), lastID(x)) })
	return out, names, partial, nil
}

// nsfw is whether ch is age-restricted. Forums and media channels carry it
// as a field, the rest as a method.
func nsfw(ch discord.GuildChannel) bool {
	switch c := ch.(type) {
	case discord.GuildForumChannel:
		return c.NSFW
	case discord.GuildMediaChannel:
		return c.NSFW
	case interface{ NSFW() bool }:
		return c.NSFW()
	}
	return false
}

func lastID(ch discord.GuildChannel) snowflake.ID {
	if mc, ok := ch.(discord.MessageChannel); ok && mc.LastMessageID() != nil {
		return *mc.LastMessageID()
	}
	return 0
}

// since is whether ch has had a message since from, which saves a request
// for every quiet channel.
func since(ch discord.GuildChannel, from time.Time) bool {
	id := lastID(ch)
	return id != 0 && !id.Time().Before(from)
}

// read is every message since from in the channels a recap posted in dest
// may read, the newest maxMessages of them.
func (p *Plugin) read(ctx context.Context, guildID, dest string, cfg Config, from time.Time) (reading, error) {
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	chans, names, partial, err := p.channels(ctx, guildID, dest, cfg, from)
	if err != nil {
		return reading{}, err
	}
	r := reading{names: names, partial: partial}
	// cut is set by the feeder alone, and read once the workers are done.
	cut := false
	var mu sync.Mutex
	work := make(chan discord.GuildChannel)
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for ch := range work {
				got, seen, full, err := p.readChannel(ctx, ch.ID(), from)
				mu.Lock()
				r.read += seen
				r.channels++
				if seen == 0 {
					r.unseen++
				}
				r.partial = r.partial || err != nil || !full
				r.messages = append(r.messages, got...)
				mu.Unlock()
				if err != nil {
					p.log.Info("recaps: channel not read", "guild", guildID, "channel", ch.ID(), "err", err)
				}
			}
		})
	}
feed:
	for _, ch := range chans {
		mu.Lock()
		enough := len(r.messages) >= 2*maxMessages
		mu.Unlock()
		if enough {
			cut = true
			break
		}
		select {
		case work <- ch:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	r.partial = r.partial || cut || ctx.Err() != nil
	if len(r.messages) > maxMessages {
		slices.SortFunc(r.messages, func(x, y message) int { return y.at.Compare(x.at) })
		r.messages, r.partial = r.messages[:maxMessages], true
	}
	return r, nil
}

// readChannel pages back from now to from, newest first: people's messages,
// how many messages it saw of anyone's, and whether it got all the way.
func (p *Plugin) readChannel(ctx context.Context, channelID snowflake.ID, from time.Time) ([]message, int, bool, error) {
	var out []message
	var before snowflake.ID
	seen := 0
	for range maxPages {
		if len(out) >= maxPerChannel {
			break
		}
		page, err := p.page(ctx, channelID, before)
		if unreadable(err) {
			// A channel merlin itself may not read is not a failed read:
			// what the recap covers is what she can see.
			return out, seen, true, nil
		}
		if err != nil {
			return out, seen, false, err
		}
		for _, m := range page {
			if m.CreatedAt.Before(from) {
				return out, seen, true, nil
			}
			seen++
			// What isn't a person speaking costs nothing to keep out.
			if msg := toMessage(m); msg.authorID != "" {
				out = append(out, msg)
			}
		}
		if len(page) < pageSize {
			return out, seen, true, nil
		}
		before = page[len(page)-1].ID
	}
	return out, seen, false, nil
}

// page is one page, waiting for a request slot first and asking again after
// a transient failure. A 4xx is not asked again: Missing Access stays so.
func (p *Plugin) page(ctx context.Context, channelID, before snowflake.ID) ([]discord.Message, error) {
	for attempt := 0; ; attempt++ {
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-p.tick:
		}
		msgs, err := p.history.GetMessages(channelID, 0, before, 0, pageSize, rest.WithCtx(ctx))
		if err == nil {
			// Discord pages newest first; held to it so a cursor is never wrong.
			slices.SortFunc(msgs, func(a, b discord.Message) int { return cmp.Compare(b.ID, a.ID) })
			return msgs, nil
		}
		if attempt >= pageRetries || !transient(err) {
			return nil, err
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(retryPause):
		}
	}
}

// transient is a failure worth asking again about: anything but a 4xx.
// disgo waits out a 429 itself.
func transient(err error) bool {
	if re, ok := errors.AsType[*rest.Error](err); ok && re.Response != nil {
		return re.Response.StatusCode >= 500
	}
	return true
}

func toMessage(m discord.Message) message {
	out := message{
		id: m.ID.String(), channelID: m.ChannelID.String(), authorID: m.Author.ID.String(), author: m.Author.Username, handle: m.Author.Username,
		at: m.CreatedAt, text: m.Content, attachments: len(m.Attachments) + len(m.StickerItems),
	}
	if m.Author.GlobalName != nil && *m.Author.GlobalName != "" {
		out.author = *m.Author.GlobalName
	}
	// The most of any one emoji: one member reacting with five different
	// ones is still one member.
	for _, r := range m.Reactions {
		out.reactions = max(out.reactions, r.Count)
	}
	for _, u := range m.Mentions {
		if out.mentions == nil {
			out.mentions = map[string]string{}
		}
		out.mentions[u.ID.String()] = u.EffectiveName()
	}
	if m.MessageReference != nil && m.MessageReference.MessageID != nil && m.Type == discord.MessageTypeReply {
		out.replyTo = m.MessageReference.MessageID.String()
		// Only a person's words are ever read, as below.
		if t := m.ReferencedMessage; t != nil && !t.Author.Bot && !t.Author.System && t.WebhookID == nil && t.Author.ID != 0 {
			out.replyAuthorID, out.replyAuthor, out.replyText = t.Author.ID.String(), t.Author.EffectiveName(), t.Content
		}
	}
	// What isn't a person speaking, or can't be told from one, is never read.
	if m.Author.Bot || m.Author.System || m.WebhookID != nil || m.Author.ID == 0 ||
		(m.Type != discord.MessageTypeDefault && m.Type != discord.MessageTypeReply) ||
		len(m.MessageSnapshots) > 0 {
		out.text, out.authorID = "", ""
	}
	if out.authorID != "" && m.Poll != nil && m.Poll.Question.Text != nil {
		out.text = strings.TrimSpace(out.text + " [poll: " + *m.Poll.Question.Text + "]")
	}
	return out
}

// unreadable is Discord refusing merlin a channel's history: Missing
// Access, or Missing Permissions for history it can view.
func unreadable(err error) bool {
	return core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeMissingAccess)) ||
		core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeLackPermissionsToPerformAction))
}

// threadKey orders channels for the archived-thread lookup.
func threadKey(ch discord.GuildChannel) snowflake.ID {
	switch ch.(type) {
	case discord.GuildForumChannel, discord.GuildMediaChannel:
		return ^snowflake.ID(0)
	}
	return lastID(ch)
}
