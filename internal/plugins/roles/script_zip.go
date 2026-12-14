package roles

import (
	"bytes"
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
	"github.com/6586x57890143/merlin/internal/core/ui"
	"github.com/6586x57890143/merlin/internal/scheduler"
	"github.com/6586x57890143/merlin/internal/voice"
)

// The zip script: the weekly rezippening.
//
// Every Monday at 05:30 UTC, members who hold the access role and have
// said nothing and sat in no voice channel for the guild's quiet window
// are put in a ziploc bag: their roles are taken and kept, and they hold
// merlin's bag role instead. /unzip lets a member straight back out with
// everything they had. Mods can bag somebody by hand with /zip, and
// /rezippening posts a countdown to the next one.
//
// A zip is a role_jails row, the way a vacation is: the snapshot, the
// rejoin check and the release are the jail's own code, and which sentence
// a row is serving is derived from its marker (sentenceFor). The marker is
// merlin's copy of the guild's ziploc role, never the role itself. Staff
// bag some people by hand, for good, with the original; a copy keeps those
// two populations apart, so /unzip can only ever open merlin's bag. The
// copy carries the original's permissions and every channel overwrite it
// has, re-mirrored at each rezippening, so a member in either bag is
// restricted the same way.
//
// What counts as activity comes from the statistics plugin (Activity),
// which already counts messages and voice per member per hour: nothing
// new about anyone's messages is stored here. A rezippening refuses to run
// unless statistics has been counting for the whole window, or everyone
// it never saw would read as silent. Letting yourself out counts as being
// active (roles_zip_unzipped), or a member who unzips on Sunday night would
// be bagged again at 05:30 for the week before.
//
// Being zipped is not a sanction: nothing goes to the rapsheet, nobody is
// told by DM, and a zipped member who is then jailed (by a mod or by
// aimod) is jailed fresh, with jail's words, from the bag. The switch gates
// the rezippening and /zip; /unzip and a release work whatever it says,
// because turning a script off must never strand anyone in it.

const scriptZip = "zip"

// actionZip is /zip: a mod putting somebody in the bag by hand.
const actionZip = "roles.zip"

// stillQuietKey carries the rezippening's per-member re-check into
// applyJail, run on the roles fetched under the member's claim.
type stillQuietKey struct{}

// errNoLongerQuiet is applyJail declining a member who stopped qualifying
// between the rezippening's scan and their turn.
var errNoLongerQuiet = errors.New("roles: no longer one to bag")

// markFreshStart records that userID just left a sentence (any kind), so
// the next rezippening doesn't bag them for the quiet it imposed.
func (p *Plugin) markFreshStart(ctx context.Context, guildID, userID string) {
	if p.zips == nil {
		return
	}
	if err := p.zips.MarkUnzipped(ctx, guildID, userID, p.now()); err != nil {
		p.log.Error("roles: zip: record a fresh start", "guild", guildID, "user", userID, "err", err)
	}
}

// rezipReason is the reason the rezippening writes on its rows. With the
// system actor and the bag's marker it is what makes a row one a member may
// open themselves (selfUnzippable).
const rezipReason = "rezippening"

// zipHandReason is the reason a mod's /zip writes.
const zipHandReason = "zipped by hand"

// zipNudgeEvery is how often a bagged member who posts is reminded.
const zipNudgeEvery = time.Hour

// selfUnzippable reports whether rec is a bag the member may open with
// /unzip: merlin's bag, closed by the rezippening for being quiet. Three
// facts, all of which must hold, so neither a mod's /zip (a decision, the
// mod's to undo), nor a jail or vacation, nor staff's own bag ever opens
// to it.
func (p *Plugin) selfUnzippable(guildID string, rec JailRecord) bool {
	return p.zipBags(guildID).holds(rec.JailRoleID) && rec.JailedBy == core.ActorSystem && rec.Reason == rezipReason
}

// HandleMessage reminds a member the rezippening bagged, who has just
// posted somewhere they can still see, that /unzip lets them out. Runs on
// every guild message, so it decides from the gateway's own member roles
// and an in-memory cooldown before it asks Postgres anything, and the rest
// happens off the gateway's goroutine.
func (p *Plugin) HandleMessage(m discord.Message) {
	if m.GuildID == nil || m.Member == nil || m.Author.Bot || m.WebhookID != nil || p.zips == nil {
		return
	}
	g := m.GuildID.String()
	bags, ok := p.zip.cached(g)
	if !ok || !slices.ContainsFunc(m.Member.RoleIDs, func(id snowflake.ID) bool { return bags.holds(id.String()) }) {
		return
	}
	// /unzip is refused where this plugin is off, so don't point at it.
	if p.pluginOn != nil && !p.pluginOn(g) {
		return
	}
	u := m.Author.ID.String()
	if !p.zip.claimNudge(g+":"+u, p.now()) {
		return
	}
	go p.nudge(g, u, m.ChannelID, m.ID)
}

func (p *Plugin) nudge(guildID, userID string, channelID, messageID snowflake.ID) {
	ctx, cancel := context.WithTimeout(context.Background(), stateWriteTimeout)
	defer cancel()
	rec, ok, err := p.store.GetJail(ctx, guildID, userID)
	if err != nil || !ok || !p.selfUnzippable(guildID, rec) {
		return
	}
	line := p.voice.Line(ctx, guildID, voice.KeyZipNudge, nil)
	if line == "" {
		return
	}
	msg := discord.MessageCreate{
		Content:          line,
		MessageReference: &discord.MessageReference{MessageID: &messageID},
		AllowedMentions:  &discord.AllowedMentions{},
	}
	_, err = p.ops(guildID).CreateMessage(channelID, msg)
	if err != nil && (core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeInvalidFormBody)) || core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeUnknownMessage))) {
		// Their message is already gone (deleted by a mod or aimod), which
		// Discord reports as an invalid form: say it plainly instead. Only
		// then; anything else may have been accepted, and a second send
		// would say it twice.
		msg.MessageReference = nil
		_, err = p.ops(guildID).CreateMessage(channelID, msg)
	}
	if err != nil {
		p.log.Info("roles: zip: nudge not delivered", "guild", guildID, "user", userID, "err", err)
	}
}

const (
	// zipDefaultRoleName is the guild's bag when no role is picked.
	zipDefaultRoleName = "a ziploc bag"
	// zipCopySuffix marks merlin's copy in the role list.
	zipCopySuffix = " (auto)"
	// maxZipPerRun bounds one rezippening. Each zip is a member fetch and a
	// role edit, and discordguard allows a guild 120 member edits an hour
	// (opMemberEdit), which /unzip, jail and release share: half of that, so
	// a run never starves the rest. ponytail: the rest wait a week; spread
	// a run over hours if a guild's backlog ever needs it.
	maxZipPerRun = 60
	// rezipLateness is how late a rezippening may still run. Past it (the
	// bot was down over Monday morning, or the job was just registered) the
	// week is skipped rather than bagging people at a time nobody expects.
	rezipLateness = 6 * time.Hour
	// maxInactiveDays bounds the quiet window; the table's CHECK agrees.
	maxInactiveDays = 60
	rezipJob        = "roles-rezip"
)

// The guild this was written for, so it works there before anyone has
// configured a member role.
const (
	zipGuildID             = "1520884223140036809"
	zipDefaultAccessRoleID = "1534862108213117059"
)

var monday = time.Monday

// rezipSchedule is the rezippening: Sunday night into Monday, 05:30 UTC.
var rezipSchedule = core.CalendarSchedule{Weekday: &monday, HourUTC: 5, MinuteUTC: 30}

// What /unzip finds under the claim that stops it.
var (
	errNotUnzippable = errors.New("roles: not a bag the member may open")
	errStaffBag      = errors.New("roles: in the server's own bag")
)

var errZipOff = errors.New("the zip script is off in this server: turn it on under Scripts on `/roles settings`")

// zipSentence is a zip's row in the sentence table. No voice keys: a zip
// is never announced or DMed, and every path that would is skipped for it.
var zipSentence = sentence{
	name: "zip", title: "Member zipped", verb: "zipped",
	audit: "roles.zip", auditBulk: "roles.zip", auditMoved: "roles.zip", auditPending: "roles.zip",
}

// Activity answers who has been active, satisfied structurally by
// *statistics.Plugin.
type Activity interface {
	// Active is everyone who posted or sat in voice since since, and when
	// counting began in guildID (zero: not counting).
	Active(ctx context.Context, guildID string, since time.Time) (map[string]bool, time.Time, error)
	// Coverage is the same start-of-counting answer alone, for the panel.
	Coverage(ctx context.Context, guildID string) (time.Time, error)
}

// WithZip attaches the zip script's store and activity source. Without it
// the script does nothing and its commands say so.
func (p *Plugin) WithZip(store ZipStore, activity Activity, pluginOn func(guildID string) bool) {
	p.zips, p.activity, p.pluginOn = store, activity, pluginOn
}

// zipState is the script's per-process cache: each guild's copy role, so
// sentenceFor answers without a query, and which guilds have the job.
type zipState struct {
	mu sync.Mutex
	// bags holds a guild only once its config has been read, so a failed
	// read is retried on the next lookup rather than leaving every zip
	// reading as a jail for the life of the process.
	//
	// ponytail: while that read keeps failing, zips read as jails (a
	// /roles release then says jail's words). Every such path has just read
	// role_jails from the same database, so the window is an outage's.
	bags map[string]zipRoles
	// failedAt is when a guild's config read last failed (zipReadBackoff).
	failedAt map[string]time.Time
	// pending marks a guild whose deleted bag still holds members, for the
	// sweep to retry (retryEmptyBag).
	pending map[string]bool
	// regMu guards registered on its own: Register and Seed are Postgres
	// writes, and mu sits on the gateway's message path.
	regMu      sync.Mutex
	registered map[string]bool
	// shown is when /rezippening last posted in each guild, nudged when
	// each bagged member was last reminded.
	shown, nudged map[string]time.Time
	// syncMu serialises making and mirroring the copy, so two clicks never
	// make two copies.
	syncMu sync.Mutex
}

// claimNudge reports whether key (guild:user) may be reminded now, and if
// so records it.
func (z *zipState) claimNudge(key string, now time.Time) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	if last, ok := z.nudged[key]; ok && now.Sub(last) < zipNudgeEvery {
		return false
	}
	if z.nudged == nil {
		z.nudged = make(map[string]time.Time)
	}
	// ponytail: never pruned; one entry per bagged member who posted.
	z.nudged[key] = now
	return true
}

// countdownCooldown is how long a guild waits between public countdowns.
// Per guild rather than per channel: every thread is a channel, and each
// public answer is a 600-frame render.
const countdownCooldown = 5 * time.Minute

// claimShow reports whether key may have a public countdown now, and if so
// records it.
func (z *zipState) claimShow(guildID string, now time.Time) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	if last, ok := z.shown[guildID]; ok && now.Sub(last) < countdownCooldown {
		return false
	}
	if z.shown == nil {
		z.shown = make(map[string]time.Time)
	}
	z.shown[guildID] = now
	return true
}

// unclaimShow gives back a claim whose countdown never got posted.
func (z *zipState) unclaimShow(guildID string) {
	z.mu.Lock()
	defer z.mu.Unlock()
	delete(z.shown, guildID)
}

// zipRoles is a guild's bag: merlin's copy of its ziploc role. A deleted
// bag keeps its ID here until everyone in it is out (emptyBag), so their
// rows still read as zips meanwhile.
type zipRoles struct {
	copy string
	// unknown is set when the config couldn't be read: a caller about to
	// act on the answer (an automatic jail or release) must not guess.
	unknown bool
}

func (r zipRoles) holds(marker string) bool {
	return marker != "" && marker == r.copy
}

func (z *zipState) cached(guildID string) (zipRoles, bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	r, ok := z.bags[guildID]
	return r, ok
}

func (z *zipState) set(guildID string, r zipRoles) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.bags == nil {
		z.bags = make(map[string]zipRoles)
	}
	z.bags[guildID] = r
}

// zipBags is guildID's bag roles. sentenceFor and the sweep read it, so it
// is cached; a guild not yet read is read now.
func (p *Plugin) zipBags(guildID string) zipRoles {
	if p.zips == nil {
		return zipRoles{}
	}
	if r, ok := p.zip.cached(guildID); ok {
		return r
	}
	if p.zip.recentlyFailed(guildID, p.now()) {
		return zipRoles{unknown: true}
	}
	ctx, cancel := context.WithTimeout(context.Background(), stateWriteTimeout)
	defer cancel()
	cfg, err := p.zips.ZipConfig(ctx, guildID)
	if err != nil {
		p.log.Error("roles: zip: read config", "guild", guildID, "err", err)
		p.zip.failed(guildID, p.now())
		return zipRoles{unknown: true}
	}
	// Only if nothing newer got there first: a sync that made a new bag
	// while this read was in flight has the fresher answer.
	return p.zip.setIfAbsent(guildID, zipRoles{copy: cfg.CopyRoleID})
}

// zipReadBackoff is how long a failed config read is not retried, so a
// struggling database isn't asked again by every sentenceFor in between.
const zipReadBackoff = 30 * time.Second

func (z *zipState) setPending(guildID string, on bool) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.pending == nil {
		z.pending = make(map[string]bool)
	}
	if on {
		z.pending[guildID] = true
	} else {
		delete(z.pending, guildID)
	}
}

func (z *zipState) isPending(guildID string) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	return z.pending[guildID]
}

func (z *zipState) recentlyFailed(guildID string, now time.Time) bool {
	z.mu.Lock()
	defer z.mu.Unlock()
	at, ok := z.failedAt[guildID]
	return ok && now.Sub(at) < zipReadBackoff
}

func (z *zipState) failed(guildID string, now time.Time) {
	z.mu.Lock()
	defer z.mu.Unlock()
	if z.failedAt == nil {
		z.failedAt = make(map[string]time.Time)
	}
	z.failedAt[guildID] = now
}

func (z *zipState) setIfAbsent(guildID string, r zipRoles) zipRoles {
	z.mu.Lock()
	defer z.mu.Unlock()
	if have, ok := z.bags[guildID]; ok {
		return have
	}
	if z.bags == nil {
		z.bags = make(map[string]zipRoles)
	}
	z.bags[guildID] = r
	return r
}

// zipCopy is guildID's current bag role, "" when it has none.
func (p *Plugin) zipCopy(guildID string) string { return p.zipBags(guildID).copy }

// loadZip reads guildID's copy role into the cache and registers or drops
// the rezippening to match the switch. From SyncGuild.
func (p *Plugin) loadZip(guildID string) {
	if p.zips == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.Background(), stateWriteTimeout)
	defer cancel()
	p.zipBags(guildID)
	if p.scripts == nil {
		return
	}
	on, err := p.scripts.Enabled(ctx, guildID, scriptZip)
	if err != nil {
		// A failed lookup leaves the job as it is (rotation's rule): reading
		// it as off would drop this week's rezippening until a reconnect.
		p.log.Error("roles: zip: read the switch, leaving the job as it is", "guild", guildID, "err", err)
		return
	}
	p.reconcileRezip(guildID, on)
}

// reconcileRezip registers the rezippening where the script is on and
// drops it where it is off: a job exists only where it has work. A job the
// scheduler has never seen is due at once; the run itself refuses before
// the guild's first_run_at (a day after the script was turned on) and past
// rezipLateness, so registering never bags anyone by itself.
func (p *Plugin) reconcileRezip(guildID string, on bool) {
	key := scheduler.JobKey(guildID, rezipJob)
	p.zip.regMu.Lock()
	defer p.zip.regMu.Unlock()
	if p.zip.registered == nil {
		p.zip.registered = make(map[string]bool)
	}
	switch {
	case on && !p.zip.registered[guildID]:
		if err := p.sched.Register(key, core.CronSpec{Schedule: rezipSchedule}, func(ctx context.Context) error {
			return p.rezip(ctx, guildID)
		}); err != nil {
			p.log.Error("roles: zip: register rezippening", "guild", guildID, "err", err)
			return
		}
		p.zip.registered[guildID] = true
	case !on && p.zip.registered[guildID]:
		if err := p.sched.Unregister(key); err != nil {
			p.log.Error("roles: zip: unregister rezippening", "guild", guildID, "err", err)
			return
		}
		delete(p.zip.registered, guildID)
	}
}

// zipFirstRun sets guildID's first rezippening to the first one at least
// a day from now.
func (p *Plugin) zipFirstRun(ctx context.Context, guildID string) error {
	if p.zips == nil {
		return errors.New("the zip script isn't wired in this deployment")
	}
	return p.zips.SetZipFirstRun(ctx, guildID, rezipSchedule.Next(p.now().Add(24*time.Hour)))
}

// nextRezip is the rezippening members should be told about: the next one
// that will actually run, given the guild's first.
func (p *Plugin) nextRezip(ctx context.Context, guildID string) time.Time {
	from := p.now()
	if p.zips != nil {
		if cfg, err := p.zips.ZipConfig(ctx, guildID); err == nil && cfg.FirstRunAt != nil && cfg.FirstRunAt.After(from) {
			from = cfg.FirstRunAt.Add(-time.Minute)
		}
	}
	return rezipSchedule.Next(from)
}

// accessRole is the role that lets a member into the server's main rooms:
// the configured member role, or the zip guild's Human.
func (p *Plugin) accessRole(guildID string) string {
	if id := p.jailChannelConfig.MemberRoleID(guildID); id != "" {
		return id
	}
	if guildID == zipGuildID {
		return zipDefaultAccessRoleID
	}
	return ""
}

// syncZipCopy returns merlin's copy of the guild's bag, making it from the
// source role when it does not exist, and copies the source's overwrite on
// every channel onto it when mirror is set (always, for a new copy).
// A copy that was deleted is replaced only once everyone recorded in it
// has been let out (emptyBag): nobody is ever moved from one bag to
// another, which is where the races were.
func (p *Plugin) syncZipCopy(ctx context.Context, guildID string, mirror bool) (copyID string, err error) {
	if p.zips == nil {
		return "", errors.New("the zip script isn't wired in this deployment")
	}
	p.zip.syncMu.Lock()
	defer p.zip.syncMu.Unlock()
	cfg, err := p.zips.ZipConfig(ctx, guildID)
	if err != nil {
		return "", err
	}
	ops := p.ops(guildID)
	roles, err := ops.GetRoles(core.ID(guildID))
	if err != nil {
		return "", fmt.Errorf("roles: list roles: %w", err)
	}
	src := findRole(roles, cfg.SourceRoleID)
	if cfg.SourceRoleID == "" {
		for i := range roles {
			if strings.EqualFold(roles[i].Name, zipDefaultRoleName) && roles[i].ID.String() != cfg.CopyRoleID && !roles[i].Managed {
				src = &roles[i]
				if err := p.zips.SetZipSource(ctx, guildID, src.ID.String()); err != nil {
					return "", err
				}
				break
			}
		}
	}
	if src != nil && (src.Managed || src.ID.String() == guildID) {
		return "", fmt.Errorf("%s can't be the ziploc role: pick a role of the server's own", core.MentionRole(src.ID.String()))
	}
	if src == nil {
		if cfg.SourceRoleID != "" {
			return "", fmt.Errorf("the ziploc role %s no longer exists: pick another on the Zip page of `/roles settings`", core.MentionRole(cfg.SourceRoleID))
		}
		return "", fmt.Errorf("no ziploc role is set and none is called %q: pick one on the Zip page of `/roles settings`", zipDefaultRoleName)
	}
	cp := findRole(roles, cfg.CopyRoleID)
	if cp == nil && cfg.CopyRoleID != "" {
		// The bag was deleted. Everyone still in it goes free first, and no
		// new bag is made until it is empty, so nobody is ever moved from
		// one bag to another.
		left, err := p.emptyBag(ctx, guildID, cfg.CopyRoleID)
		switch {
		case err != nil:
			return "", fmt.Errorf("couldn't let everyone out of the deleted bag yet: %w", err)
		case left > 0:
			return "", fmt.Errorf("the deleted bag still holds %d member(s) being let out; try again shortly", left)
		}
	}
	if cp == nil {
		// Only what an ordinary member could hold: whoever picks the source
		// role, /zip is a mod's command, and a copy of a role carrying
		// Administrator or Manage Roles would let a mod hand those out.
		perms := zipCopyPerms(src.Permissions)
		name := zipCopyName(src.Name)
		made, err := ops.CreateRole(core.ID(guildID), discord.RoleCreate{
			Name: name, Color: src.Color, Hoist: src.Hoist, Permissions: &perms,
		})
		if err != nil {
			return "", fmt.Errorf("roles: make the bag's copy: %w", err)
		}
		if err := p.zips.SetZipCopy(ctx, guildID, made.ID.String()); err != nil {
			// Unrecorded, the role would be an orphan and the next sync would
			// make another.
			if derr := ops.DeleteRole(core.ID(guildID), made.ID); derr != nil {
				p.log.Error("roles: zip: remove an unrecorded bag", "guild", guildID, "role", made.ID, "err", derr)
			}
			return "", err
		}
		p.auditZip(ctx, guildID, core.ActorSystem, "roles.zip_copy_made",
			fmt.Sprintf("copy=%s source=%s", core.MentionRole(made.ID.String()), core.MentionRole(src.ID.String())))
		cp, mirror = made, true
	}
	p.zip.set(guildID, zipRoles{copy: cp.ID.String()})
	if mirror {
		// Keep the copy in step with the role it copies, which may have been
		// edited or swapped for another on the panel since it was made.
		name, perms := zipCopyName(src.Name), zipCopyPerms(src.Permissions)
		if cp.Name != name || cp.Color != src.Color || cp.Hoist != src.Hoist || cp.Permissions != perms {
			hoist, color := src.Hoist, src.Color
			if _, err := ops.UpdateRole(core.ID(guildID), cp.ID, discord.RoleUpdate{Name: &name, Color: &color, Hoist: &hoist, Permissions: &perms}); err != nil {
				return cp.ID.String(), fmt.Errorf("roles: bring the bag's copy up to date: %w", err)
			}
		}
		if _, err := p.mirrorOverwrites(guildID, src.ID.String(), cp.ID.String()); err != nil {
			return cp.ID.String(), err
		}
	}
	return cp.ID.String(), nil
}

// mirrorOverwrites makes copyID's overwrite on every channel what
// sourceID's is: the same allow and deny, or none where it has none.
// Reports how many channels changed. One channel failing does not stop the
// rest; the first error is returned.
func (p *Plugin) mirrorOverwrites(guildID, sourceID, copyID string) (changed int, err error) {
	ops := p.ops(guildID)
	channels, err := ops.GetGuildChannels(core.ID(guildID))
	if err != nil {
		return 0, fmt.Errorf("roles: list channels: %w", err)
	}
	var first error
	for _, ch := range channels {
		src := findOverwrite(ch, sourceID, discord.PermissionOverwriteTypeRole)
		cp := findOverwrite(ch, copyID, discord.PermissionOverwriteTypeRole)
		// Denies copy as they are; allows only what an ordinary member could
		// hold, for the same reason as the copy's guild permissions.
		// Never a deny on slash commands: the bag's way out is /unzip.
		var allow, deny discord.Permissions
		if src != nil {
			allow, deny = src.Allow&zipSafePerms, src.Deny&^discord.PermissionUseApplicationCommands
		}
		var werr error
		switch {
		case src == nil && cp == nil:
			continue
		case src == nil:
			werr = ops.DeletePermissionOverwrite(ch.ID(), core.ID(copyID))
		case cp != nil && cp.Allow == allow && cp.Deny == deny:
			continue
		default:
			werr = setOverwrite(ops, ch.ID(), core.ID(copyID), discord.PermissionOverwriteTypeRole, allow, deny)
		}
		if werr != nil {
			p.log.Error("roles: zip: mirror overwrite", "guild", guildID, "channel", ch.ID(), "err", werr)
			if first == nil {
				first = fmt.Errorf("roles: copy the bag's access on %s: %w", core.MentionChannel(ch.ID().String()), werr)
			}
			continue
		}
		changed++
	}
	return changed, first
}

// zipCopyName is the copy's name for a source named name, within
// Discord's 100 characters.
func zipCopyName(name string) string {
	name += zipCopySuffix
	if r := []rune(name); len(r) > 100 {
		name = string(r[:100])
	}
	return name
}

// zipCopyPerms is the bag's guild permissions for a source role holding
// src: what is safe of it, plus Use Application Commands whatever the
// source says. A bagged member holds the copy and nothing else, so on a
// server whose @everyone can't run commands, a copy without it would leave
// them no way to /unzip.
func zipCopyPerms(src discord.Permissions) discord.Permissions {
	return src&zipSafePerms | discord.PermissionUseApplicationCommands
}

// zipSafePerms is every guild permission the bag's copy may carry: the
// ones an ordinary member holds (permBits) less anything that moderates.
var zipSafePerms = func() discord.Permissions {
	var out discord.Permissions
	for _, b := range permBits {
		out |= b.bit
	}
	return out &^ (discord.PermissionAdministrator | discord.PermissionManageMessages | discord.PermissionMentionEveryone)
}()

// zipRoleDeleted answers somebody deleting merlin's bag in Discord: the
// bag is gone, so everyone in it is let out with their roles back, hand
// zips included, whatever the switch says. No new bag is made here; the
// next thing that needs one makes it. Anyone who couldn't be let out yet
// stays recorded on the deleted bag, where /unzip, /roles release and the
// next sync (which won't make a new bag until it is empty) all free them.
func (p *Plugin) zipRoleDeleted(guildID, roleID string) {
	if roleID == "" || roleID != p.zipCopy(guildID) {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
		defer cancel()
		p.zip.syncMu.Lock()
		defer p.zip.syncMu.Unlock()
		cfg, err := p.zips.ZipConfig(ctx, guildID)
		if err != nil || cfg.CopyRoleID != roleID {
			return
		}
		left, err := p.emptyBag(ctx, guildID, roleID)
		if err != nil || left > 0 {
			// The sweep tries again each minute until it is empty.
			p.log.Error("roles: zip: empty the deleted bag, will retry", "guild", guildID, "left", left, "err", err)
			p.zip.setPending(guildID, true)
			return
		}
		p.zip.setPending(guildID, false)
		if err := p.zips.SetZipCopy(ctx, guildID, ""); err != nil {
			p.log.Error("roles: zip: forget the deleted bag", "guild", guildID, "err", err)
			return
		}
		p.zip.set(guildID, zipRoles{})
	}()
}

// retryEmptyBag is the sweep's turn at a deleted bag that still held
// members (zipRoleDeleted), whatever the switch says. Nothing to do
// otherwise, and no query unless one is pending.
func (p *Plugin) retryEmptyBag(guildID string) {
	if p.zips == nil || !p.zip.isPending(guildID) {
		return
	}
	if id := p.zipCopy(guildID); id != "" {
		p.zipRoleDeleted(guildID, id)
	}
}

// emptyBag lets everyone recorded in bagID, a bag that no longer exists,
// out with their roles back. left counts those it couldn't yet.
func (p *Plugin) emptyBag(ctx context.Context, guildID, bagID string) (left int, err error) {
	users, err := p.store.JailUsers(ctx, guildID, bagID)
	if err != nil {
		return 0, err
	}
	freed := 0
	for _, userID := range users {
		rec, ok, err := p.store.GetJail(ctx, guildID, userID)
		if err != nil {
			left++
			continue
		}
		if !ok || rec.JailRoleID != bagID {
			continue
		}
		err = p.releaseJailGuarded(ctx, guildID, userID, rec, core.ActorSystem, false, func(now JailRecord, _ *discord.Member) (bool, error) {
			if now.JailRoleID != bagID {
				return false, errNotUnzippable
			}
			return true, nil
		})
		switch {
		case err == nil:
			freed++
		case errors.Is(err, errNotUnzippable), errors.Is(err, ErrNotJailed):
		default:
			p.log.Error("roles: zip: let a member out of a deleted bag", "guild", guildID, "user", userID, "err", err)
			left++
		}
	}
	if freed > 0 || left > 0 {
		p.auditZip(ctx, guildID, core.ActorSystem, "roles.zip_bag_emptied", fmt.Sprintf("freed=%d left=%d bag=%s", freed, left, core.MentionRole(bagID)))
	}
	return left, nil
}

// forget drops what this process knows of guildID's zip script, so a
// re-invite registers the rezippening again (ForgetGuild).
func (z *zipState) forget(guildID string) {
	z.mu.Lock()
	delete(z.bags, guildID)
	z.mu.Unlock()
	z.regMu.Lock()
	delete(z.registered, guildID)
	z.regMu.Unlock()
}

// lastRezip is the most recent rezippening at or before now.
func lastRezip(now time.Time) time.Time {
	return rezipSchedule.Next(now.AddDate(0, 0, -7))
}

// rezipSkip records why a rezippening bagged nobody, once per run.
func (p *Plugin) rezipSkip(ctx context.Context, guildID, why string) error {
	p.log.Warn("roles: zip: rezippening skipped", "guild", guildID, "why", why)
	p.auditZip(ctx, guildID, core.ActorSystem, "roles.rezip_skipped", fmt.Sprintf("reason=%q", why))
	return nil
}

// rezip is the rezippening for guildID.
func (p *Plugin) rezip(ctx context.Context, guildID string) error {
	now := p.now()
	if now.Sub(lastRezip(now)) > rezipLateness {
		// Too late for this week (or a first registration): wait for the next.
		return nil
	}
	if p.dryRun(guildID) || !p.scriptOn(ctx, guildID, scriptZip) || p.zips == nil {
		return nil
	}
	if p.pluginOn != nil && !p.pluginOn(guildID) {
		// /unzip is refused where this plugin is off: bagging here would be
		// a bag with no way out.
		return nil
	}
	if p.activity == nil {
		return p.rezipSkip(ctx, guildID, "nothing tells merlin who has been active in this deployment")
	}
	cfg, err := p.zips.ZipConfig(ctx, guildID)
	if err != nil {
		return err
	}
	if cfg.FirstRunAt == nil || now.Before(cfg.FirstRunAt.Add(-time.Minute)) {
		// Turned on less than a day before this one: the first is next week.
		return nil
	}
	access := p.accessRole(guildID)
	if access == "" {
		return p.rezipSkip(ctx, guildID, "no member role is set, so there is nobody to bag: set it on `/roles settings`")
	}
	since := now.AddDate(0, 0, -cfg.InactiveDays)
	active, counting, err := p.activity.Active(ctx, guildID, since)
	if err != nil {
		return fmt.Errorf("roles: zip: read activity: %w", err)
	}
	if counting.IsZero() || counting.After(since) {
		return p.rezipSkip(ctx, guildID, fmt.Sprintf("statistics hasn't counted this server for the whole %d days, so silence can't be told from not looking: turn statistics on and wait", cfg.InactiveDays))
	}
	if len(active) == 0 {
		// A server where nobody at all said anything for a week is far less
		// likely than a counter that broke. Bagging everyone is the one
		// outcome that has to be impossible.
		return p.rezipSkip(ctx, guildID, "statistics saw nobody at all in the window, which looks like a fault rather than a quiet week")
	}
	unzipped, err := p.zips.UnzippedSince(ctx, guildID, since)
	if err != nil {
		return err
	}
	skip, unseen, err := p.zipSpared(guildID, cfg.SourceRoleID)
	if err != nil {
		return fmt.Errorf("roles: zip: read roles and channels: %w", err)
	}
	quiet, complete, err := p.quietMembers(guildID, access, since, active, unzipped, skip)
	if err != nil {
		return fmt.Errorf("roles: zip: list members: %w", err)
	}
	if !complete {
		return p.rezipSkip(ctx, guildID, "the member list couldn't be read to the end, so who is quiet isn't known")
	}
	// Only now, with somebody to bag, is the bag made or brought up to
	// date: a week that skips touches nothing.
	copyID := ""
	if len(quiet) > 0 {
		var err error
		copyID, err = p.syncZipCopy(ctx, guildID, true)
		if copyID == "" {
			return p.rezipSkip(ctx, guildID, fmt.Sprintf("the bag isn't ready: %v", err))
		}
		if err != nil {
			// Some channel did not take the copy's overwrite. The bag still
			// works everywhere else, so the week goes ahead; it is retried
			// next week and on the panel.
			p.log.Error("roles: zip: mirror before rezippening", "guild", guildID, "err", err)
		}
	}
	// The voice kick is skipped for these (see quietStrip), and each member
	// is checked again on the roles fetched under their claim: the run takes
	// minutes, and somebody made staff, or who lost the access role, in the
	// meantime must not be bagged on the scan's word.
	ctx = context.WithValue(ctx, quietStripKey{}, true)
	ctx = context.WithValue(ctx, stillQuietKey{}, func(userID string, held []string) bool {
		return slices.Contains(held, access) && !skip(userID, held) && p.perms.CanModerate(guildID, nil, userID, held) == nil
	})
	var zipped []string
	failed, capped := 0, false
bagging:
	for _, t := range quiet {
		if ctx.Err() != nil {
			break
		}
		// The cap counts member edits spent, not members looked at: one
		// already serving something costs none and takes no slot.
		if len(zipped)+failed >= maxZipPerRun {
			capped = true
			break
		}
		if _, err := p.applyJail(ctx, guildID, copyID, t, foreverSentence, core.ActorSystem, rezipReason); err != nil {
			switch {
			case errors.Is(err, ErrAlreadyJailed), errors.Is(err, errReleaseInProgress), errors.Is(err, errNoLongerQuiet):
			case core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeUnknownRole)):
				// The bag went away mid-run: every edit after this would fail
				// the same way. Stop; the next sync deals with the deleted bag.
				p.log.Error("roles: zip: the bag vanished mid-run", "guild", guildID)
				failed++
				break bagging
			default:
				p.log.Error("roles: zip: bag member", "guild", guildID, "user", t.userID, "err", err)
				failed++
			}
			continue
		}
		zipped = append(zipped, t.userID)
	}
	writeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), stateWriteTimeout)
	defer cancel()
	if err := p.zips.FinishRezip(writeCtx, guildID, now, len(zipped)); err != nil {
		p.log.Error("roles: zip: record rezippening", "guild", guildID, "err", err)
	}
	if err := p.zips.PruneUnzipped(writeCtx, now.AddDate(0, 0, -maxInactiveDays)); err != nil {
		p.log.Error("roles: zip: prune unzips", "guild", guildID, "err", err)
	}
	detail := fmt.Sprintf("zipped=%d failed=%d quiet_days=%d", len(zipped), failed, cfg.InactiveDays)
	if copyID != "" {
		detail += " bag=" + core.MentionRole(copyID)
	}
	if n := unseen(); n > 0 {
		detail += fmt.Sprintf(" spared_unseen=%d", n)
	}
	if capped {
		detail += fmt.Sprintf(" capped_at=%d", maxZipPerRun)
	}
	p.auditZip(writeCtx, guildID, core.ActorSystem, "roles.rezippened", detail)
	p.log.Info("roles: zip: rezippening done", "guild", guildID, "zipped", len(zipped), "failed", failed)
	return nil
}

// quietMembers pages the member list for everyone the rezippening would
// bag: holding the access role, joined before since, neither active nor
// unzipped since then, not a bot, and someone an automatic action may
// touch (CanModerate with no actor refuses staff). complete is false when
// the list ran out of pages.
func (p *Plugin) quietMembers(guildID, access string, since time.Time, active, unzipped map[string]bool, spared func(userID string, held []string) bool) (out []jailTarget, complete bool, err error) {
	var after snowflake.ID
	for range maxMemberScanPages {
		page, err := p.ops(guildID).GetMembers(core.ID(guildID), memberPageSize, after)
		if err != nil {
			return nil, false, err
		}
		for _, m := range page {
			id := m.User.ID.String()
			roles := core.IDStrings(m.RoleIDs)
			switch {
			case m.User.ID == 0, m.User.Bot, m.User.ID == p.botID,
				!slices.Contains(roles, access),
				m.JoinedAt == nil || !m.JoinedAt.Before(since),
				active[id], unzipped[id], spared(id, roles):
				continue
			}
			if p.perms.CanModerate(guildID, nil, id, roles) != nil {
				continue
			}
			out = append(out, jailTarget{userID: id, roles: roles})
		}
		if len(page) < memberPageSize {
			return out, true, nil
		}
		if page[len(page)-1].User.ID == 0 {
			return out, false, nil
		}
		after = page[len(page)-1].User.ID
	}
	return out, false, nil
}

// zipStaffPerms are the guild permissions that make somebody staff for the
// rezippening: anyone who moderates. CanModerate with no actor only refuses
// admins, and a quiet mod is the last person to strip of their roles.
const zipStaffPerms = discord.PermissionAdministrator | discord.PermissionManageGuild | discord.PermissionManageRoles |
	discord.PermissionManageChannels | discord.PermissionModerateMembers | discord.PermissionManageMessages |
	discord.PermissionKickMembers | discord.PermissionBanMembers

// zipSpared answers, for a member, whether the rezippening must leave them
// alone whatever statistics says: staff (a mod role, or a role granting
// zipStaffPerms), and anyone who can see a channel merlin can't. Discord
// only sends merlin the messages it can read, so a member who talks only
// where merlin can't look reads as silent; their quiet can't be vouched
// for. unseen counts the members spared for that second reason.
//
// Anyone in staff's own bag (sourceRoleID) is spared too: they are bagged
// already, by a decision /unzip must never undo.
func (p *Plugin) zipSpared(guildID, sourceRoleID string) (spared func(userID string, held []string) bool, unseen func() int, err error) {
	ops := p.ops(guildID)
	list, err := ops.GetRoles(core.ID(guildID))
	if err != nil {
		return nil, nil, err
	}
	channels, err := ops.GetGuildChannels(core.ID(guildID))
	if err != nil {
		return nil, nil, err
	}
	bot, err := ops.GetMember(core.ID(guildID), p.botID)
	if err != nil {
		return nil, nil, fmt.Errorf("read merlin's own roles: %w", err)
	}
	roles := make(map[string]discord.Role, len(list))
	staff := map[string]bool{}
	for _, r := range list {
		roles[r.ID.String()] = r
		if r.Permissions&zipStaffPerms != 0 {
			staff[r.ID.String()] = true
		}
	}
	for _, id := range p.jailChannelConfig.ModRoleIDs(guildID) {
		staff[id] = true
	}
	if sourceRoleID != "" {
		staff[sourceRoleID] = true
	}
	var hidden []discord.GuildChannel
	for _, ch := range channels {
		if ch.Type() != discord.ChannelTypeGuildCategory && !canView(ch, guildID, roles, core.IDStrings(bot.RoleIDs), p.botID.String()) {
			hidden = append(hidden, ch)
		}
	}
	n := 0
	return func(userID string, held []string) bool {
		if slices.ContainsFunc(held, func(id string) bool { return staff[id] }) {
			return true
		}
		for _, ch := range hidden {
			if canView(ch, guildID, roles, held, userID) {
				n++
				return true
			}
		}
		return false
	}, func() int { return n }, nil
}

// canView is Discord's rule for View Channel on ch for a member holding
// held: @everyone and their roles' permissions, Administrator over all,
// then the channel's @everyone overwrite, their roles' overwrites
// together, and their own.
func canView(ch discord.GuildChannel, guildID string, roles map[string]discord.Role, held []string, userID string) bool {
	perms := roles[guildID].Permissions
	for _, id := range held {
		perms |= roles[id].Permissions
	}
	if perms&discord.PermissionAdministrator != 0 {
		return true
	}
	ows := core.Overwrites(ch.PermissionOverwrites())
	var allow, deny discord.Permissions
	for _, ow := range ows {
		if ow.Type == discord.PermissionOverwriteTypeRole && ow.ID.String() == guildID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	for _, ow := range ows {
		if ow.Type == discord.PermissionOverwriteTypeRole && ow.ID.String() != guildID && slices.Contains(held, ow.ID.String()) {
			allow |= ow.Allow
			deny |= ow.Deny
		}
	}
	perms = perms&^deny | allow
	for _, ow := range ows {
		if ow.Type == discord.PermissionOverwriteTypeMember && ow.ID.String() == userID {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	return perms&discord.PermissionViewChannel != 0
}

func (p *Plugin) auditZip(ctx context.Context, guildID, actor, action, detail string) {
	if err := p.audit.Record(ctx, guildID, actor, action, "", detail); err != nil {
		p.log.Error("roles: zip: audit failed", "guild", guildID, "action", action, "err", err)
	}
}

// registerZipCommands adds /zip, /unzip and /rezippening. Top-level rather
// than under /roles because members type /unzip themselves, and the owner
// asked for them that way.
func (p *Plugin) registerZipCommands() {
	user := func(name, desc string, required bool) discord.ApplicationCommandOption {
		return discord.ApplicationCommandOptionUser{Name: name, Description: desc, Required: required}
	}
	p.commands.RegisterCommand(p.Name(), discord.SlashCommandCreate{
		Name:        "zip",
		Description: "zip script: bag up to 5 members until a mod releases them with /roles release",
		Options: []discord.ApplicationCommandOption{
			user("user", "The member to bag", true),
			user("user2", "A second member", false),
			user("user3", "A third member", false),
			user("user4", "A fourth member", false),
			user("user5", "A fifth member", false),
		},
	})
	p.commands.RegisterCommand(p.Name(), discord.SlashCommandCreate{
		Name: "unzip", Description: "Let yourself out of the ziploc bag and get your roles back",
	})
	p.commands.RegisterCommand(p.Name(), discord.SlashCommandCreate{
		Name: "rezippening", Description: "How long until the next weekly rezippening",
	})
	p.commands.HandleIx("zip", "", core.PermSpec{Tier: core.TierMod, Action: actionZip}, p.handleZip)
	p.commands.HandleIx("unzip", "", core.PermSpec{Tier: core.TierPublic}, p.handleUnzip)
	p.commands.HandleIx("rezippening", "", core.PermSpec{Tier: core.TierPublic}, p.handleRezippening)
}

// handleZip is /zip: a mod bags members by hand, onto merlin's copy. A
// hand zip is the mod's decision, so only a mod undoes it (/roles release):
// /unzip opens only what the rezippening closed (selfUnzippable).
func (p *Plugin) handleZip(ctx context.Context, ix *core.Ix) {
	userIDs := collectJailUserIDs(ix.Args())
	if len(userIDs) == 0 {
		ix.RespondErr("No members given", errors.New("pick at least one member to zip"))
		return
	}
	if !p.scriptOn(ctx, ix.GuildID, scriptZip) {
		ix.RespondErr("Zip is off", errZipOff)
		return
	}
	if err := ix.Defer(); err != nil {
		p.log.Error("roles: zip: defer failed", "guild", ix.GuildID, "err", err)
		return
	}
	reply := func(title, body string) {
		if err := ix.FollowUpOK(title, core.TruncateEmbedDescription(body)); err != nil {
			p.log.Error("roles: zip: follow-up failed", "guild", ix.GuildID, "err", err)
		}
	}
	if p.dryRun(ix.GuildID) {
		reply("Dry-run", fmt.Sprintf("Dry-run is enabled for this server: %s not zipped.", mentionList(userIDs)))
		return
	}
	// Checked against Discord every time: a bag deleted while merlin was
	// away would otherwise fail every zip until something else noticed.
	copyID, err := p.syncZipCopy(ctx, ix.GuildID, false)
	if copyID == "" {
		_ = ix.FollowUpErr("The bag isn't ready", err)
		return
	}
	targets, failed := p.resolveTargets(ix.GuildID, userIDs)
	present := targets[:0]
	for _, t := range targets {
		if t.absent {
			failed = append(failed, t.userID+": not in the server")
			continue
		}
		present = append(present, t)
	}
	allowed, res := p.partitionByRank(ix.GuildID, ix.Actor(), present)
	failed = append(failed, res.failed...)
	var zipped []string
	for _, t := range allowed {
		_, err := p.applyJail(ctx, ix.GuildID, copyID, t, foreverSentence, actorID(ix), zipHandReason)
		switch {
		case errors.Is(err, ErrAlreadyJailed):
			// Bagged by the rezippening already: the mod's zip takes over the
			// row, so /unzip no longer opens it.
			switch taken, terr := p.takeOverZip(ctx, ix.GuildID, t.userID, actorID(ix)); {
			case terr != nil:
				failed = append(failed, fmt.Sprintf("%s: %v", t.userID, terr))
				continue
			case taken:
				zipped = append(zipped, t.userID)
				continue
			}
			failed = append(failed, t.userID+": already jailed, on vacation or zipped by a mod")
		case err != nil:
			failed = append(failed, fmt.Sprintf("%s: %v", t.userID, err))
		default:
			zipped = append(zipped, t.userID)
		}
	}
	if len(zipped) > 0 {
		p.auditZip(ctx, ix.GuildID, actorID(ix), "roles.zip", fmt.Sprintf("users=[%s] bag=%s", core.MentionUsers(zipped), core.MentionRole(copyID)))
	}
	var b strings.Builder
	if len(zipped) > 0 {
		fmt.Fprintf(&b, "Zipped %s. A hand zip is a mod's to undo, with `/roles release`: `/unzip` only opens what the rezippening closed.", mentionList(zipped))
	}
	if len(res.protected) > 0 {
		fmt.Fprintf(&b, "\nNot zipped, you can't moderate them: %s", mentionList(res.protected))
	}
	for _, f := range failed {
		id, why, _ := strings.Cut(f, ": ")
		fmt.Fprintf(&b, "\nNot zipped: %s: %s", core.MentionUser(id), why)
	}
	reply(fmt.Sprintf("Zipped %d of %d", len(zipped), len(userIDs)), strings.TrimSpace(b.String()))
}

// handleUnzip is /unzip: the member lets themselves out of merlin's bag,
// and only merlin's bag. Works whatever the switch says.
func (p *Plugin) handleUnzip(ctx context.Context, ix *core.Ix) {
	g, u := ix.GuildID, ix.UserID
	rec, ok, err := p.store.GetJail(ctx, g, u)
	if err != nil {
		ix.RespondErr("Couldn't check", err)
		return
	}
	if !ok || !p.selfUnzippable(g, rec) {
		if err := ix.RespondEmbed(core.Embed(core.ColorInfo, "Not zipped", p.voice.Line(ctx, g, voice.KeyZipNotZipped, nil))); err != nil {
			p.log.Error("roles: zip: unzip reply failed", "guild", g, "err", err)
		}
		return
	}
	if err := ix.Defer(); err != nil {
		p.log.Error("roles: zip: defer unzip failed", "guild", g, "err", err)
		return
	}
	say := func(color int, title string, key voice.Key) {
		if err := ix.FollowUpEmbed(core.Embed(color, title, p.voice.Line(ctx, g, key, nil))); err != nil {
			p.log.Error("roles: zip: unzip follow-up failed", "guild", g, "err", err)
		}
	}
	cfg, err := p.zips.ZipConfig(ctx, g)
	if err != nil {
		_ = ix.FollowUpErr("Couldn't unzip", err)
		return
	}
	// Everything is decided again under the member claim, against the row
	// and roles as they are then: the check above can be overtaken by a jail
	// landing on this row in the meantime, and a release that trusted it
	// would let a member walk out of that jail.
	//
	// A bag missing from them is let out only where that is merlin's gap
	// (zipGap); otherwise it was taken off by hand and is a mod's to sort.
	err = p.releaseJailGuarded(ctx, g, u, rec, u, false, p.unzipGuard(g, cfg.SourceRoleID))
	switch {
	case errors.Is(err, errNotUnzippable), errors.Is(err, ErrNotJailed):
		say(core.ColorInfo, "Not zipped", voice.KeyZipNotZipped)
		return
	case errors.Is(err, errStaffBag):
		say(core.ColorInfo, "Staff's bag", voice.KeyZipStaffBag)
		return
	case errors.Is(err, errReleaseInProgress):
		say(core.ColorInfo, "Already on it", voice.KeyZipBusy)
		return
	case err != nil:
		_ = ix.FollowUpErr("Couldn't unzip", err)
		return
	}
	say(core.ColorSuccess, "Unzipped", voice.KeyZipUnzipped)
}

// takeOverZip makes a rezippening bag a mod's, under the member claim so a
// concurrent /unzip can't let them out between the check and the write.
// taken is false when the row isn't a rezippening bag.
func (p *Plugin) takeOverZip(ctx context.Context, guildID, userID, actor string) (taken bool, err error) {
	key := jailKey(guildID, userID)
	if !p.claim(key) {
		return false, errors.New("their roles are changing right now; try again in a moment")
	}
	defer p.unclaim(key)
	rec, ok, err := p.store.GetJail(ctx, guildID, userID)
	if err != nil || !ok || !p.selfUnzippable(guildID, rec) {
		return false, err
	}
	// The bag must actually be on them before the row says a mod put it
	// there: somebody who left and came back holds nothing, and restamping
	// would also erase the rejoin that lets their roles back out later.
	member, err := p.ops(guildID).GetMember(core.ID(guildID), core.ID(userID))
	if err != nil {
		return false, err
	}
	held := core.IDStrings(member.RoleIDs)
	if want, _ := jailRoles(p.perms, guildID, rec.JailRoleID, held); !sameRoleSet(want, held) {
		if _, err := p.stripToJailRoles(guildID, userID, want); err != nil {
			return false, err
		}
	}
	if err := p.store.RestampJail(ctx, guildID, userID, actor, zipHandReason, p.now()); err != nil {
		return false, err
	}
	return true, nil
}

// unzipGuard is what /unzip checks under the member claim: the row is
// still one the rezippening wrote, and the member isn't in staff's own bag
// (sourceRoleID) or wearing the jail or vacation marker (a mod's hand). A
// bag missing from them is let out only where that is merlin's gap
// (zipGap); the confused-deputy rule leaves the rest to /roles release.
func (p *Plugin) unzipGuard(guildID, sourceRoleID string) releaseGuard {
	return func(now JailRecord, member *discord.Member) (bool, error) {
		held := core.IDStrings(member.RoleIDs)
		if !p.selfUnzippable(guildID, now) {
			return false, errNotUnzippable
		}
		if sourceRoleID != "" && slices.Contains(held, sourceRoleID) {
			return false, errStaffBag
		}
		if slices.Contains(held, now.JailRoleID) {
			return false, nil
		}
		for _, marker := range []string{p.knownJailRole(guildID), p.configuredVacationRole(guildID)} {
			if marker != "" && slices.Contains(held, marker) {
				return false, errNotUnzippable
			}
		}
		gap, err := p.zipGap(guildID, now, member)
		if err != nil {
			return false, err
		}
		if !gap {
			return false, errNotUnzippable
		}
		return true, nil
	}
}

// zipGap reports whether a zip row's missing bag is merlin's gap rather
// than a mod's hand: the bag no longer exists (deleted, its members not yet
// all let out), or the member left and came back (Discord drops every role
// on leaving, and the sweep doesn't re-bag zips). A bag that exists and
// isn't on a member who never left was taken off by hand.
func (p *Plugin) zipGap(guildID string, rec JailRecord, member *discord.Member) (bool, error) {
	if rejoinedSinceJail(member, rec) {
		return true, nil
	}
	roles, err := p.ops(guildID).GetRoles(core.ID(guildID))
	if err != nil {
		return false, err
	}
	return findRole(roles, rec.JailRoleID) == nil, nil
}

// handleRezippening is /rezippening: the countdown, posted for the
// channel. The animation is rendered at the moment of asking and ticks
// from there; the live Discord timestamp beside it is the one that never
// drifts.
func (p *Plugin) handleRezippening(ctx context.Context, ix *core.Ix) {
	if !p.scriptOn(ctx, ix.GuildID, scriptZip) {
		if err := ix.RespondEmbed(core.Embed(core.ColorInfo, "No rezippening here", p.voice.Line(ctx, ix.GuildID, voice.KeyZipOff, nil))); err != nil {
			p.log.Error("roles: zip: countdown reply failed", "guild", ix.GuildID, "err", err)
		}
		return
	}
	now := p.now()
	next := p.nextRezip(ctx, ix.GuildID)
	if !p.zip.claimShow(ix.GuildID, now) {
		// Shown here a moment ago: the live timestamp, privately, rather
		// than another public gif.
		line := p.voice.Line(ctx, ix.GuildID, voice.KeyZipCountdown, map[string]string{"when": fmt.Sprintf("<t:%d:R>", next.Unix())})
		if err := ix.RespondEmbed(core.Embed(core.ColorInfo, "The rezippening", line)); err != nil {
			p.log.Error("roles: zip: countdown reply failed", "guild", ix.GuildID, "err", err)
		}
		return
	}
	if err := ix.DeferPublic(); err != nil {
		p.zip.unclaimShow(ix.GuildID)
		p.log.Error("roles: zip: defer countdown failed", "guild", ix.GuildID, "err", err)
		return
	}
	when := fmt.Sprintf("<t:%d:R>", next.Unix())
	body := p.voice.Line(ctx, ix.GuildID, voice.KeyZipCountdown, map[string]string{"when": when})
	embed := core.Embed(core.ColorInfo, "The rezippening", body)
	gif, err := renderCountdown(now, next)
	if err != nil {
		p.log.Error("roles: zip: render countdown", "guild", ix.GuildID, "err", err)
		p.zip.unclaimShow(ix.GuildID)
		_ = ix.FollowUpEmbed(embed)
		return
	}
	embed.Image = &discord.EmbedResource{URL: "attachment://" + countdownFile}
	if err := ix.FollowUpEmbedWithFiles(embed, discord.NewFile(countdownFile, "", bytes.NewReader(gif))); err != nil {
		p.zip.unclaimShow(ix.GuildID)
		p.log.Error("roles: zip: countdown follow-up failed", "guild", ix.GuildID, "err", err)
	}
}

// zipLine renders the script's state for the scripts page.
func (p *Plugin) zipLine(guildID string) string {
	if id := p.zipCopy(guildID); id != "" {
		return "bags quiet members in " + core.MentionRole(id) + " every Monday 05:30 UTC"
	}
	return "no bag yet: pick the ziploc role on the Zip page"
}

// zipParts is the Zip page of /roles settings.
func (p *Plugin) zipParts(ctx context.Context, guildID string, canSet bool) []discord.ContainerSubComponent {
	if p.zips == nil {
		return []discord.ContainerSubComponent{ui.Text("The zip script isn't wired in this deployment.")}
	}
	cfg, err := p.zips.ZipConfig(ctx, guildID)
	if err != nil {
		return []discord.ContainerSubComponent{ui.Text(fmt.Sprintf("✗ Couldn't read the zip settings: %v", err))}
	}
	now := p.now()
	next := p.nextRezip(ctx, guildID)
	rows := [][2]string{
		{"Bag", orNone(core.MentionRole(cfg.CopyRoleID), "not made yet")},
		{"Access role", orNone(core.MentionRole(p.accessRole(guildID)), "none set (Jail page, member role)")},
		{"Next", fmt.Sprintf("<t:%d:F>", next.Unix())},
	}
	if cfg.LastRunAt != nil {
		rows = append(rows, [2]string{"Last", fmt.Sprintf("<t:%d:R>, %d bagged", cfg.LastRunAt.Unix(), cfg.LastZipped)})
	}
	if p.activity != nil {
		since := now.AddDate(0, 0, -cfg.InactiveDays)
		counting, err := p.activity.Coverage(ctx, guildID)
		switch {
		case err != nil:
			rows = append(rows, [2]string{"Activity", "couldn't be read just now"})
		case counting.IsZero():
			rows = append(rows, [2]string{"Activity", "statistics is off here, so nobody is bagged"})
		case counting.After(since):
			rows = append(rows, [2]string{"Activity", fmt.Sprintf("counted since <t:%d:R>; bagging starts once that covers %d days, which needs statistics to keep at least that much history", counting.Unix(), cfg.InactiveDays)})
		default:
			rows = append(rows, [2]string{"Activity", "counted by statistics"})
		}
	}
	dayOpts := make([]discord.StringSelectMenuOption, 0, len(zipDayChoices))
	for _, d := range zipDayChoices {
		dayOpts = append(dayOpts, discord.StringSelectMenuOption{Label: fmt.Sprintf("Quiet for %d days", d), Value: fmt.Sprint(d), Default: d == cfg.InactiveDays})
	}
	return []discord.ContainerSubComponent{
		ui.Text(core.Readout(rows)),
		ui.Text("**Ziploc role**: the server's own bag. merlin bags people in a copy of it (named with " + zipCopySuffix + ") with the same channel access, so `/unzip` never opens the original.\n-# Now: " +
			orNone(core.MentionRole(cfg.SourceRoleID), "none picked; a role called \""+zipDefaultRoleName+"\" is used if there is one")),
		ui.Row(ui.RoleSelect(panelJail+"zipsrc", "The ziploc role", []string{cfg.SourceRoleID}, 1, !canSet)),
		ui.Text("**Quiet window**: a member with the access role who hasn't posted or been in voice for this long is bagged at the rezippening."),
		ui.Row(ui.StringSelect(panelJail+"zipdays", "Quiet window", dayOpts, false, !canSet)),
		ui.Switch("Copy the bag's channel access again, after changing the original's.", ui.Button("Sync the bag", panelJail+"zipsync:", discord.ButtonStyleSecondary, !canSet)),
	}
}

var zipDayChoices = []int{3, 5, 7, 10, 14, 21, 28, 45, 60}

func orNone(s, none string) string {
	if s == "" {
		return none
	}
	return s
}

// setZip applies one of the Zip page's controls.
func (p *Plugin) setZip(ctx context.Context, ix *core.Ix, verb string) string {
	if p.zips == nil {
		return "✗ The zip script isn't wired in this deployment."
	}
	g := ix.GuildID
	switch verb {
	case "zipsrc":
		id := ix.FirstValue()
		bags := p.zipBags(g)
		if id == "" || bags.holds(id) || id == g {
			return "✗ Pick the server's own ziploc role, not merlin's copy or @everyone."
		}
		if id == p.accessRole(g) || id == p.knownJailRole(g) || id == p.configuredVacationRole(g) {
			return "✗ That role already has a job here (the member, jail or vacation role). Pick the server's own ziploc role."
		}
		if roles, err := p.ops(g).GetRoles(core.ID(g)); err == nil {
			if r := findRole(roles, id); r != nil && r.Managed {
				return "✗ That role belongs to a bot or integration; pick one of the server's own."
			}
		}
		if err := p.zips.SetZipSource(ctx, g, id); err != nil {
			return fmt.Sprintf("✗ Failed to save: %v", err)
		}
		p.auditConfig(ctx, ix, "", "zip_source="+core.MentionRole(id))
	case "zipdays":
		var d int
		if _, err := fmt.Sscan(ix.FirstValue(), &d); err != nil || !slices.Contains(zipDayChoices, d) {
			return "✗ That control is out of date. Run `/roles settings` again."
		}
		if err := p.zips.SetZipDays(ctx, g, d); err != nil {
			return fmt.Sprintf("✗ Failed to save: %v", err)
		}
		p.auditConfig(ctx, ix, "", fmt.Sprintf("zip_quiet_days=%d", d))
		return fmt.Sprintf("✓ Members quiet for %d days are bagged at the next rezippening.", d)
	}
	copyID, err := p.syncZipCopy(ctx, g, true)
	switch {
	case copyID == "":
		return fmt.Sprintf("✗ %v", err)
	case err != nil:
		return fmt.Sprintf("! The bag is %s, but some channels didn't take its access: %v", core.MentionRole(copyID), err)
	}
	return fmt.Sprintf("✓ The bag is %s, with the ziploc role's access on every channel.", core.MentionRole(copyID))
}
