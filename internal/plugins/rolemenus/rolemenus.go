// Package rolemenus lets members pick their own roles from cards merlin
// posts: buttons, a dropdown or classic emoji reactions. An admin builds a
// menu on /rolemenus settings (title, text, colour, an optional banner,
// options that each hand out a bundle of roles) and posts it in a channel.
//
// A menu has a mode. toggle adds what a member lacks and takes back what
// they hold; add_only never takes back; one keeps a member to one option,
// swapping on every pick, with a switch cooldown: the Melting Pot's
// factions (spec.MD section 7). Menus and options can require roles
// (prerequisites), and a menu can lead to the next (a chain).
//
// Every pick is re-checked when it happens, not when the menu was built:
// the role must still be one merlin can manage that carries no moderation
// or management permission (core.Permissions.PickableRole), and a member
// whose roles are on hold (jail, vacation, zip) changes nothing. The roles
// plugin answers that last question through Sentences, wired in main.go,
// so neither package imports the other.
package rolemenus

import (
	"context"
	"hash/maphash"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// Ops is what the plugin does as merlin. discordguard's GuildOps satisfies
// it, so a paused or dry-run guild changes nothing.
type Ops interface {
	AddPickedRole(guildID, userID, roleID snowflake.ID) error
	RemovePickedRole(guildID, userID, roleID snowflake.ID) error
	CreateMessage(channelID snowflake.ID, m discord.MessageCreate) (*discord.Message, error)
	UpdateMessage(channelID, messageID snowflake.ID, u discord.MessageUpdate) (*discord.Message, error)
	DeleteMessage(channelID, messageID snowflake.ID) error
	AddReaction(channelID, messageID snowflake.ID, emoji string) error
	RemoveUserReaction(channelID, messageID snowflake.ID, emoji string, userID snowflake.ID) error
	GetMember(guildID, userID snowflake.ID) (*discord.Member, error)
	GetMembers(guildID snowflake.ID, limit int, after snowflake.ID) ([]discord.Member, error)
	CreateDMChannel(userID snowflake.ID) (*discord.DMChannel, error)
	SendWelcomeDM(channelID snowflake.ID, m discord.MessageCreate) (*discord.Message, error)
	CreateMessageMentioning(channelID snowflake.ID, m discord.MessageCreate, users []snowflake.ID) (*discord.Message, error)
}

// Sentences is the roles plugin's answer to "are this member's roles on
// hold?": jailed, on vacation or zipped. A role menu must not hand roles to
// somebody whose roles a release is going to put back.
type Sentences interface {
	Restricted(ctx context.Context, guildID, userID string) (bool, error)
}

// Settings is the slice of guild settings the reaction path reads; the
// router checks the same for clicks.
type Settings interface {
	PluginEnabled(guildID, plugin string) bool
}

// Per-member throttle: no member changes roles more than pickBurst times
// in pickWindow. Clicking a button is cheap for them and a REST call for
// merlin, and the guild's budget is shared by everybody in it.
const (
	pickBurst  = 12
	pickWindow = time.Minute
)

// Plugin implements core.Plugin.
type Plugin struct {
	store     Store
	ops       func(guildID string) Ops
	settings  Settings
	sentences Sentences
	voice     voice.Source
	audit     core.AuditWriter
	commands  *core.CommandRouter
	log       *slog.Logger
	botID     snowflake.ID
	now       func() time.Time
	// pickable is core.Permissions.PickableRole, a field so tests can say
	// which roles are fine without a gateway cache.
	pickable func(guildID, roleID string) error
	// authorize is core.Permissions.AuthorizeMember for the reaction path,
	// which the router never sees. nil allows (tests without a cache).
	authorize func(guildID string, m discord.Member, spec core.PermSpec) error
	// seeded is, per menu, the message and emoji last seeded in full, so a
	// redraw that changes no emoji adds no reactions.
	seeded map[int64]string
	// roleExists is core.Permissions.RoleExists, for the same reason.
	roleExists func(guildID, roleID string) bool
	// afterFunc is time.AfterFunc, injectable: the newcomer nudge batches
	// joins and tidies its post away on timers.
	afterFunc func(d time.Duration, f func()) *time.Timer
	welcome   welcomeState
	// canModerate is core.Permissions.CanModerate, for /rolemenus move and
	// clear. nil allows (tests without a cache).
	canModerate func(guildID string, actor *core.Actor, targetUserID string, targetRoleIDs []string) error
	busy        sync.Map // bulk job key -> running
	enforcing   sync.Map // guild:user -> a requirement check is scheduled
	strips      guildBuckets
	// fetch reads a banner upload from Discord's CDN, bounded.
	fetch func(ctx context.Context, url string) ([]byte, error)

	mu        sync.RWMutex
	menus     map[string]map[int64]Menu // guild -> id -> menu
	byMessage map[snowflake.ID]int64    // posted card -> menu, for reactions

	// locks serializes one member's picks, so two fast clicks on a one-of
	// menu can never leave both roles. Striped rather than per member, so
	// it never grows.
	locks [64]sync.Mutex
	hash  maphash.Seed

	throttleMu sync.Mutex
	throttle   map[string]*bucket
}

type bucket struct {
	start time.Time
	n     int
}

// New makes the plugin. sentences may be nil (nothing is ever on hold).
func New(store Store, ops func(guildID string) Ops, settings Settings, sentences Sentences, speaker voice.Source) *Plugin {
	return &Plugin{
		store: store, ops: ops, settings: settings, sentences: sentences, voice: speaker,
		now:       func() time.Time { return time.Now().UTC() },
		fetch:     fetchURL,
		menus:     map[string]map[int64]Menu{},
		byMessage: map[snowflake.ID]int64{},
		hash:      maphash.MakeSeed(),
		throttle:  map[string]*bucket{},
		seeded:    map[int64]string{},
		afterFunc: time.AfterFunc,
		welcome:   welcomeState{pending: map[string][]string{}},
	}
}

func (p *Plugin) Name() string { return "rolemenus" }

func (p *Plugin) Init(deps core.Deps) error {
	p.audit = deps.Audit
	p.log = deps.Logger
	p.commands = deps.Commands
	p.botID = deps.BotID
	if p.pickable == nil && deps.Perms != nil {
		p.pickable = deps.Perms.PickableRole
	}
	if p.authorize == nil && deps.Perms != nil {
		p.authorize = deps.Perms.AuthorizeMember
	}
	if p.canModerate == nil && deps.Perms != nil {
		p.canModerate = deps.Perms.CanModerate
	}
	if p.roleExists == nil && deps.Perms != nil {
		p.roleExists = deps.Perms.RoleExists
	}
	p.registerCommands()
	return nil
}

func (p *Plugin) Start(context.Context) error    { return nil }
func (p *Plugin) Shutdown(context.Context) error { return nil }

// SyncGuild loads guildID's menus, from GuildCreate. A failure leaves the
// guild unloaded, and the first click loads it instead.
func (p *Plugin) SyncGuild(ctx context.Context, guildID string) {
	if err := p.reload(ctx, guildID); err != nil {
		p.log.Error("rolemenus: load menus", "guild", guildID, "err", err)
	}
}

// ForgetGuild drops guildID's menus from memory after merlin leaves it.
// The rows stay, for a re-invite.
func (p *Plugin) ForgetGuild(guildID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.menus[guildID] {
		delete(p.byMessage, core.ID(m.MessageID))
	}
	delete(p.menus, guildID)
	p.welcome.mu.Lock()
	delete(p.welcome.pending, guildID)
	p.welcome.mu.Unlock()
}

// reload replaces guildID's cached menus with what is stored.
func (p *Plugin) reload(ctx context.Context, guildID string) error {
	list, err := p.store.Menus(ctx, guildID)
	if err != nil {
		return err
	}
	byID := make(map[int64]Menu, len(list))
	for _, m := range list {
		byID[m.ID] = m
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.menus[guildID] {
		delete(p.byMessage, core.ID(m.MessageID))
	}
	p.menus[guildID] = byID
	for _, m := range list {
		if m.MessageID != "" {
			p.byMessage[core.ID(m.MessageID)] = m.ID
		}
	}
	return nil
}

// menu is the menu id in guildID, from the cache, loading the guild once
// if it was never loaded. A menu of another guild is not found: a CustomID
// is only as trustworthy as whoever crafted it.
func (p *Plugin) menu(ctx context.Context, guildID string, id int64) (Menu, bool) {
	p.mu.RLock()
	g, loaded := p.menus[guildID]
	m, ok := g[id]
	p.mu.RUnlock()
	if ok || loaded {
		return m, ok
	}
	if err := p.reload(ctx, guildID); err != nil {
		p.log.Error("rolemenus: load menus", "guild", guildID, "err", err)
		return Menu{}, false
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	m, ok = p.menus[guildID][id]
	return m, ok
}

// lockMember serializes one member's picks; call the result to unlock.
func (p *Plugin) lockMember(guildID, userID string) func() {
	l := &p.locks[maphash.String(p.hash, guildID+":"+userID)%uint64(len(p.locks))]
	l.Lock()
	return l.Unlock
}

// allow is whether userID may change roles again now, counting this one.
func (p *Plugin) allow(guildID, userID string) bool {
	now := p.now()
	key := guildID + ":" + userID
	p.throttleMu.Lock()
	defer p.throttleMu.Unlock()
	if len(p.throttle) > 10000 {
		for k, b := range p.throttle {
			if now.Sub(b.start) > pickWindow {
				delete(p.throttle, k)
			}
		}
	}
	b := p.throttle[key]
	if b == nil || now.Sub(b.start) > pickWindow {
		p.throttle[key] = &bucket{start: now, n: 1}
		return true
	}
	if b.n >= pickBurst {
		return false
	}
	b.n++
	return true
}

// Perms is what menus need merlin to hold: Manage Roles to hand roles out,
// and for a reaction menu Add Reactions and Read Message History to seed
// it, and Manage Messages to take a refused or swapped reaction back.
func (p *Plugin) Perms(guildID string) discord.Permissions {
	p.mu.RLock()
	defer p.mu.RUnlock()
	menus := p.menus[guildID]
	if len(menus) == 0 {
		return 0
	}
	perms := discord.PermissionManageRoles | discord.PermissionSendMessages | discord.PermissionViewChannel | discord.PermissionAttachFiles
	for _, m := range menus {
		if m.Style == StyleReactions {
			perms |= discord.PermissionAddReactions | discord.PermissionReadMessageHistory | discord.PermissionManageMessages
		}
	}
	return perms
}

// Help is the plugin's page in /help.
func (p *Plugin) Help() core.Help {
	return core.Help{
		Title: "Role menus",
		Line:  "cards you pick your own roles from",
		About: "admins build menus on `/rolemenus settings` and post them in a channel: buttons, a dropdown, or emoji to react with. " +
			"pick an option to get its roles. on most menus picking it again takes them off; some only hand roles out, " +
			"and some keep you to one choice, like a faction, swapping your old pick for the new one and sometimes asking you to wait before switching again. " +
			"some options need another role first. i never hand out a role that can moderate or manage anything, " +
			"and while your roles are on hold (jail, vacation, the zip bag) menus can't change them. " +
			"on menus set that way, if you lose the role an option needed, the roles that hung on it go too. " +
			"a server can point newcomers at one menu: i send a DM, or a short nudge in a channel if your DMs are shut. " +
			"mods can move someone with `/rolemenus move` or take a menu's roles off them with `/rolemenus clear`.",
	}
}
