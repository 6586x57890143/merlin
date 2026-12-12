package rolemenus

import (
	"context"
	"slices"
	"strings"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// actionPick is picking from a card. Public, with an action so a guild can
// still deny a role the whole feature (/config permissions).
const actionPick = "rolemenus.pick"

var pickSpec = core.PermSpec{Tier: core.TierPublic, Action: actionPick}

// handlePick answers a button or a dropdown on a card, posted or a private
// copy, privately: what changed, and the next menu if this one leads on.
func (p *Plugin) handlePick(ctx context.Context, ix *core.Ix, customID string) {
	id, rest, ok := parsePick(customID)
	m, found := p.menu(ctx, ix.GuildID, id)
	member := ix.Member()
	if !ok || !found || member == nil {
		ix.Tell("✗ This menu is gone. An admin may have deleted it.")
		return
	}
	keys, h := []string{rest}, howToggle
	switch {
	case rest == clearKey:
		// "Remove mine": a dropdown cannot be picked twice in a row (the
		// client shows the last pick and sends nothing for it again), so
		// taking a role back off has its own button.
		keys, h = nil, howRemove
		for _, o := range m.Options {
			keys = append(keys, o.Key)
		}
	case strings.HasPrefix(rest, "s") && m.Style == StyleDropdown:
		keys = ix.Values()
	}
	o := p.apply(ctx, pick{guildID: ix.GuildID, userID: ix.UserID, roles: core.IDStrings(member.RoleIDs), menu: m, keys: keys, how: h})
	text := p.answer(ctx, ix.GuildID, o)
	if o.refused() || m.Next == 0 {
		_ = ix.RespondText(text)
		return
	}
	next, ok := p.menu(ctx, ix.GuildID, m.Next)
	// A reaction menu's private copy has nothing to react on.
	if !ok || next.ID == m.ID || next.Style == StyleReactions {
		_ = ix.RespondText(text)
		return
	}
	// The next menu comes as a private copy under the answer: a chain
	// walks a member through without a channel for every step.
	comps := []discord.LayoutComponent{discord.TextDisplayComponent{Content: text}, card(next, "")}
	if err := ix.RespondComponents(comps); err != nil {
		p.log.Error("rolemenus: answer pick", "err", err)
	}
}

// HandleReactionAdd is a member reacting on a posted card.
func (p *Plugin) HandleReactionAdd(ctx context.Context, guildID, channelID, messageID, userID snowflake.ID, emoji discord.PartialEmoji, member *discord.Member) {
	p.react(ctx, guildID, channelID, messageID, userID, emoji, member, howAdd)
}

// HandleReactionRemove is a member taking their reaction back.
func (p *Plugin) HandleReactionRemove(ctx context.Context, guildID, channelID, messageID, userID snowflake.ID, emoji discord.PartialEmoji) {
	p.react(ctx, guildID, channelID, messageID, userID, emoji, nil, howRemove)
}

// react is the reaction path: one map read decides whether the message is
// a card at all, so every other reaction in the server costs nothing more.
func (p *Plugin) react(ctx context.Context, guildID, channelID, messageID, userID snowflake.ID, emoji discord.PartialEmoji, member *discord.Member, h how) {
	p.mu.RLock()
	menuID, ok := p.byMessage[messageID]
	p.mu.RUnlock()
	if !ok || userID == p.botID {
		return
	}
	g := guildID.String()
	m, ok := p.menu(ctx, g, menuID)
	if !ok || m.Style != StyleReactions || m.MessageID != messageID.String() || !p.settings.PluginEnabled(g, p.Name()) {
		return
	}
	key := eventReactionKey(emoji)
	o, ok := m.optionByReaction(key)
	if !ok {
		return
	}
	if member == nil || member.User.Bot {
		got, err := p.ops(g).GetMember(guildID, userID)
		if err != nil {
			// Gone from the server, or Discord would not say: nothing to do.
			return
		}
		member = got
	}
	if member.User.Bot {
		return
	}
	ops := p.ops(g)
	unreact := func(emoji string) {
		if err := ops.RemoveUserReaction(channelID, messageID, emoji, userID); err != nil && !core.IsUnknownResource(err) {
			p.log.Info("rolemenus: take back reaction", "menu", m.ID, "err", err)
		}
	}
	// The deny list the router applies to clicks, applied by hand.
	if p.authorize != nil {
		if err := p.authorize(g, *member, pickSpec); err != nil {
			if h == howAdd {
				unreact(reactionKey(o.Emoji))
			}
			return
		}
	}
	out := p.apply(ctx, pick{guildID: g, userID: userID.String(), roles: core.IDStrings(member.RoleIDs), menu: m, keys: []string{o.Key}, how: h})
	switch {
	case h == howAdd && (out.refused() || (out.err != nil && len(out.added) == 0)):
		// The reaction says the member holds it; they don't, so it goes.
		// Not after a partial pick: the removal event would come back as
		// the member un-picking what did land.
		unreact(reactionKey(o.Emoji))
	case h == howAdd && out.err == nil:
		// A one-of swap: the reactions for what was taken out go too
		// (not when a removal failed: those roles are still held).
		for _, left := range out.left {
			if left.Key != o.Key {
				unreact(reactionKey(left.Emoji))
			}
		}
	}
	if out.refused() && out.key != voice.KeyRoleMenuUnchanged {
		p.log.Info("rolemenus: reaction pick refused", "guild", g, "menu", m.ID, "user", userID, "why", string(out.key))
	}
}

// forgetRole is a role deleted in Discord: options that handed it out lose
// it (and go entirely if it was all they gave), requirements drop it.
func pruneRole(s Spec, roleID string) (Spec, bool) {
	changed := false
	if i := slices.Index(s.Requires, roleID); i >= 0 {
		s.Requires = slices.Delete(slices.Clone(s.Requires), i, i+1)
		changed = true
	}
	opts := make([]Option, 0, len(s.Options))
	for _, o := range s.Options {
		if i := slices.Index(o.RoleIDs, roleID); i >= 0 {
			o.RoleIDs = slices.Delete(slices.Clone(o.RoleIDs), i, i+1)
			changed = true
		}
		if o.Requires == roleID {
			o.Requires = ""
			changed = true
		}
		if len(o.RoleIDs) > 0 {
			opts = append(opts, o)
		}
	}
	s.Options = opts
	return s, changed
}

// HandleRoleDeleted takes a deleted role off every menu in guildID and
// redraws their cards, so no button is left handing out nothing.
func (p *Plugin) HandleRoleDeleted(ctx context.Context, guildID, roleID string) {
	menus, err := p.store.Menus(ctx, guildID)
	if err != nil {
		p.log.Error("rolemenus: role deleted: read menus", "guild", guildID, "err", err)
		return
	}
	for _, m := range menus {
		spec, changed := pruneRole(m.Spec, roleID)
		if !changed {
			continue
		}
		m.Spec = spec
		saved, err := p.store.SaveMenu(ctx, m)
		if err != nil {
			p.log.Error("rolemenus: role deleted: save", "menu", m.ID, "err", err)
			continue
		}
		if err := p.audit.Record(ctx, guildID, core.ActorSystem, "rolemenus.role_pruned", "", "menu="+quote(m.Name)+" role="+roleID); err != nil {
			p.log.Error("rolemenus: audit", "guild", guildID, "err", err)
		}
		if err := p.redraw(ctx, saved); err != nil {
			p.log.Info("rolemenus: role deleted: redraw", "menu", m.ID, "err", err)
		}
	}
	if err := p.reload(ctx, guildID); err != nil {
		p.log.Error("rolemenus: reload", "guild", guildID, "err", err)
	}
}
