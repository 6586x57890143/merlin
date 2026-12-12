package discordguard

import (
	"errors"
	"fmt"
	"net/http"
	"sync/atomic"
	"time"

	"github.com/disgoorg/disgo/rest"
)

// ErrRateLimited and ErrCircuitOpen report that a call was refused by this
// bot's own throttling rather than by Discord.
//
// Unlike ErrPaused and ErrDryRun, these are genuine failures and must be
// reported to the Scheduler as such: hitting a self-imposed cap means
// something is doing far more work than the feature was designed to, and
// that is exactly the condition the consecutive-failure alert exists to
// surface. Skipped deliberately does not match them.
var (
	ErrRateLimited = errors.New("discordguard: per-guild rate cap exceeded")
	ErrCircuitOpen = errors.New("discordguard: Discord API circuit breaker is open")
)

// Per-guild hourly caps, well below anything a correctly-behaving guild
// reaches. Rotation creates one channel per rotating channel per interval
// (hours apart), and the sweep deletes archives that are days old. Jail
// edits one member at a time. A guild bumping any of these is a bug, a bad
// config, or someone driving the bot maliciously. spec.MD §4 asks for this
// specifically so none of those can get the whole application rate-limited
// or banned by Discord.
//
// The exception is channel.permissions: /roles configure sync-channels
// legitimately writes one overwrite per channel across the entire guild, so
// its cap is sized for a large server doing that a few times an hour.
var opCaps = map[string]int{
	opChannelCreate:      20,
	opChannelEdit:        60,
	opChannelDelete:      20,
	opChannelPermissions: 1000,
	opMessageSend:        120,
	opMessagePin:         60,
	opMemberEdit:         120,
	opMemberRoleAdd:      120,
	opMemberRoleRemove:   120,
	opRoleCreate:         10,
	opRoleEdit:           30,
	// aimod deletes one message per confirmed violation, and reposts one
	// per rewrite. A guild bumping these is either under a raid or has a
	// filter misconfigured badly enough that stopping it is the right
	// outcome; both are exactly what this cap is for. Sized well above a
	// bad afternoon and well below "the bot deleted the channel".
	opMessageDelete: 300,
	// One webhook per channel, created once and reused for the life of the
	// process, so this only moves when a guild is churning channels.
	opWebhookCreate:  20,
	opWebhookExecute: 300,
	// Discord's own timeout, applied automatically only by aimod's abuse
	// ceiling, which is itself rate limited per member.
	opMemberTimeout: 60,
	// Rapsheet's case-file mirror: one forum post per member the first time
	// they are on file, one edit per void or reason change. A guild opening
	// more case files than this in an hour is under something the mirror
	// should not be the thing keeping up with.
	opThreadCreate: 60,
	opMessageEdit:  120,
	// Rapsheet's bans and kicks, by command or by the ladder. Thirty bans an
	// hour is a raid being handled; anything past that is the bot doing the
	// raiding, and the sweep's unbans share the same footing so a batch of
	// expiring bans cannot lift more than a batch of mistakes could make.
	opMemberBan:   30,
	opMemberUnban: 30,
	opMemberKick:  60,
	// Role menus: members giving themselves roles. Kept off
	// member.role.add's budget so a crowd picking roles after an
	// announcement can never use up what jail needs; each member is also
	// throttled in the plugin, so this only stops a runaway.
	opMemberRolePick: 3000,
	// Seeding a reaction menu's emoji, and taking back a reaction whose pick
	// was refused or swapped out.
	opReactionAdd:    300,
	opReactionRemove: 3000,
	// Role menus' newcomer DMs and channel nudges: their own budget, so a
	// steady stream of joins cannot starve every other post the guild has.
	opWelcome: 60,
}

const (
	opChannelCreate      = "channel.create"
	opChannelEdit        = "channel.edit"
	opChannelDelete      = "channel.delete"
	opChannelPermissions = "channel.permissions"
	opMessageSend        = "message.send"
	opMessagePin         = "message.pin"
	opMemberEdit         = "member.edit"
	opMemberRoleAdd      = "member.role.add"
	opMemberRoleRemove   = "member.role.remove"
	opRoleCreate         = "role.create"
	opRoleEdit           = "role.edit"
	opMessageDelete      = "message.delete"
	opWebhookCreate      = "webhook.create"
	opWebhookExecute     = "webhook.execute"
	opMemberTimeout      = "member.timeout"
	opThreadCreate       = "thread.create"
	opMessageEdit        = "message.edit"
	opMemberBan          = "member.ban"
	opMemberUnban        = "member.unban"
	opMemberRolePick     = "member.role.pick"
	opReactionAdd        = "message.react"
	opReactionRemove     = "message.unreact"
	opMemberKick         = "member.kick"
	opWelcome            = "message.welcome"
)

// capWindow is the period each cap is denominated over. Buckets refill
// continuously rather than resetting on a boundary, so a guild can't save up
// a burst by staying quiet until :59.
const capWindow = time.Hour

// A bucket is a GCRA cell: one int64 holding the theoretical arrival time
// in unix nanoseconds, advanced with a compare-and-swap. It behaves exactly
// as a token bucket that starts full and refills cap tokens an hour,
// continuously: a quiet guild may spend its whole cap at once, and after
// that one call per capWindow/cap. No mutex, no allocation after a key's
// first use, and no refill goroutine, since the refill is arithmetic on the
// clock. Same design as skua's internal/guard.
type bucketKey struct{ guildID, op string }

// Circuit breaker tuning. Discord outages last minutes, not seconds, and
// hammering through one is how a bot earns a longer ban than the outage.
const (
	breakerThreshold = 8
	breakerCooldown  = 2 * time.Minute
)

// breaker is per guild rather than per operation class: a run of 5xx or 429
// responses is a condition of Discord or of this guild, not of one endpoint,
// and tracking it per endpoint would need each one to fail its own eight
// times before anything backed off. openedAt is unix nanoseconds, zero
// while closed.
type breaker struct {
	failures atomic.Int32
	openedAt atomic.Int64
}

// allowRate applies the token bucket and the circuit breaker to one
// operation. Callers must have already passed the pause and dry-run checks:
// a paused guild never reaches here, so it neither spends budget nor trips
// the breaker on calls it never made.
func (g *Guard) allowRate(guildID, op string, now time.Time) error {
	at := now.UnixNano()
	if v, ok := g.breakers.Load(guildID); ok {
		b := v.(*breaker)
		if opened := b.openedAt.Load(); opened != 0 {
			if at-opened < int64(breakerCooldown) {
				return fmt.Errorf("%s: %w", op, ErrCircuitOpen)
			}
			// Cooldown elapsed: let the next call through to test the water.
			// If it fails, recordResult reopens for another full cooldown.
			// Only the call that closes it resets the count.
			if b.openedAt.CompareAndSwap(opened, 0) {
				b.failures.Store(breakerThreshold - 1)
			}
		}
	}

	capacity, ok := opCaps[op]
	if !ok {
		// An operation class with no cap is a programming oversight, not a
		// licence to run unbounded: the whole point is that nothing
		// destructive is unmetered.
		return fmt.Errorf("discordguard: no rate cap defined for %q", op)
	}
	k := bucketKey{guildID, op}
	v, ok := g.buckets.Load(k)
	if !ok {
		v, _ = g.buckets.LoadOrStore(k, new(atomic.Int64))
	}
	cell := v.(*atomic.Int64)
	step := int64(capWindow) / int64(capacity)
	for {
		tat := cell.Load()
		next := max(tat, at) + step
		if next-at > int64(capWindow) {
			return fmt.Errorf("%s: %w (cap %d per %s)", op, ErrRateLimited, capacity, capWindow)
		}
		if cell.CompareAndSwap(tat, next) {
			return nil
		}
	}
}

// recordResult feeds one call's outcome to the guild's breaker. Only
// transient server-side failures count: a 4xx means this specific request was
// wrong (a missing channel, a role above the bot), which says nothing about
// Discord's health and must not open the breaker for everything else.
func (g *Guard) recordResult(guildID string, now time.Time, err error) {
	transient := err != nil && isTransient(err)
	v, ok := g.breakers.Load(guildID)
	if !ok {
		if !transient {
			return
		}
		v, _ = g.breakers.LoadOrStore(guildID, new(breaker))
	}
	b := v.(*breaker)
	if !transient {
		b.failures.Store(0)
		return
	}
	if n := b.failures.Add(1); n >= breakerThreshold && b.openedAt.CompareAndSwap(0, now.UnixNano()) {
		g.log.Error("discordguard: circuit breaker opened, refusing writes",
			"guild", guildID, "failures", n, "cooldown", breakerCooldown)
	}
}

// ponytail: cells and breakers are never evicted, a few hundred bytes per
// guild that has ever written. A sweep if merlin joins thousands of guilds.

// isTransient reports whether err looks like Discord being unwell (a 5xx or
// a rate-limit response) rather than this request being wrong. Mirrors the
// status-vs-code reasoning in core.IsUnknownResource; duplicated rather than
// imported so this package doesn't depend on core, which would put a cycle
// between the guard and everything that wants to use it.
func isTransient(err error) bool {
	if err == nil {
		return false
	}
	re, ok := errors.AsType[*rest.Error](err)
	if !ok {
		// Not an HTTP response at all: connection refused, timeout, DNS.
		// The most transient thing there is.
		return true
	}
	if re.Response == nil {
		// Unclassifiable. Counting it would let an unknown error shape stop
		// every write in the guild, so it doesn't count either way.
		return false
	}
	code := re.Response.StatusCode
	return code >= http.StatusInternalServerError || code == http.StatusTooManyRequests
}
