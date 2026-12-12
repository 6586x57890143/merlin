package rolemenus

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// The newcomer picker: a member who joins is pointed at one menu, by DM
// with a link to the card, or, when their DMs are shut, in a channel with a
// button that opens the menu privately. Needs GUILD_MEMBERS for the join.
//
// A raid must not become a ping storm or a DM run on merlin's budget: past
// welcomeBurst joins in welcomeWindow nobody else is nudged until the
// window ends. Channel nudges are batched over welcomeBatch into one post
// that pings only the members it names and tidies itself away.
const (
	welcomeWindow = time.Minute
	welcomeBurst  = 10
	welcomeBatch  = 30 * time.Second
	welcomeLinger = 10 * time.Minute
	openPrefix    = "rolemenus:open:"
)

type welcomeState struct {
	mu      sync.Mutex
	pending map[string][]string // guild -> members waiting for the channel post
	joins   map[string]*bucket  // guild -> joins this window
}

// HandleMemberJoin nudges a new member towards the guild's welcome menu.
func (p *Plugin) HandleMemberJoin(ctx context.Context, guildID, userID string, bot bool) {
	if bot || !p.settings.PluginEnabled(guildID, p.Name()) {
		return
	}
	w, ok, err := p.store.Welcome(ctx, guildID)
	if err != nil || !ok {
		if err != nil {
			p.log.Error("rolemenus: read welcome", "guild", guildID, "err", err)
		}
		return
	}
	m, ok := p.menu(ctx, guildID, w.MenuID)
	if !ok || m.MessageID == "" {
		return
	}
	if !p.admitJoin(guildID) {
		return
	}
	if p.dmWelcome(ctx, m, userID) {
		return
	}
	channel := w.ChannelID
	if channel == "" {
		channel = m.ChannelID
	}
	p.welcome.mu.Lock()
	first := len(p.welcome.pending[guildID]) == 0
	p.welcome.pending[guildID] = append(p.welcome.pending[guildID], userID)
	p.welcome.mu.Unlock()
	if first {
		p.afterFunc(welcomeBatch, func() { p.flushWelcome(context.Background(), m, channel) })
	}
}

// admitJoin counts a join against the guild's window and says whether it
// may still be nudged.
func (p *Plugin) admitJoin(guildID string) bool {
	p.welcome.mu.Lock()
	defer p.welcome.mu.Unlock()
	if p.welcome.joins == nil {
		p.welcome.joins = map[string]*bucket{}
	}
	now := p.now()
	b := p.welcome.joins[guildID]
	if b == nil || now.Sub(b.start) >= welcomeWindow {
		b = &bucket{start: now}
		p.welcome.joins[guildID] = b
	}
	b.n++
	if b.n == welcomeBurst+1 {
		p.log.Warn("rolemenus: join burst, newcomer nudges paused", "guild", guildID)
	}
	return b.n <= welcomeBurst
}

// dmWelcome sends the newcomer a line and a link to the card. False when
// their DMs are shut (or anything else failed), for the channel fallback.
func (p *Plugin) dmWelcome(ctx context.Context, m Menu, userID string) bool {
	ops := p.ops(m.GuildID)
	dm, err := ops.CreateDMChannel(core.ID(userID))
	if err != nil {
		return false
	}
	link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", m.GuildID, m.ChannelID, m.MessageID)
	msg := discord.MessageCreate{
		Content: p.welcomeLine(ctx, m),
		Components: []discord.LayoutComponent{discord.NewActionRow(
			discord.NewLinkButton(clip(m.Title, maxLabelLen), link),
		)},
	}
	if _, err := ops.CreateMessage(dm.ID(), msg); err != nil {
		return false
	}
	return true
}

func (p *Plugin) welcomeLine(ctx context.Context, m Menu) string {
	return p.voice.Line(ctx, m.GuildID, voice.KeyRoleMenuWelcome, map[string]string{"menu": m.Title})
}

// flushWelcome posts one nudge for everyone waiting, pinging only them,
// and deletes it after welcomeLinger.
func (p *Plugin) flushWelcome(ctx context.Context, m Menu, channelID string) {
	p.welcome.mu.Lock()
	users := p.welcome.pending[m.GuildID]
	delete(p.welcome.pending, m.GuildID)
	p.welcome.mu.Unlock()
	if len(users) == 0 || channelID == "" {
		return
	}
	ids := make([]snowflake.ID, 0, len(users))
	for _, u := range users {
		ids = append(ids, core.ID(u))
	}
	msg := discord.MessageCreate{
		Content: core.MentionUsers(users) + " " + p.welcomeLine(ctx, m),
		Components: []discord.LayoutComponent{discord.NewActionRow(
			discord.NewPrimaryButton(clip(m.Title, maxLabelLen), openPrefix+strconv.FormatInt(m.ID, 10)),
		)},
	}
	ops := p.ops(m.GuildID)
	sent, err := ops.CreateMessageMentioning(core.ID(channelID), msg, ids)
	if err != nil {
		p.log.Info("rolemenus: welcome post", "guild", m.GuildID, "channel", channelID, "err", err)
		return
	}
	p.afterFunc(welcomeLinger, func() {
		if err := ops.DeleteMessage(core.ID(channelID), sent.ID); err != nil && !core.IsUnknownResource(err) {
			p.log.Info("rolemenus: tidy welcome post", "guild", m.GuildID, "err", err)
		}
	})
}

// handleOpen is the welcome post's button: the menu, privately.
func (p *Plugin) handleOpen(ctx context.Context, ix *core.Ix, customID string) {
	id, err := strconv.ParseInt(strings.TrimPrefix(customID, openPrefix), 10, 64)
	m, ok := p.menu(ctx, ix.GuildID, id)
	if err != nil || !ok {
		ix.Tell("✗ This menu is gone. An admin may have deleted it.")
		return
	}
	if err := ix.RespondComponents([]discord.LayoutComponent{card(m, "")}); err != nil {
		p.log.Error("rolemenus: open menu", "err", err)
	}
}

// setWelcome points newcomers at menu id (0 turns it off), nudging in
// channelID when DMs are shut ("" = the menu's own channel).
func (p *Plugin) setWelcome(ctx context.Context, ix *core.Ix, id int64, channelID string) string {
	if id == 0 {
		if err := p.store.SetWelcome(ctx, ix.GuildID, Welcome{}); err != nil {
			return "✗ " + err.Error()
		}
		p.auditConfig(ctx, ix, "rolemenus.configured", "welcome=off")
		return "✓ Newcomers are no longer pointed at a menu."
	}
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if err := p.store.SetWelcome(ctx, ix.GuildID, Welcome{MenuID: id, ChannelID: channelID}); err != nil {
		return "✗ " + err.Error()
	}
	p.auditConfig(ctx, ix, "rolemenus.configured", fmt.Sprintf("welcome=%s channel=%s", quote(m.Name), core.MentionChannel(channelID)))
	note := "✓ Newcomers are pointed at " + m.Name + "."
	if m.MessageID == "" {
		note += " Post it first: an unposted menu has nothing to link to."
	}
	return note
}
