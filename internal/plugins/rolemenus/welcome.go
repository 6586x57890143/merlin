package rolemenus

import (
	"context"
	"fmt"
	"slices"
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
	// welcomeLinger is how long a channel nudge stays: long enough that a
	// member checking their pings later still finds it.
	welcomeLinger = time.Hour
	// maxScreening bounds the members remembered as still in membership
	// screening, waiting for their nudge.
	maxScreening = 5000
	openPrefix   = "rolemenus:open:"
)

type welcomeState struct {
	mu sync.Mutex
	// ponytail: in memory, so a restart inside welcomeBatch drops that
	// batch (they still have the card); persist it if that ever matters.
	pending map[string][]string // guild -> members waiting for the channel post
	joins   guildBuckets        // joins per guild this window
	// screening is guild:user for members who joined still in membership
	// screening: nudged on the update that shows them through. Kept here
	// because the gateway caches no members to compare an update with.
	screening map[string]bool
}

// HandleMemberJoin nudges a new member towards the guild's welcome menu,
// or remembers them until they are through membership screening.
func (p *Plugin) HandleMemberJoin(ctx context.Context, guildID, userID string, roles []string, bot, pending bool) {
	if bot || !p.settings.PluginEnabled(guildID, p.Name()) {
		return
	}
	if pending {
		p.welcome.mu.Lock()
		if p.welcome.screening == nil {
			p.welcome.screening = map[string]bool{}
		}
		if len(p.welcome.screening) < maxScreening {
			p.welcome.screening[guildID+":"+userID] = true
		}
		p.welcome.mu.Unlock()
		return
	}
	p.nudge(ctx, guildID, userID, roles)
}

// passedScreening nudges a member remembered at join as still screening,
// once an update shows them through.
func (p *Plugin) passedScreening(ctx context.Context, guildID, userID string, roles []string) {
	key := guildID + ":" + userID
	p.welcome.mu.Lock()
	waiting := p.welcome.screening[key]
	delete(p.welcome.screening, key)
	p.welcome.mu.Unlock()
	if waiting {
		p.nudge(ctx, guildID, userID, roles)
	}
}

// nudge points a member at the welcome menu, unless they already belong:
// a rejoiner with a record, or somebody already holding an option.
func (p *Plugin) nudge(ctx context.Context, guildID, userID string, roles []string) {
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
	if slices.ContainsFunc(m.Options, func(o Option) bool { return holdsAll(roles, o.RoleIDs) }) {
		return
	}
	if rec, ok, err := p.store.Pick(ctx, m.ID, userID); err != nil || (ok && rec.OptionKey != "") {
		return
	}
	// A raid is not a DM run on merlin's budget: past welcomeBurst joins
	// a window nobody else is nudged until it ends.
	if !p.admit(&p.welcome.joins, guildID, welcomeBurst, welcomeWindow) {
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

// dmWelcome sends the newcomer a line and a link to the card. False when
// their DMs are shut (or anything else failed), for the channel fallback.
func (p *Plugin) dmWelcome(ctx context.Context, m Menu, userID string) bool {
	ops := p.ops(m.GuildID)
	dm, err := ops.CreateDMChannel(core.ID(userID))
	if err != nil {
		return false
	}
	msg := discord.MessageCreate{
		Content:    p.welcomeLine(ctx, m),
		Components: []discord.LayoutComponent{discord.NewActionRow(cardLink(m))},
	}
	if _, err := ops.SendWelcomeDM(dm.ID(), msg); err != nil {
		return false
	}
	return true
}

// cardLink is a button to m's posted card.
func cardLink(m Menu) discord.ButtonComponent {
	link := fmt.Sprintf("https://discord.com/channels/%s/%s/%s", m.GuildID, m.ChannelID, m.MessageID)
	return discord.NewLinkButton(clip(m.Title, maxLabelLen), link)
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
	// The button opens the menu privately; a reaction menu's private copy
	// has nothing to react on, so that one links to the card instead.
	button := discord.ButtonComponent(discord.NewPrimaryButton(clip(m.Title, maxLabelLen), openPrefix+strconv.FormatInt(m.ID, 10)))
	if m.Style == StyleReactions {
		button = cardLink(m)
	}
	msg := discord.MessageCreate{
		Content:    core.MentionUsers(users) + " " + p.welcomeLine(ctx, m),
		Components: []discord.LayoutComponent{discord.NewActionRow(button)},
	}
	ops := p.ops(m.GuildID)
	sent, err := ops.CreateMessageMentioning(core.ID(channelID), msg, ids)
	if core.IsUnknownResource(err) && channelID != m.ChannelID {
		// The nudge channel was deleted: forget it, and nudge beside the
		// card instead from now on.
		p.log.Info("rolemenus: welcome channel gone", "guild", m.GuildID, "channel", channelID)
		if serr := p.store.SetWelcome(ctx, m.GuildID, Welcome{MenuID: m.ID}); serr != nil {
			p.log.Error("rolemenus: forget welcome channel", "guild", m.GuildID, "err", serr)
		}
		channelID = m.ChannelID
		sent, err = ops.CreateMessageMentioning(core.ID(channelID), msg, ids)
	}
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
