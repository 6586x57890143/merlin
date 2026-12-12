package rolemenus

import (
	"context"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
)

// Moderation on a person stays a command (CLAUDE.md, settings panels):
// /rolemenus move puts a member on an option, /rolemenus clear takes every
// role a menu gave them. Both go through apply with the moderator as
// actor, which skips the member's throttle, requirements and cooldown and
// nothing else: a jailed member is still left alone, a lever still refused.
const actionMove = "rolemenus.move"

var moveSpec = core.PermSpec{Tier: core.TierMod, Action: actionMove}

func modOptions() []discord.ApplicationCommandOption {
	user := discord.ApplicationCommandOptionUser{Name: "user", Description: "Who to move", Required: true}
	menu := discord.ApplicationCommandOptionString{Name: "menu", Description: "The role menu", Required: true, Autocomplete: true}
	return []discord.ApplicationCommandOption{
		discord.ApplicationCommandOptionSubCommand{Name: "move", Description: "Put a member on a menu's option, skipping the cooldown", Options: []discord.ApplicationCommandOption{
			user, menu,
			discord.ApplicationCommandOptionString{Name: "option", Description: "The option to give them", Required: true, Autocomplete: true},
		}},
		discord.ApplicationCommandOptionSubCommand{Name: "clear", Description: "Take every role a menu gave a member", Options: []discord.ApplicationCommandOption{user, menu}},
	}
}

func (p *Plugin) registerMod() {
	p.commands.HandleIx("rolemenus", "move", moveSpec, p.handleMove)
	p.commands.HandleIx("rolemenus", "clear", moveSpec, p.handleClear)
	p.commands.AutocompleteIx("rolemenus", "move", p.autocomplete)
	p.commands.AutocompleteIx("rolemenus", "clear", p.autocomplete)
}

func (p *Plugin) handleMove(ctx context.Context, ix *core.Ix) {
	p.modPick(ctx, ix, howAdd)
}

func (p *Plugin) handleClear(ctx context.Context, ix *core.Ix) {
	p.modPick(ctx, ix, howRemove)
}

func (p *Plugin) modPick(ctx context.Context, ix *core.Ix, h how) {
	args := ix.Args()
	userID := args["user"].String()
	m, ok := p.menuByName(ctx, ix.GuildID, args["menu"].String())
	if !ok {
		ix.Tell("✗ There is no menu by that name. `/rolemenus settings` lists them.")
		return
	}
	var keys []string
	if h == howAdd {
		o, ok := m.optionByName(args["option"].String())
		if !ok {
			ix.Tell("✗ " + m.Name + " has no option by that name.")
			return
		}
		keys = []string{o.Key}
	} else {
		for _, o := range m.Options {
			keys = append(keys, o.Key)
		}
	}
	mem, err := p.ops(ix.GuildID).GetMember(core.ID(ix.GuildID), core.ID(userID))
	if err != nil {
		ix.Tell("✗ " + core.MentionUser(userID) + " isn't in the server.")
		return
	}
	if mem.User.Bot {
		ix.Tell("✗ Bots don't pick roles.")
		return
	}
	out := p.apply(ctx, pick{guildID: ix.GuildID, userID: userID, roles: core.IDStrings(mem.RoleIDs), menu: m, keys: keys, how: h, actor: ix.UserID})
	_ = ix.RespondText(core.MentionUser(userID) + ": " + p.answer(ctx, ix.GuildID, out))
}

// menuByName finds a menu by its name, or by its ID as autocomplete sends it.
func (p *Plugin) menuByName(ctx context.Context, guildID, name string) (Menu, bool) {
	if id, err := strconv.ParseInt(name, 10, 64); err == nil {
		return p.menu(ctx, guildID, id)
	}
	for _, m := range p.guildMenus(ctx, guildID) {
		if strings.EqualFold(m.Name, name) {
			return m, true
		}
	}
	return Menu{}, false
}

// optionByName finds an option by key (what autocomplete sends) or label.
func (s Spec) optionByName(name string) (Option, bool) {
	if o, ok := s.Option(name); ok {
		return o, true
	}
	for _, o := range s.Options {
		if strings.EqualFold(o.Label, name) {
			return o, true
		}
	}
	return Option{}, false
}

// guildMenus is guildID's menus, from memory.
func (p *Plugin) guildMenus(ctx context.Context, guildID string) []Menu {
	p.mu.RLock()
	_, loaded := p.menus[guildID]
	p.mu.RUnlock()
	if !loaded {
		if err := p.reload(ctx, guildID); err != nil {
			return nil
		}
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	out := make([]Menu, 0, len(p.menus[guildID]))
	for _, m := range p.menus[guildID] {
		out = append(out, m)
	}
	return out
}

// autocomplete offers menus by name and, once a menu is chosen, its options.
func (p *Plugin) autocomplete(ctx context.Context, ix *core.Ix, focused, value string) []discord.AutocompleteChoice {
	var out []discord.AutocompleteChoice
	value = strings.ToLower(value)
	switch focused {
	case "menu":
		for _, m := range p.guildMenus(ctx, ix.GuildID) {
			if strings.Contains(m.Name, value) && len(out) < 25 {
				out = append(out, discord.AutocompleteChoiceString{Name: m.Name, Value: strconv.FormatInt(m.ID, 10)})
			}
		}
	case "option":
		var chosen string
		if a, ok := ix.I.(discord.AutocompleteInteraction); ok {
			chosen = a.Data.String("menu")
		}
		m, ok := p.menuByName(ctx, ix.GuildID, chosen)
		if !ok {
			return nil
		}
		for _, o := range m.Options {
			if strings.Contains(strings.ToLower(o.Label), value) && len(out) < 25 {
				out = append(out, discord.AutocompleteChoiceString{Name: trimLabel(o.Label), Value: o.Key})
			}
		}
	}
	return out
}
