package roles

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/disgoorg/disgo/rest"

	"github.com/6586x57890143/merlin/internal/core"
)

// JailAutomatic jails a member without a moderator interaction behind it.
//
// The entry point for automated moderation (today: internal/plugins/aimod's
// sanction ladder). It exists so an automated caller cannot end up
// reimplementing any part of jail: the same applyJail runs, so the record
// is still written before the roles are stripped, the same marker role is
// resolved or created, its release fires on the same timer, and
// /roles release and /roles list see it exactly as they see a hand-made
// jail. An automatic jail is a jail, not a second thing shaped like one.
//
// Callers reach this through a narrow interface they declare themselves, so
// no plugin imports this package: the wiring happens once in cmd/bot/main.go,
// the same seam every other cross-package dependency in this codebase uses.
//
// Two differences from the command path, both deliberate:
//
// There is no actor, so the rank check runs with a nil one. That is not a
// weakening: core.CanModerate with a nil actor refuses every admin-equivalent
// target and allows everyone else, which is precisely the rule an automated
// jail needs. A bot that can be induced into jailing an admin is a bot that
// can be used to take a server over, and no automatic trigger is ever worth
// that. It fails closed on unresolvable guild state, like the command path.
//
// An existing sentence is extended, never shortened. A moderator moving a
// release date earlier is them exercising judgement; an automated caller
// doing it would mean a member could shorten their own jail by committing
// another offence, which inverts the entire point.
// ReleaseAutomatic ends userID's jail early on behalf of another plugin
// (aimod, after an undo). Not jailed is not an error: the caller is
// reporting that a reason for a jail has gone away, not asserting that one
// exists. The same confused-deputy re-check as every other release applies,
// through releaseJail. reason is logged only; a release carries no reason
// on Discord's side.
func (p *Plugin) ReleaseAutomatic(ctx context.Context, guildID, userID, reason string) error {
	rec, ok, err := p.store.GetJail(ctx, guildID, userID)
	if err != nil {
		return fmt.Errorf("roles: look up jail for automatic release: %w", err)
	}
	if !ok {
		return nil
	}
	if p.zipBags(guildID).unknown {
		return errZipUnknown
	}
	if p.sentenceFor(guildID, rec.JailRoleID) == zipSentence {
		// Never an automatic caller's to end: a mod's /zip is the mod's, and
		// a rezippening bag the member's own (/unzip).
		return nil
	}
	p.log.Info("roles: automatic release", "guild", guildID, "user", userID, "reason", reason)
	if err := p.releaseJail(ctx, guildID, userID, rec, core.ActorSystem); err != nil && !errors.Is(err, errReleaseInProgress) {
		return err
	}
	return nil
}

// zipRetryWait is how long an automatic jail waits for an /unzip in
// progress on the same member before trying again, and zipRetries how many
// times. A var so tests need not wait.
var zipRetryWait = 500 * time.Millisecond

const zipRetries = 5

func (p *Plugin) JailAutomatic(ctx context.Context, guildID, userID string, duration time.Duration, reason string, targetConsented bool) error {
	return p.jailAutomatic(ctx, guildID, userID, duration, reason, targetConsented, zipRetries)
}

// errZipUnknown is an automatic jail or release refusing to guess while the
// zip script's config can't be read: a zip would read as a jail.
var errZipUnknown = errors.New("roles: the zip script's state can't be read right now; try again")

// errHandZipped is JailAutomatic declining a member a mod bagged by hand.
var errHandZipped = errors.New("roles: a mod's /zip holds this member; nothing automatic is added")

// errNoLongerZipped is sentenceFromZip finding, under the claim, that the
// row stopped being a zip after the caller looked.
var errNoLongerZipped = errors.New("roles: no longer zipped")

// sentenceFromZip starts a sentence on marker for somebody in the zip
// script's bag, under the member claim: it re-reads the row and refuses
// unless it is still a zip (a jail that landed in the meantime is never
// shortened or re-attributed), moves the row and strips to the new marker,
// and restamps who, why and when, since a jail from the bag is a first
// sentence and not the bag's "merlin, rezippening, last Monday".
//
// onlyRezip refuses a mod's /zip as well (errNoLongerZipped): an automatic
// caller may not turn a mod's indefinite bag into a sentence that ends.
func (p *Plugin) sentenceFromZip(ctx context.Context, guildID, userID, marker string, releaseAt *time.Time, actor, reason string, onlyRezip bool) error {
	key := jailKey(guildID, userID)
	if !p.claim(key) {
		return errReleaseInProgress
	}
	defer p.unclaim(key)
	from, ok, err := p.store.GetJail(ctx, guildID, userID)
	if err != nil {
		return err
	}
	if !ok {
		return ErrNotJailed
	}
	if p.sentenceFor(guildID, from.JailRoleID) != zipSentence || (onlyRezip && !p.selfUnzippable(guildID, from)) {
		return errNoLongerZipped
	}
	t := jailTarget{userID: userID}
	member, err := p.ops(guildID).GetMember(core.ID(guildID), core.ID(userID))
	switch {
	case err == nil:
		t.roles = core.IDStrings(member.RoleIDs)
	case core.HasDiscordErrorCode(err, int(rest.JSONErrorCodeUnknownMember)):
		t.absent = true
	default:
		return err
	}
	if err := p.transferJailClaimed(ctx, guildID, t, from, marker, releaseAt); err != nil {
		return err
	}
	if err := p.store.RestampJail(ctx, guildID, userID, actor, reason, p.now()); err != nil {
		p.log.Error("roles: restamp a sentence from the bag", "guild", guildID, "user", userID, "err", err)
	}
	return nil
}

// retryAutomatic waits out a release in progress on the member (most
// likely their own /unzip) and tries the automatic jail again, so the
// sanction lands once they are out rather than being lost; err once the
// retries are spent.
func (p *Plugin) retryAutomatic(ctx context.Context, guildID, userID string, duration time.Duration, reason string, targetConsented bool, retries int, err error) error {
	if retries <= 0 {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-time.After(zipRetryWait):
	}
	return p.jailAutomatic(ctx, guildID, userID, duration, reason, targetConsented, retries-1)
}

func (p *Plugin) jailAutomatic(ctx context.Context, guildID, userID string, duration time.Duration, reason string, targetConsented bool, retries int) error {
	if p.zipBags(guildID).unknown {
		// A zip would read as an indefinite jail and the sanction be dropped
		// as "nothing to add" while reported as landed.
		return errZipUnknown
	}
	if duration <= 0 {
		return errors.New("roles: automatic jail needs a positive duration")
	}
	// Nothing waives the bootstrap carve-out, including the holder of that
	// identity opting themselves in. It is the operator's guaranteed way back
	// into every guild, and a consent flag that could disable it would make
	// "lock yourself out permanently" a thing a single command can do.
	if p.perms.IsBootstrapAdmin(userID) {
		return errors.New("roles: the bootstrap admin cannot be jailed automatically")
	}

	member, err := p.ops(guildID).GetMember(core.ID(guildID), core.ID(userID))
	if err != nil {
		return fmt.Errorf("roles: fetch member for automatic jail: %w", err)
	}
	// targetConsented is set only when the member has put themselves on the
	// caller's opt-in list, which is why it may skip a rank check that exists
	// to stop this bot being aimed at a guild's admin team. It is consent to
	// be moderated, not an authorization bypass: nothing but the target's own
	// prior choice can set it.
	if !targetConsented {
		if err := p.perms.CanModerate(guildID, nil, userID, core.IDStrings(member.RoleIDs)); err != nil {
			return fmt.Errorf("roles: automatic jail refused: %w", err)
		}
	}

	jailRoleID, err := p.resolveJailRole(guildID)
	if err != nil {
		return err
	}

	_, err = p.applyJail(ctx, guildID, jailRoleID, jailTarget{userID: userID, roles: core.IDStrings(member.RoleIDs)}, duration, core.ActorSystem, reason)
	if errors.Is(err, errReleaseInProgress) {
		return p.retryAutomatic(ctx, guildID, userID, duration, reason, targetConsented, retries, err)
	}
	if !errors.Is(err, ErrAlreadyJailed) {
		return err
	}

	// Already serving. Extend to the later of the two ends, never earlier.
	// Only release_at moves: the stored snapshot holds their real pre-jail
	// roles and is the only copy, so re-recording it now would capture the
	// marker role alone. Same reasoning as jailMany's redate branch.
	rec, ok, err := p.store.GetJail(ctx, guildID, userID)
	if err != nil {
		return fmt.Errorf("roles: read existing jail: %w", err)
	}
	if !ok {
		// Released in the gap between the insert losing its race and this
		// read. Nothing to extend, and re-jailing here would race the same
		// way again; the next offence will jail them cleanly.
		return nil
	}
	if p.sentenceFor(guildID, rec.JailRoleID) == zipSentence && !p.selfUnzippable(guildID, rec) {
		// A mod's /zip: indefinite, and the mod's to end. A timed jail from
		// it would hand every role back when it ran out. Said as an error,
		// so the caller doesn't record a jail that never landed.
		return errHandZipped
	}
	if p.sentenceFor(guildID, rec.JailRoleID) == zipSentence {
		// Zipped, which is not a sentence: this is the first one, from the
		// bag (script_zip.go). A zip is indefinite, so the check below would
		// otherwise leave them in it with nothing done.
		at := p.now().Add(duration)
		if err := p.sentenceFromZip(ctx, guildID, userID, jailRoleID, &at, core.ActorSystem, reason, true); err != nil {
			// /unzip is letting them out this moment (claim held, or the row
			// just went), or a mod's jail landed first (no longer a zip).
			// Either way the next pass sees what is there now: an ordinary
			// first jail, or a jail to extend, never one to shorten.
			if errors.Is(err, errReleaseInProgress) || errors.Is(err, ErrNotJailed) || errors.Is(err, errNoLongerZipped) {
				return p.retryAutomatic(ctx, guildID, userID, duration, reason, targetConsented, retries, err)
			}
			return err
		}
		p.publishJailed(ctx, guildID, userID, core.ActorSystem, reason, duration, &at)
		return nil
	}
	if rec.ReleaseAt == nil {
		// Indefinite already. Nothing an automatic escalation can add.
		return nil
	}
	releaseAt := p.now().Add(duration)
	if !releaseAt.After(*rec.ReleaseAt) {
		releaseAt = *rec.ReleaseAt
	}
	if p.sentenceFor(guildID, rec.JailRoleID) == vacationSentence {
		// On vacation (script_vacation.go). An automatic sanction is the
		// stricter sentence, so the trip ends and the nest takes over, for
		// the later of the two ends. Compared by sentence, not marker ID: a
		// jail marker the guild has since reconfigured is still a jail.
		effectiveEnd, err := p.transferJailWithDeadline(ctx, guildID, jailTarget{userID: userID, roles: core.IDStrings(member.RoleIDs)}, jailRoleID, &releaseAt, true)
		if err != nil {
			return err
		}
		to := p.sentenceFor(guildID, jailRoleID)
		p.publishTransferred(ctx, guildID, userID, core.ActorSystem, reason, p.sentenceFor(guildID, rec.JailRoleID), to, effectiveEnd)
		p.notifyMoved(ctx, guildID, userID, effectiveEnd, to, reason)
		p.announceMoved(ctx, guildID, "", []string{userID}, effectiveEnd, to)
		return nil
	}
	if releaseAt.Equal(*rec.ReleaseAt) {
		return nil
	}
	if err := p.redateJail(ctx, guildID, userID, &releaseAt, true); err != nil {
		return fmt.Errorf("roles: extend jail: %w", err)
	}
	p.publishResentenced(ctx, guildID, userID, core.ActorSystem, reason, duration)
	return nil
}

// Restricted reports whether userID's roles are on hold in guildID: a jail,
// a vacation or a zip, in effect or waiting for them to arrive. Role menus
// ask before handing anything out (rolemenus.Sentences), since a role given
// now would be one the release snapshot does not know about.
func (p *Plugin) Restricted(ctx context.Context, guildID, userID string) (bool, error) {
	_, ok, err := p.store.GetJail(ctx, guildID, userID)
	return ok, err
}
