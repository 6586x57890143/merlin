package core

import (
	"errors"
	"fmt"
	"slices"

	"github.com/disgoorg/disgo/cache"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// PermTier is how restrictive a command/subcommand is. The zero value,
// tierUnset, is deliberately invalid. Every leaf command registered with
// CommandRouter must declare an explicit tier, so a plugin author forgetting
// to set one fails loudly at startup instead of silently defaulting to the
// most permissive tier (spec.MD Design Principle 2, "fail safe not fail
// silent").
type PermTier int

const (
	tierUnset PermTier = iota
	// TierPublic requires no authorization at all, e.g. /ping.
	TierPublic
	// TierMod requires the invoker to hold one of the guild's configured mod
	// roles, be a configured admin (admins satisfy every mod-tier check), or
	// be individually whitelisted for this command's Action.
	TierMod
	// TierAdmin requires the invoker to be a configured admin, the
	// bootstrap admin, or hold Discord's own Administrator permission in
	// the guild (see Authorize), or be individually whitelisted for this
	// command's Action. Mutating the admin list or granting a whitelist
	// entry must always be TierAdmin, never TierMod, or a mod could
	// grant themselves admin.
	TierAdmin
)

// IsSet reports whether t is an explicit tier, as opposed to the zero value
// (tierUnset) meaning "no per-guild override configured for this action",
// used by ActionPolicy.RequiredTier consumers instead of comparing against
// the unexported tierUnset directly.
func (t PermTier) IsSet() bool { return t != tierUnset }

// String renders t for user-facing text (e.g. /config permissions list,
// /config permissions set-tier's confirmation message).
func (t PermTier) String() string {
	switch t {
	case TierAdmin:
		return "Admins only"
	case TierMod:
		return "Admins + Mods"
	case TierPublic:
		return "Public"
	default:
		return "default"
	}
}

// PermSpec is what a registered command/subcommand requires. Action namespaces
// the per-command whitelist independently of Tier, e.g. "rotation.configure",
// "admin.run_now", so a specific role/user can be granted just that one
// action without becoming a full mod or admin. Action also doubles as the
// key a guild can use to override the effective tier and grant/deny specific
// people, via ActionPolicy below. A command with no Action can't be
// customized per guild at all, only ever governed by its compiled-in Tier.
type PermSpec struct {
	Tier   PermTier
	Action string
}

// ActionPolicy is a guild's customization of one Action, layered on top of
// the command's compiled-in PermSpec (see Authorize). RequiredTier ==
// tierUnset means "no override, use the command's own PermSpec.Tier". A
// guild only ever explicitly sets this to TierMod or TierAdmin, never back
// to tierUnset except via an explicit "clear" mutation. Deny always wins
// over Allow (and over tier/Administrator-bit) for the same person/role,
// except for the bootstrap admin, which nothing can deny (see Authorize).
type ActionPolicy struct {
	// Unknown means the guild's settings cannot be read, so no deny entry,
	// tier override or grant can be trusted to be absent. Only the bootstrap
	// identity passes.
	Unknown      bool
	RequiredTier PermTier
	AllowRoleIDs []string
	AllowUserIDs []string
	DenyRoleIDs  []string
	DenyUserIDs  []string
}

// GuildAuthData is the narrow, in-memory view of a guild's authorization
// settings that Permissions needs. Implemented by internal/settings.Store,
// referenced here only as an interface so this package (which
// internal/settings must import for the EventBus/EventConfigChanged it
// publishes on writes) never imports internal/settings back.
type GuildAuthData interface {
	// ModRoleIDs returns the guild's configured mod role IDs. Empty (not an
	// error) for a guild with no settings configured yet.
	ModRoleIDs(guildID string) []string
	// AdminUserIDs returns the guild's configured admin user IDs, beyond the
	// bootstrap admin.
	AdminUserIDs(guildID string) []string
	// ActionPolicy returns guildID's customization of action (tier override,
	// allow-list, deny-list), or the zero value (tierUnset, no lists) if the
	// guild hasn't customized this action at all.
	ActionPolicy(guildID, action string) ActionPolicy
}

// PluginGate answers whether a whole plugin is enabled in a guild: a
// coarser, precondition check made once per dispatch by CommandRouter,
// before Authorize (or any per-action policy) ever runs. Deliberately its
// own interface, not folded into GuildAuthData/Permissions: "is this plugin
// even active here" isn't a per-user authorization question. Implemented by
// internal/settings.Store like everything else in this file.
type PluginGate interface {
	PluginEnabled(guildID, pluginName string) bool
}

// Permissions implements spec.MD §4a's tiered authorization: every
// privileged command/subcommand's registered PermSpec is checked centrally
// by CommandRouter before its handler ever runs, so there is no per-plugin
// choke point to forget.
type Permissions struct {
	state     cache.Caches
	settings  GuildAuthData
	bootstrap []string
}

// NewPermissions constructs Permissions. bootstrap is the break-glass
// identities (env-sourced, never DB-backed), each of which always satisfies
// TierAdmin regardless of settings state, so a wiped or not-yet-configured
// guild's settings can never permanently lock the operators out.
//
// state is the gateway's cache, where a guild's owner and roles and the bot's
// own member are read; nil means nothing resolves, and every check that
// needs it fails closed.
func NewPermissions(state cache.Caches, settings GuildAuthData, bootstrap ...string) *Permissions {
	return &Permissions{state: state, settings: settings, bootstrap: bootstrap}
}

// Authorize checks spec against the member invoking ix. Discord's own
// default_member_permissions is intentionally NOT re-checked here. For
// Mod/Admin-tier commands it's registered as unset (visible to @everyone at
// the Discord layer) precisely so a whitelisted non-mod user, or a mod role
// that happens to carry no matching Discord permission bit, is never blocked
// before this check runs. This is the sole real gate; it can't be forgotten
// because CommandRouter calls it for every dispatched command (after the
// plugin-enabled gate, see PluginGate/CommandRouter).
//
// Checks run in three layers, coarsest first:
//
//  1. Deny: if spec.Action is set and the guild has denied this action to
//     the invoker's user ID or any of their roles, they're rejected
//     immediately: deny wins over everything below, including
//     Administrator and an explicit allow-grant. The one exception is the
//     bootstrap admin: nothing can deny it, preserving Milestone 4's
//     "never permanently lock the operator out" guarantee.
//  2. Tier: TierPublic always passes. Otherwise the effective tier is the
//     guild's ActionPolicy.RequiredTier override if one is set for
//     spec.Action, else spec.Tier itself. TierAdmin has three independent
//     paths, any one sufficient: the bootstrap admin, a user
//     explicitly added via /config admins, or Discord's own Administrator
//     permission bit (member.Permissions, already computed and attached to
//     every interaction by Discord, no extra API call). The Administrator
//     path exists so a guild's own trusted admins can self-serve
//     /config setup and everything else without first needing an existing
//     bot-admin to add them. It's deliberately NOT extended to TierMod:
//     mods stay purely /config mod-roles-driven, with no permission-bit
//     shortcut, so holding an elevated Discord permission never grants
//     bot-reconfiguration rights on its own. Note the resulting asymmetry:
//     /config admins remove only ever revokes the DB-listed path. A
//     Discord Administrator keeps access via that path regardless, until a
//     fellow Administrator changes their Discord role; that's intentional,
//     since Discord's own role system is authoritative for that path, not
//     ours.
//  3. Allow: independent of tier, so a specific role/user can be granted
//     exactly one action without becoming a full mod or admin.
func (p *Permissions) Authorize(ix *Ix, spec PermSpec) error {
	var who *invoker
	if m := ix.Member(); m != nil {
		if m.User.ID == 0 {
			return ErrForbidden{Reason: "member has no user identity"}
		}
		roles := make([]string, len(m.RoleIDs))
		for n, id := range m.RoleIDs {
			roles[n] = id.String()
		}
		who = &invoker{userID: m.User.ID.String(), roles: roles, administrator: m.Permissions.Has(discord.PermissionAdministrator)}
	}
	return p.authorize(ix.GuildID, who, spec)
}

// AuthorizeMember is Authorize for a member met outside an interaction: a
// reaction on a role menu, which the router never sees, still answers to
// the guild's deny and allow lists for the action.
func (p *Permissions) AuthorizeMember(guildID string, m discord.Member, spec PermSpec) error {
	if m.User.ID == 0 {
		return ErrForbidden{Reason: "member has no user identity"}
	}
	// The Administrator bit is left out: a reaction carries no resolved
	// permissions, and only tiers above public ever read it.
	who := &invoker{userID: m.User.ID.String(), roles: IDStrings(m.RoleIDs)}
	return p.authorize(guildID, who, spec)
}

// Allows is whether Authorize would let ix through spec.
func (p *Permissions) Allows(ix *Ix, spec PermSpec) bool {
	return p != nil && p.Authorize(ix, spec) == nil
}

// invoker is the three facts about a member Authorize reads, however the
// interaction was decoded: who they are, their roles, and whether Discord
// computed the Administrator bit for them. nil is no member at all.
type invoker struct {
	userID        string
	roles         []string
	administrator bool
}

func (p *Permissions) authorize(guildID string, member *invoker, spec PermSpec) error {
	var policy ActionPolicy
	if spec.Action != "" {
		policy = p.settings.ActionPolicy(guildID, spec.Action)
		if policy.Unknown && (member == nil || !p.IsBootstrapAdmin(member.userID)) {
			return ErrForbidden{Reason: "this server's settings cannot be read right now"}
		}
		if member != nil && !p.IsBootstrapAdmin(member.userID) {
			userID := member.userID
			if slices.Contains(policy.DenyUserIDs, userID) || hasAnyRole(member.roles, policy.DenyRoleIDs) {
				return ErrForbidden{Reason: "denied for " + spec.Action}
			}
		}
	}

	// The effective tier is resolved *before* the TierPublic shortcut, not
	// after. Short-circuiting on spec.Tier instead would silently ignore a
	// guild's set-tier override on any action whose compiled-in tier is
	// TierPublic, a fail-open in the one function that must fail closed.
	// The reverse can't happen: /config permissions set-tier only ever offers
	// Mod/Admin, so an override can raise a public command's bar but can
	// never lower a privileged one to public.
	// Only Mod and Admin overrides are honored, never a stored TierPublic.
	// /config permissions set-tier offers nothing else, so a public override
	// could only arrive via a corrupt row, a hand-edited database, or some
	// future import path, and honoring one would silently strip every check
	// off a privileged action. Loosening Admin to Mod is a deliberate feature;
	// loosening anything to "no check at all" is the one direction a stored
	// value must never be able to move a command in.
	effectiveTier := spec.Tier
	if policy.RequiredTier == TierMod || policy.RequiredTier == TierAdmin {
		effectiveTier = policy.RequiredTier
	}

	if effectiveTier == TierPublic {
		return nil
	}
	if member == nil {
		return ErrForbidden{Reason: "no guild member context"}
	}
	userID := member.userID

	isAdmin := p.IsBootstrapAdmin(userID) ||
		slices.Contains(p.settings.AdminUserIDs(guildID), userID) ||
		member.administrator

	switch effectiveTier {
	case TierAdmin:
		if isAdmin {
			return nil
		}
	case TierMod:
		if isAdmin || hasAnyRole(member.roles, p.settings.ModRoleIDs(guildID)) {
			return nil
		}
	}

	// Additive whitelist path: independent of (effective) tier, so a
	// specific role/user can be granted exactly this one action without
	// becoming a full mod or admin.
	if hasAnyRole(member.roles, policy.AllowRoleIDs) || slices.Contains(policy.AllowUserIDs, userID) {
		return nil
	}
	return ErrForbidden{Reason: "not authorized for " + spec.Action}
}

// CanModerate reports whether actor may take a *restrictive* action (today:
// /roles jail and /roles release) against the member identified by
// targetUserID/targetRoleIDs.
//
// This closes the one privilege inversion the tier model alone doesn't:
// jail is TierMod, and jailing strips every role the bot can manage, which
// for an admin whose authority comes from Discord's own Administrator bit
// also strips their TierAdmin path here (see Authorize). Without this check
// a single rogue or compromised mod could neutralize a guild's entire admin
// team one /roles jail at a time, and nothing in the tier layer would notice,
// because at no point did anyone run a command above their own tier.
//
// The rule is deliberately narrow: only admin-equivalent *targets* are
// protected, and only from non-admin actors. Mod-on-mod moderation stays
// allowed: a mod acting against a peer is ordinary, sometimes necessary
// moderation, and admins can always intervene. The bootstrap identity is
// protected from everyone, matching the deny-list's own carve-out: it is the
// operator's guaranteed way back in, so no in-guild action may disable it.
//
// Fails closed: if the guild's state can't be resolved (so we can't tell
// whether the target is an admin), the action is refused rather than allowed.
func (p *Permissions) CanModerate(guildID string, actor *Actor, targetUserID string, targetRoleIDs []string) error {
	if p.IsBootstrapAdmin(targetUserID) {
		return ErrForbidden{Reason: "the bootstrap admin can't be targeted"}
	}

	targetIsAdmin, err := p.isAdminMember(guildID, targetUserID, targetRoleIDs)
	if err != nil {
		return fmt.Errorf("core: resolve target's privilege in guild %s: %w", guildID, err)
	}
	if !targetIsAdmin {
		return nil
	}

	if actor == nil {
		return ErrForbidden{Reason: "target is an admin"}
	}
	actorIsAdmin, err := p.isAdminMember(guildID, actor.ID, actor.RoleIDs)
	if err != nil {
		return fmt.Errorf("core: resolve actor's privilege in guild %s: %w", guildID, err)
	}
	if !actorIsAdmin {
		return ErrForbidden{Reason: "target is an admin, only another admin can do that"}
	}
	return nil
}

// IsBootstrapAdmin reports whether userID is one of the operator identities
// from MERLIN_BOOTSTRAP_ADMIN_USER_ID: the accounts that satisfy TierAdmin in
// every guild regardless of DB state, that no deny list can block, and that
// CanModerate refuses as a target for everyone including each other.
//
// Exported because two callers outside this package need the identity itself
// rather than an authorization answer: roles.JailAutomatic, which must refuse
// it as a target even when a consent flag has waived every other rank check,
// and aimod, which lets only this identity add somebody *else* to the
// sanction opt-in list. Both are cases where "is this that account" is the
// actual question, so answering it directly beats inferring it from the text
// of an error.
func (p *Permissions) IsBootstrapAdmin(userID string) bool {
	return userID != "" && slices.Contains(p.bootstrap, userID)
}

// isAdminMember answers "would this member satisfy TierAdmin here?" for an
// *arbitrary* member, as opposed to Authorize's invoker. It can't reuse
// Authorize's cheap member.Permissions check: that bitmask is computed by
// Discord and attached only to the interaction's own member, so for anyone
// else the Administrator bit has to be recomputed from the guild's roles.
// The guild owner is included because Discord grants them every permission
// implicitly, regardless of which roles they hold.
func (p *Permissions) isAdminMember(guildID, userID string, roleIDs []string) (bool, error) {
	if p.IsBootstrapAdmin(userID) || slices.Contains(p.settings.AdminUserIDs(guildID), userID) {
		return true, nil
	}
	gid, guild, err := p.guild(guildID)
	if err != nil {
		return false, err
	}
	if guild.OwnerID.String() == userID {
		return true, nil
	}
	// The member's roles, looked up one by one: a member holds a handful,
	// a guild can hold hundreds.
	for _, id := range roleIDs {
		rid, err := snowflake.Parse(id)
		if err != nil {
			continue
		}
		if r, ok := p.state.Role(gid, rid); ok && r.Permissions.Has(discord.PermissionAdministrator) {
			return true, nil
		}
	}
	return false, nil
}

// guild resolves guildID from the gateway's cache, reporting a clear error
// rather than panicking when there is no cache at all (which is how
// Permissions is constructed in unit tests, and would otherwise turn every
// hierarchy check into a nil dereference on a security path).
func (p *Permissions) guild(guildID string) (snowflake.ID, discord.Guild, error) {
	if p.state == nil {
		return 0, discord.Guild{}, errors.New("core: no gateway cache available to resolve guild")
	}
	gid, err := snowflake.Parse(guildID)
	if err != nil {
		return 0, discord.Guild{}, fmt.Errorf("core: guild id %q: %w", guildID, err)
	}
	g, ok := p.state.Guild(gid)
	if !ok {
		return 0, discord.Guild{}, fmt.Errorf("core: guild %s is not in the gateway cache", guildID)
	}
	return gid, g.Guild, nil
}

// CanManageRole enforces layer 3: the bot's own top role must sit strictly
// above targetRoleID in the guild's role hierarchy, and the role must not be
// managed by an integration (Nitro Booster, a bot's own role, a Twitch-sub
// role, etc.): Discord rejects adding/removing those via the API regardless
// of hierarchy position. Discord enforces both conditions API-side too; this
// check exists so we fail cleanly with a clear message instead of surfacing
// a raw 403 from Discord.
func (p *Permissions) CanManageRole(guildID, targetRoleID string) error {
	gid, _, err := p.guild(guildID)
	if err != nil {
		return err
	}
	self, ok := p.state.SelfMember(gid)
	if !ok {
		return fmt.Errorf("core: the bot's own member in guild %s is not in the gateway cache", guildID)
	}
	botTop := -1
	for _, id := range self.RoleIDs {
		if r, ok := p.state.Role(gid, id); ok && r.Position > botTop {
			botTop = r.Position
		}
	}
	rid, err := snowflake.Parse(targetRoleID)
	if err != nil {
		return ErrForbidden{Reason: "target role not found in guild"}
	}
	r, ok := p.state.Role(gid, rid)
	if !ok {
		return ErrForbidden{Reason: "target role not found in guild"}
	}
	if r.Managed {
		return ErrForbidden{Reason: "role is managed by an integration and can't be added or removed"}
	}
	if r.Position >= botTop {
		return ErrForbidden{Reason: "target role at/above bot's top role"}
	}
	return nil
}

// BareRole reports whether targetRoleID is a role merlin may hand out for
// another bird: one she can manage (CanManageRole) that carries no Discord
// permission at all and isn't @everyone, so whoever asked can never turn it
// into one. It is checked at every grant, not only when the role is
// allowed, because a role's permissions can change after.
func (p *Permissions) BareRole(guildID, targetRoleID string) error {
	if err := p.CanManageRole(guildID, targetRoleID); err != nil {
		return err
	}
	gid, _, err := p.guild(guildID)
	if err != nil {
		return err
	}
	rid, _ := snowflake.Parse(targetRoleID) // CanManageRole parsed it
	r, ok := p.state.Role(gid, rid)
	switch {
	case !ok:
		return ErrForbidden{Reason: "target role not found in guild"}
	case rid == gid:
		return ErrForbidden{Reason: "@everyone can't be granted"}
	case r.Permissions != 0:
		return ErrForbidden{Reason: "the role carries permissions"}
	}
	return nil
}

// elevatedPermissions are the bits that make a role a lever over other
// members or the server itself. A role carrying any of them is never one a
// member may hand themselves (PickableRole), however an admin set the menu
// up: a self-serve role is for belonging, and one edit to a role's
// permissions in Discord must not turn a colour role into a ban button.
const elevatedPermissions = discord.PermissionAdministrator | discord.PermissionManageGuild |
	discord.PermissionManageRoles | discord.PermissionManageChannels | discord.PermissionManageMessages |
	discord.PermissionManageWebhooks | discord.PermissionManageGuildExpressions | discord.PermissionManageEvents |
	discord.PermissionManageThreads | discord.PermissionManageNicknames | discord.PermissionBanMembers |
	discord.PermissionKickMembers | discord.PermissionModerateMembers | discord.PermissionMentionEveryone |
	discord.PermissionViewAuditLog | discord.PermissionViewGuildInsights | discord.PermissionMoveMembers |
	discord.PermissionMuteMembers | discord.PermissionDeafenMembers

// PickableRole reports whether a member may give themselves targetRoleID
// from a role menu: merlin can manage it (CanManageRole), it is not
// @everyone, and it carries none of elevatedPermissions. Checked when the
// role is put on a menu and again at every pick, from the gateway cache,
// because the role can change in between.
func (p *Permissions) PickableRole(guildID, targetRoleID string) error {
	if err := p.CanManageRole(guildID, targetRoleID); err != nil {
		return err
	}
	gid, _, err := p.guild(guildID)
	if err != nil {
		return err
	}
	rid, _ := snowflake.Parse(targetRoleID) // CanManageRole parsed it
	r, ok := p.state.Role(gid, rid)
	switch {
	case !ok:
		return ErrForbidden{Reason: "target role not found in guild"}
	case rid == gid:
		return ErrForbidden{Reason: "@everyone can't be picked"}
	case r.Permissions&elevatedPermissions != 0:
		return ErrForbidden{Reason: "the role carries moderation or management permissions"}
	case slices.Contains(p.settings.ModRoleIDs(guildID), targetRoleID):
		// merlin's own levers carry no Discord bit at all.
		return ErrForbidden{Reason: "the role is one of merlin's mod roles"}
	}
	if g, ok := p.settings.(roleGrants); ok && slices.Contains(g.GrantedRoleIDs(guildID), targetRoleID) {
		return ErrForbidden{Reason: "the role is on a command's allow list"}
	}
	return nil
}

// roleGrants is the optional part of GuildAuthData PickableRole reads:
// every role some action's allow list names.
type roleGrants interface {
	GrantedRoleIDs(guildID string) []string
}

// RoleExists reports whether roleID is a role of guildID in the gateway
// cache. An unreadable answer is no: callers use it to tell a role that is
// gone from one a member merely lacks, and "gone" is the answer that makes
// them skip a check that would take something away.
func (p *Permissions) RoleExists(guildID, roleID string) bool {
	gid, _, err := p.guild(guildID)
	if err != nil {
		return false
	}
	rid, err := snowflake.Parse(roleID)
	if err != nil {
		return false
	}
	_, ok := p.state.Role(gid, rid)
	return ok
}

func hasAnyRole(memberRoles, allowed []string) bool {
	set := make(map[string]struct{}, len(allowed))
	for _, id := range allowed {
		set[id] = struct{}{}
	}
	for _, r := range memberRoles {
		if _, ok := set[r]; ok {
			return true
		}
	}
	return false
}

// Actor is who is acting, as CanModerate reads them: an ID and the roles
// they hold. Nil means nobody, as for an automatic action.
type Actor struct {
	ID      string
	RoleIDs []string
}

// Actor is the invoking member as an Actor, nil outside a server.
func (ix *Ix) Actor() *Actor {
	m := ix.Member()
	if m == nil {
		return nil
	}
	return &Actor{ID: ix.UserID, RoleIDs: IDStrings(m.RoleIDs)}
}
