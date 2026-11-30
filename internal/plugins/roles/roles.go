package roles

import (
	"context"
	"fmt"
	"log/slog"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/scheduler"
	"github.com/6586x57890143/merlin/internal/scripts"
	"github.com/6586x57890143/merlin/internal/voice"
)

// sweepInterval is how often each guild's sweep runs. Release and expiry
// fire on their own timers at the due instant (release.go); the sweep is
// the retry path for a timer that failed, the arming path after a restart,
// and the evasion check. Jail/grant durations are realistically
// minutes-to-hours, not rotation's day-scale retention, so this runs every
// minute rather than matching rotation's hourly cadence, deliberately not
// "fixed" to match it later.
const sweepInterval = time.Minute

// jailRoleName is the role /roles jail resolves or auto-creates (mirroring
// rotation's defaultArchiveCategoryName pattern). A guild's jailed members
// all share this one marker role, which every other role gets stripped in
// favor of.
const jailRoleName = "birdjailed"

// The Melting Pot's own markers. The jail one is preferred over creating
// birdjailed; the vacation one is the island's role (script_vacation.go),
// which merlin never creates, so without it or a configured role the script
// has nowhere to send anyone there.
const (
	meltingPotGuildID               = "1459404984943644747"
	meltingPotDefaultJailRoleID     = "1495522090667737218"
	meltingPotDefaultVacationRoleID = "1549908923731939380"
	// The beach itself: the one channel a member on vacation there is
	// left, when the guild has configured no allowlist of its own.
	meltingPotDefaultVacationChannelID = "1549902953631195227"
)

// Plugin implements core.Plugin: temporary role management (jail + timed
// grants). See the package doc comment (store.go) for the overall design.
type Plugin struct {
	ops               OpsProvider
	dryRun            func(guildID string) bool
	store             Store
	jailChannelConfig JailChannelConfig
	perms             RoleManager
	audit             core.AuditWriter
	log               *slog.Logger
	sched             core.Scheduler
	commands          *core.CommandRouter
	// bus carries every jail, re-sentence and release out to whoever keeps
	// a ledger (the rapsheet plugin), without this package knowing who. Nil
	// in tests that do not care, and publish tolerates that.
	bus *core.EventBus
	now func() time.Time
	// supporters is cygnet's list of who backs the birds; nil leaves the
	// supporter role alone (see supporters.go).
	supporters Supporters
	// voice supplies the DM wording sent to a jailed or released member.
	// An interface, not the concrete catalog, so a generator can replace it
	// later without this plugin knowing (see internal/voice).
	voice voice.Source
	// voiceChannelOf looks up the voice channel userID is currently
	// connected to in guildID, reading the gateway cache rather than a
	// REST call. Used only to name the channel
	// in disconnectFromVoice's log line: the disconnect itself always fires
	// regardless of what this reports, so a cold or stale cache (nothing is
	// tracked yet, or the GUILD_VOICE_STATES intent is off in a build that
	// predates it) costs a less specific log line, never a missed kick. A
	// function rather than a narrow interface for the same reason dryRun is
	// one: this is the only piece of the gateway cache this plugin reads.
	voiceChannelOf func(guildID, userID string) (channelID string, ok bool)
	// botID is merlin's own user, so a role-wide jail never includes her
	// (excludeSelfAndBot).
	botID snowflake.ID
	// scripts is the on/off switch for this plugin's scripts
	// (script_eternalrole.go); nil means no scripts ever run. fetch is the
	// bounded HTTP GET the eternal-role script captures a role icon with,
	// injectable like now.
	scripts scripts.Store
	fetch   func(ctx context.Context, url string) ([]byte, error)
	// zips and activity are the zip script's (script_zip.go); nil zips
	// means it never runs. zip is its per-process cache.
	zips     ZipStore
	activity Activity
	zip      zipState
	// pluginOn reports whether this plugin is enabled in a guild; nil is
	// always. Only the zip script's message hook reads it.
	pluginOn func(guildID string) bool

	mu              sync.Mutex
	sweepRegistered map[string]bool // guild ID -> sweep job registered

	jailRoleMu     sync.Mutex
	jailRoleID     map[string]string // guild ID -> resolved jail role ID, cached per process
	vacationRoleID map[string]string // guild ID -> resolved vacation role ID (script_vacation.go), same lifetime

	// joinRoleSeen is the last known shape of every join role, keyed
	// guild:role, so an edit can be reported as what changed
	// (script_joinrole.go). Discord's role update carries only the new one.
	joinRoleMu         sync.Mutex
	joinRoleSeen       map[string]joinRoleShape
	visibilityLocks    sync.Map // guild ID -> *sync.Mutex
	visibilityMu       sync.Mutex
	visibilityPending  map[string]uint64
	visibilityRevision map[string]uint64
	visibilityReady    map[string]bool

	// timers holds one pending release/expiry per jail or grant key, and
	// inFlight the keys being released this instant. See release.go.
	// afterFunc is time.AfterFunc, injectable like now.
	timerMu   sync.Mutex
	timers    map[string]*time.Timer
	inFlight  map[string]bool
	afterFunc func(d time.Duration, f func()) *time.Timer
}

// OpsProvider yields the Discord ops view for one guild. See
// rotation.OpsProvider for why the guild is bound explicitly rather than
// inferred at call time.
type OpsProvider func(guildID string) DiscordMemberOps

// New constructs Plugin. store and jailChannelConfig are passed directly
// rather than through core.Deps: store is plugin-owned runtime state
// (mirrors rotation's ArchiveStore precedent), jailChannelConfig is a narrow
// slice of internal/settings.Store (mirrors rotation's own SettingsProvider
// parameter) for the one piece of guild configuration this plugin has:
// jail's channel-visibility allowlist.
func New(store Store, jailChannelConfig JailChannelConfig, scriptStore scripts.Store, ops OpsProvider, dryRun func(guildID string) bool, speaker voice.Source, voiceChannelOf func(guildID, userID string) (string, bool)) *Plugin {
	return &Plugin{
		store:             store,
		scripts:           scriptStore,
		fetch:             fetchURL,
		jailChannelConfig: jailChannelConfig,
		ops:               ops,
		dryRun:            dryRun,
		voice:             speaker,
		voiceChannelOf:    voiceChannelOf,
		now:               func() time.Time { return time.Now().UTC() },
		sweepRegistered:   make(map[string]bool),
		jailRoleID:        make(map[string]string),
		vacationRoleID:    make(map[string]string),
		joinRoleSeen:      make(map[string]joinRoleShape),
		timers:            make(map[string]*time.Timer),
		inFlight:          make(map[string]bool),
		afterFunc:         time.AfterFunc,
	}
}

func (p *Plugin) Name() string { return "roles" }

func (p *Plugin) Init(deps core.Deps) error {
	p.perms = deps.Perms
	p.audit = deps.Audit
	p.log = deps.Logger
	p.sched = deps.Scheduler
	p.commands = deps.Commands
	p.bus = deps.Bus
	p.botID = deps.BotID

	p.registerCommands()
	return nil
}

func (p *Plugin) Start(ctx context.Context) error { return nil }

// Shutdown stops the release timers so none fires into a session that is
// closing. The rows they were waiting on are still there for the next
// process, whose sweep re-arms them.
func (p *Plugin) Shutdown(ctx context.Context) error {
	p.disarm("")
	return nil
}

// SyncGuild ensures guildID has its sweep job registered. Call once per
// guild right after startup/GuildCreate (cmd/bot/main.go), mirroring
// rotation.Plugin.SyncGuild. This plugin has no configurable settings that
// change job existence, just one fixed sweep per known guild.
func (p *Plugin) SyncGuild(guildID string) {
	p.watchJoinRoles(guildID)
	p.loadZip(guildID)
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.sweepRegistered[guildID] {
		return
	}
	sweepKey := scheduler.JobKey(guildID, "roles-sweep")
	if err := p.sched.Register(sweepKey, core.CronSpec{Schedule: core.IntervalSchedule{Interval: sweepInterval}}, p.makeSweepJob(guildID)); err != nil {
		p.log.Error("roles: register sweep job", "guild", guildID, "err", err)
		return
	}
	p.sweepRegistered[guildID] = true
	p.registerSupporterSync(guildID)
}

// ForgetGuild drops guildID's sweep-registration bookkeeping and its cached
// jail role after the bot has been removed from it, so a later re-add
// re-registers the sweep and re-resolves the role rather than trusting state
// from a membership that has since ended. Jail and grant rows in Postgres are
// left alone: they hold the role snapshots needed to restore members, and a
// kick-and-re-invite must not be what silently discards them.
func (p *Plugin) ForgetGuild(guildID string) {
	p.mu.Lock()
	delete(p.sweepRegistered, guildID)
	p.mu.Unlock()
	p.forgetJailRole(guildID)
	p.forgetVacationRole(guildID)
	p.zip.forget(guildID)
	// The scheduler forgets the job too (UnregisterGuild in main); this
	// makes it so without relying on that, so a re-invite registers afresh.
	if p.sched != nil {
		if err := p.sched.Unregister(scheduler.JobKey(guildID, rezipJob)); err != nil {
			p.log.Error("roles: zip: unregister on forget", "guild", guildID, "err", err)
		}
	}
	p.visibilityMu.Lock()
	delete(p.visibilityReady, guildID)
	delete(p.visibilityPending, guildID)
	p.visibilityMu.Unlock()
	// A timer firing after the bot has left would ask Discord about a guild
	// it can no longer see. releaseJail only drops a row on Unknown Member,
	// never Unknown Guild, so the row would survive that anyway; this just
	// stops the pointless call.
	p.disarm(guildID + ":")
}

// HandleRoleDeleted reacts to a role disappearing from guildID.
//
// The only role this plugin caches is the jail marker, and that cache is
// held for the process lifetime once resolved, deliberately, so that
// renaming the role does not spawn a duplicate. The flip side is that a
// *deleted* marker role leaves the cache pointing at an ID Discord no
// longer knows, and every subsequent jail in that guild fails against it
// until the process restarts.
//
// There is already a recovery path: applyJail drops the cache when Discord
// answers Unknown Role. This closes the same hole a step earlier, so the
// first jail after the deletion succeeds instead of being the one that pays
// for the discovery. Nothing else is touched: the role is gone, so no
// member still holds it, and the jail records in Postgres are still the
// only copy of what those members held before being jailed.
//
// The eternal-role script is also told, so a deleted eternal role comes
// back now rather than on the next sweep.
func (p *Plugin) HandleRoleDeleted(ctx context.Context, guildID, roleID string) {
	p.joinRoleDeleted(ctx, guildID, roleID)
	p.zipRoleDeleted(guildID, roleID)
	if err := p.enforceEternalRoles(ctx, guildID); err != nil {
		p.log.Error("roles: eternal-role: enforce on role delete", "guild", guildID, "err", err)
	}
	p.jailRoleMu.Lock()
	cached, known := p.jailRoleID[guildID]
	vacation, vacationKnown := p.vacationRoleID[guildID]
	p.jailRoleMu.Unlock()
	if vacationKnown && vacation == roleID {
		// The island's role is never recreated: the next /roles vacation
		// re-resolves it and refuses if it is still gone.
		p.forgetVacationRole(guildID)
		p.log.Warn("roles: vacation role was deleted", "guild", guildID, "role", roleID)
	}
	if !known || cached != roleID {
		return
	}
	p.forgetJailRole(guildID)
	p.log.Warn("roles: jail role was deleted, will be recreated on the next jail",
		"guild", guildID, "role", roleID)
}

// resolveJailRole returns guildID's jail marker role ID, creating one named
// jailRoleName if none exists yet. Mirrors rotation.resolveArchiveCategory's
// find-by-name-or-create-if-missing pattern, so a mod never has to go create
// this role by hand in Discord's UI before /roles jail works at all. Cached
// per guild for the process lifetime once resolved: recreating it on every
// jail would be wasteful, and a mod renaming it is expected to still resolve
// to the same role ID via the cache rather than spawning a duplicate.
func (p *Plugin) resolveJailRole(guildID string) (string, error) {
	p.jailRoleMu.Lock()
	defer p.jailRoleMu.Unlock()
	if id, ok := p.jailRoleID[guildID]; ok {
		p.visibilityMu.Lock()
		pending := !p.visibilityReady[guildID] || p.visibilityPending[guildID] != 0
		p.visibilityMu.Unlock()
		if pending {
			if err := p.syncAllJailChannelOverwrites(guildID, id); err != nil {
				return "", err
			}
		}
		return id, nil
	}

	// Prefer a configured marker role if present in settings.
	rolesList, err := p.ops(guildID).GetRoles(core.ID(guildID))
	if err != nil {
		return "", fmt.Errorf("roles: list guild roles: %w", err)
	}
	if marker := p.jailChannelConfig.JailMarkerRoleID(guildID); marker != "" {
		for _, r := range rolesList {
			if r.ID.String() == marker {
				if err := p.syncAllJailChannelOverwrites(guildID, marker); err != nil {
					p.markVisibilityDirty(guildID)
					return "", err
				}
				p.jailRoleID[guildID] = marker
				return marker, nil
			}
		}
		// Configured role not present: clear the configured value and fall
		// through to the create/find-by-name path. This avoids repeatedly
		// returning a missing-role error while keeping stored config
		// self-healing when an admin fixes it.
		if err := p.jailChannelConfig.ClearJailMarkerRole(context.Background(), guildID); err != nil {
			p.log.Error("roles: failed to clear missing configured jail role", "guild", guildID, "role", marker, "err", err)
		}
	}

	// Melting Pot has a preferred default jail role if it exists.
	if guildID == meltingPotGuildID {
		for _, r := range rolesList {
			if r.ID.String() == meltingPotDefaultJailRoleID {
				if err := p.syncAllJailChannelOverwrites(guildID, r.ID.String()); err != nil {
					p.markVisibilityDirty(guildID)
					return "", err
				}
				p.jailRoleID[guildID] = r.ID.String()
				return r.ID.String(), nil
			}
		}
	}

	for _, r := range rolesList {
		if r.Name == jailRoleName {
			if err := p.syncAllJailChannelOverwrites(guildID, r.ID.String()); err != nil {
				p.markVisibilityDirty(guildID)
				return "", err
			}
			p.jailRoleID[guildID] = r.ID.String()
			return r.ID.String(), nil
		}
	}

	none := discord.PermissionsNone
	role, err := p.ops(guildID).CreateRole(core.ID(guildID), discord.RoleCreate{
		Name:        jailRoleName,
		Permissions: &none,
	})
	if err != nil {
		return "", fmt.Errorf("roles: create jail role: %w", err)
	}
	p.jailRoleID[guildID] = role.ID.String()

	// A freshly created jail role starts deny-by-default on every channel
	// (the allowlist is almost always empty at this point). Otherwise a
	// mod's very first /roles jail would strip roles but leave every
	// channel visible, until someone thought to run sync-channels by hand.
	if err := p.syncAllJailChannelOverwrites(guildID, role.ID.String()); err != nil {
		delete(p.jailRoleID, guildID)
		p.markVisibilityDirty(guildID)
		return "", fmt.Errorf("roles: jail role created but channel restrictions failed; sync will retry: %w", err)
	}
	return role.ID.String(), nil
}

// forgetJailRole drops guildID's cached jail role ID so the next
// resolveJailRole looks it up (or recreates it) from scratch. Called when
// Discord reports the cached role no longer exists (someone deleted it),
// which would otherwise keep every jail in that guild failing against a dead
// ID until the process restarted.
func (p *Plugin) forgetJailRole(guildID string) {
	p.jailRoleMu.Lock()
	defer p.jailRoleMu.Unlock()
	delete(p.jailRoleID, guildID)
}

// Perms is what jail, vacation and grants do as merlin: edit members'
// roles, set the markers' channel overwrites, and move a jailed member out
// of a voice call, which overwrites cannot do to a session already running.
func (p *Plugin) Perms(string) discord.Permissions {
	return discord.PermissionManageChannels | discord.PermissionManageRoles | discord.PermissionMoveMembers
}
