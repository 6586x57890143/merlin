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
	// maxMessages and maxPerChannel bound one read. A day busier than this
	// is recapped from its most recent part, and says so.
	maxMessages   = 6000
	maxPerChannel = 1500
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
	at                              time.Time
	text                            string
	reactions, attachments          int
	replyTo                         string
	// replies is how many messages in the read answer this one.
	replies int
	words   int
	score   float64
}

// reading is what came back from Discord for one recap.
type reading struct {
	messages []message
	names    map[string]string // channel ID -> name
	// read is every message seen in the window, before any filtering.
	read int
	// partial is a channel that failed, or a cap that cut the window.
	partial bool
}

// errNoAccess is a guild whose channel list or roles could not be read, so
// nothing can be told public from private.
var errNoAccess = errors.New("recaps: the channel list or roles could not be read")

// channels is guildID's channels and active threads an ordinary member can
// read, that are not left out, and that have had a message since from.
func (p *Plugin) channels(guildID string, cfg Config, from time.Time) ([]discord.GuildChannel, map[string]string, error) {
	gid, err := snowflake.Parse(guildID)
	if err != nil {
		return nil, nil, err
	}
	chans, err := p.history.GetGuildChannels(gid)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	roles, err := p.history.GetRoles(gid)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	member := core.ID(p.memberRole(guildID))
	var base discord.Permissions
	for _, r := range roles {
		if r.ID == gid || (member != 0 && r.ID == member) {
			base |= r.Permissions
		}
	}
	public := map[snowflake.ID]bool{}
	names := map[string]string{}
	var out []discord.GuildChannel
	for _, ch := range chans {
		if slices.Contains(cfg.ExemptChannelIDs, ch.ID().String()) || !seenBy(ch, gid, member, base) {
			continue
		}
		public[ch.ID()] = true
		if t := ch.Type(); t == discord.ChannelTypeGuildText || t == discord.ChannelTypeGuildNews {
			names[ch.ID().String()] = ch.Name()
			if active(ch, from) {
				out = append(out, ch)
			}
		}
	}
	// A thread is as public as its parent, and a private one never is.
	if threads, err := p.history.GetActiveGuildThreads(gid); err == nil && threads != nil {
		for _, th := range threads.Threads {
			t := th.Type()
			if (t != discord.ChannelTypeGuildPublicThread && t != discord.ChannelTypeGuildNewsThread) ||
				th.ParentID() == nil || !public[*th.ParentID()] || slices.Contains(cfg.ExemptChannelIDs, th.ID().String()) {
				continue
			}
			names[th.ID().String()] = th.Name()
			if active(th, from) {
				out = append(out, th)
			}
		}
	}
	return out, names, nil
}

// seenBy is whether an ordinary member can read ch's history: @everyone's
// permissions and the member role's, then the channel's overwrites for each.
// Unsure is no, because whatever is read here is posted for everyone.
func seenBy(ch discord.GuildChannel, everyone, member snowflake.ID, base discord.Permissions) bool {
	if ch == nil {
		return false
	}
	perms := base
	ows := ch.PermissionOverwrites()
	if ow, ok := ows.Role(everyone); ok {
		perms = perms&^ow.Deny | ow.Allow
	}
	if member != 0 {
		if ow, ok := ows.Role(member); ok {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	const need = discord.PermissionViewChannel | discord.PermissionReadMessageHistory
	return perms&need == need
}

// active is whether ch has had a message since from, which saves a request
// for every quiet channel.
func active(ch discord.GuildChannel, from time.Time) bool {
	mc, ok := ch.(discord.MessageChannel)
	if !ok || mc.LastMessageID() == nil {
		return false
	}
	return !mc.LastMessageID().Time().Before(from)
}

// read is every message since from in the channels a recap may read.
func (p *Plugin) read(ctx context.Context, guildID string, cfg Config, from time.Time) (reading, error) {
	chans, names, err := p.channels(guildID, cfg, from)
	if err != nil {
		return reading{}, err
	}
	ctx, cancel := context.WithTimeout(ctx, readBudget)
	defer cancel()
	r := reading{names: names}
	var mu sync.Mutex
	work := make(chan discord.GuildChannel)
	var wg sync.WaitGroup
	for range readers {
		wg.Go(func() {
			for ch := range work {
				got, full, err := p.readChannel(ctx, ch.ID(), from)
				mu.Lock()
				if err != nil || !full {
					r.partial = true
				}
				if err != nil {
					p.log.Info("recaps: channel not read", "guild", guildID, "channel", ch.ID(), "err", err)
				}
				for _, m := range got {
					if len(r.messages) >= maxMessages {
						r.partial = true
						break
					}
					r.messages = append(r.messages, m)
				}
				mu.Unlock()
			}
		})
	}
	for _, ch := range chans {
		select {
		case work <- ch:
		case <-ctx.Done():
		}
	}
	close(work)
	wg.Wait()
	r.read = len(r.messages)
	if r.read >= maxMessages {
		r.partial = true
	}
	return r, nil
}

// readChannel pages back from now to from, newest first, and reports whether
// it got all the way there.
func (p *Plugin) readChannel(ctx context.Context, channelID snowflake.ID, from time.Time) ([]message, bool, error) {
	var out []message
	var before snowflake.ID
	for len(out) < maxPerChannel {
		page, err := p.page(ctx, channelID, before)
		if err != nil {
			return out, false, err
		}
		for _, m := range page {
			if m.CreatedAt.Before(from) {
				return out, true, nil
			}
			out = append(out, toMessage(m))
		}
		if len(page) < pageSize {
			return out, true, nil
		}
		before = page[len(page)-1].ID
	}
	return out, false, nil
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
		msgs, err := p.history.GetMessages(channelID, 0, before, 0, pageSize)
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
		id: m.ID.String(), channelID: m.ChannelID.String(), authorID: m.Author.ID.String(), author: m.Author.Username,
		at: m.CreatedAt, text: m.Content, attachments: len(m.Attachments) + len(m.StickerItems),
	}
	if m.Author.GlobalName != nil && *m.Author.GlobalName != "" {
		out.author = *m.Author.GlobalName
	}
	for _, r := range m.Reactions {
		out.reactions += r.Count
	}
	if m.MessageReference != nil && m.MessageReference.MessageID != nil && m.Type == discord.MessageTypeReply {
		out.replyTo = m.MessageReference.MessageID.String()
	}
	// What can't be told apart from a person, or isn't one, is never read.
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
