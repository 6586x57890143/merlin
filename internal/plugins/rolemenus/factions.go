package rolemenus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
)

// What spec.MD section 7 asks of factions beyond picking one: membership
// on record even for those who held a faction before the menu existed
// (adoption), and dependent roles that go when what they depend on goes.
const (
	// maxAdoptScan bounds the member list adoption and restore walk: a
	// thousand a page, so a hundred pages at most.
	maxAdoptScan = 100_000
	// longWork bounds adopt and restore, which outlive the router's
	// 30-second dispatch context (a follow-up token lasts 15 minutes).
	longWork = 10 * time.Minute
	// maxRestore is how many roles one restore run gives back: a fraction
	// of the member.role.pick budget, so members can still pick while it
	// runs. A second run carries on where this one stopped.
	maxRestore = 500
	// requirementGrace is how long a lost requirement is given to come
	// back before what hung on it goes: a moderator adding a sub-role and
	// then its requirement, one click at a time, must not lose the first.
	requirementGrace = 5 * time.Second
	// stripBurst caps how many members a guild's lost requirements are
	// enforced on per stripWindow: deleting a requirement from everybody
	// at once must not empty the pick budget. The rest wait for their next
	// member update.
	stripBurst  = 30
	stripWindow = time.Minute
)

// guildBuckets counts events per guild per window.
type guildBuckets struct {
	mu sync.Mutex
	m  map[string]*bucket
}

// admit counts one event against guildID in b and says whether it is
// within burst per window.
func (p *Plugin) admit(b *guildBuckets, guildID string, burst int, window time.Duration) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.m == nil {
		b.m = map[string]*bucket{}
	}
	now := p.now()
	cur := b.m[guildID]
	if cur == nil || now.Sub(cur.start) >= window {
		cur = &bucket{start: now}
		b.m[guildID] = cur
	}
	cur.n++
	return cur.n <= burst
}

// adoptOnSight records a member who already holds exactly one option of a
// one-of menu as having picked it, the first time merlin sees them pick.
// Adopted rows switch without waiting: they never chose under a cooldown.
// Two or more is left alone here; the pick that follows resolves it.
func (p *Plugin) adoptOnSight(ctx context.Context, r pick) (Pick, bool) {
	var held []Option
	for _, o := range r.menu.Options {
		if holdsAll(r.roles, o.RoleIDs) {
			held = append(held, o)
		}
	}
	if len(held) != 1 {
		return Pick{}, false
	}
	rec := Pick{MenuID: r.menu.ID, UserID: r.userID, OptionKey: held[0].Key, PickedAt: p.now(), Adopted: true}
	if err := p.store.SetPick(ctx, r.guildID, rec); err != nil {
		p.log.Error("rolemenus: adopt", "menu", r.menu.ID, "user", r.userID, "err", err)
	}
	return rec, true
}

// longRun is ctx detached from the interaction's dispatch deadline and
// bounded by longWork, and false if key is already running: one bulk job
// per menu at a time, so a double click does not run it twice.
func (p *Plugin) longRun(ctx context.Context, key string) (context.Context, func(), bool) {
	if _, busy := p.busy.LoadOrStore(key, true); busy {
		return nil, nil, false
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), longWork)
	return ctx, func() { cancel(); p.busy.Delete(key) }, true
}

// members pages the guild's member list once, up to maxAdoptScan, and
// says whether it saw everybody.
func (p *Plugin) members(ctx context.Context, guildID string) ([]discord.Member, bool, error) {
	ops := p.ops(guildID)
	var out []discord.Member
	var after snowflake.ID
	for len(out) < maxAdoptScan {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		page, err := ops.GetMembers(core.ID(guildID), 1000, after)
		if err != nil {
			return nil, false, err
		}
		out = append(out, page...)
		if len(page) < 1000 {
			return out, true, nil
		}
		after = page[len(page)-1].User.ID
	}
	return out, false, nil
}

// adopt walks the guild's members once and records everyone who holds
// exactly one option of one-of menu id and has no record yet. Members
// holding more than one are named in one audit entry for a moderator to
// sort out, never stripped: they may well have been given both on purpose.
func (p *Plugin) adopt(ctx context.Context, ix *core.Ix, id int64) string {
	ctx, done, ok := p.longRun(ctx, fmt.Sprintf("adopt:%d", id))
	if !ok {
		return "✗ Already adopting on this menu; give it a minute."
	}
	defer done()
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if m.Mode != ModeOne {
		return "✗ Only a pick-one menu keeps a record to adopt into."
	}
	known, err := p.store.Picks(ctx, id)
	if err != nil {
		return "✗ Could not read the record: " + err.Error()
	}
	have := map[string]bool{}
	for _, k := range known {
		have[k.UserID] = true
	}
	all, complete, err := p.members(ctx, ix.GuildID)
	if err != nil {
		return "✗ Discord would not list the members (" + err.Error() + "). This needs the Server Members intent."
	}
	adopted := map[string]string{}
	var conflicts []string
	for _, mem := range all {
		uid := mem.User.ID.String()
		if mem.User.Bot || have[uid] {
			continue
		}
		roles := core.IDStrings(mem.RoleIDs)
		var held []Option
		for _, o := range m.Options {
			if holdsAll(roles, o.RoleIDs) {
				held = append(held, o)
			}
		}
		switch len(held) {
		case 0:
		case 1:
			adopted[uid] = held[0].Key
		default:
			conflicts = append(conflicts, uid)
		}
	}
	n, err := p.store.AdoptPicks(ctx, ix.GuildID, id, adopted, p.now())
	if err != nil {
		return "✗ Could not record them: " + err.Error()
	}
	fields := fmt.Sprintf("menu=%s adopted=%d conflicts=%d", quote(m.Name), n, len(conflicts))
	if len(conflicts) > 0 {
		shown := conflicts[:min(len(conflicts), 20)]
		fields += " users=[" + core.MentionUsers(shown) + "]"
	}
	p.auditConfig(ctx, ix, "rolemenus.adopted", fields)
	note := fmt.Sprintf("✓ Recorded %d %s already holding one.", n, plural(n, "member"))
	if len(conflicts) > 0 {
		note += fmt.Sprintf(" %d hold more than one; they are named in the audit log and left as they are until they pick.", len(conflicts))
	}
	if !complete {
		note += fmt.Sprintf(" Only the first %d members were looked at.", maxAdoptScan)
	}
	return note
}

// HandleMemberUpdate is a member update: a member through screening gets
// the newcomer nudge, and menu roles whose requirement is gone go, on
// menus that ask for it (Spec.Strict): a faction's own sub-roles once the
// faction is gone. Only roles some menu hands out are ever touched, and
// only those no menu would still let the member keep. Needs GUILD_MEMBERS,
// which is what delivers the event.
//
// Runs on every member update in the guild, so the common case (nothing
// to take) is answered from memory with no call anywhere. Anything to take
// waits requirementGrace and is then re-derived from the member as Discord
// has them, under the member's lock.
func (p *Plugin) HandleMemberUpdate(ctx context.Context, guildID, userID string, roles []string, pending bool) {
	if !pending {
		p.passedScreening(ctx, guildID, userID, roles)
	}
	if len(p.unmetFor(guildID, roles)) == 0 {
		return
	}
	key := guildID + ":" + userID
	if _, waiting := p.enforcing.LoadOrStore(key, true); waiting {
		return
	}
	p.afterFunc(requirementGrace, func() {
		p.enforcing.Delete(key)
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Minute)
		defer cancel()
		p.enforceRequirements(ctx, guildID, userID)
	})
}

// unmetFor is unmet over guildID's strict menus, from memory.
func (p *Plugin) unmetFor(guildID string, roles []string) []string {
	p.mu.RLock()
	menus := make([]Menu, 0, len(p.menus[guildID]))
	strict := false
	for _, m := range p.menus[guildID] {
		menus = append(menus, m)
		strict = strict || enforced(m)
	}
	p.mu.RUnlock()
	if !strict {
		return nil
	}
	return unmet(menus, roles, func(id string) bool { return p.roleExists == nil || p.roleExists(guildID, id) })
}

func (p *Plugin) enforceRequirements(ctx context.Context, guildID, userID string) {
	if !p.settings.PluginEnabled(guildID, p.Name()) {
		return
	}
	defer p.lockMember(guildID, userID)()
	ops := p.ops(guildID)
	mem, err := ops.GetMember(core.ID(guildID), core.ID(userID))
	if err != nil {
		return // gone, or Discord would not say: nothing to enforce
	}
	take := p.unmetFor(guildID, core.IDStrings(mem.RoleIDs))
	if len(take) == 0 {
		return
	}
	if p.sentences != nil {
		// A jail's strip is itself a member update; what it took comes back
		// whole at release, so a member on hold is never touched here.
		if held, err := p.sentences.Restricted(ctx, guildID, userID); err != nil || held {
			return
		}
	}
	if !p.admit(&p.strips, guildID, stripBurst, stripWindow) {
		p.log.Warn("rolemenus: requirement enforcement paused for a burst", "guild", guildID)
		return
	}
	var taken []string
	for _, id := range take {
		if err := p.pickable(guildID, id); err != nil {
			continue
		}
		if err := ops.RemovePickedRole(core.ID(guildID), core.ID(userID), core.ID(id)); err != nil {
			p.log.Info("rolemenus: take unmet role", "guild", guildID, "user", userID, "role", id, "err", err)
			continue
		}
		taken = append(taken, id)
	}
	if len(taken) == 0 {
		return
	}
	p.leaveTaken(ctx, guildID, userID, taken)
	if err := p.audit.Record(ctx, guildID, core.ActorSystem, "rolemenus.requirement_lost", "",
		"user="+core.MentionUser(userID)+" roles=["+core.MentionRoles(taken)+"]"); err != nil {
		p.log.Error("rolemenus: audit", "guild", guildID, "err", err)
	}
}

// leaveTaken marks the member as having left any one-of option whose roles
// were just taken, so the record (and a later restore) agrees with Discord.
func (p *Plugin) leaveTaken(ctx context.Context, guildID, userID string, taken []string) {
	p.mu.RLock()
	var menus []Menu
	for _, m := range p.menus[guildID] {
		if m.Mode == ModeOne {
			menus = append(menus, m)
		}
	}
	p.mu.RUnlock()
	for _, m := range menus {
		rec, ok, err := p.store.Pick(ctx, m.ID, userID)
		if err != nil || !ok || rec.OptionKey == "" {
			continue
		}
		if o, ok := m.Option(rec.OptionKey); ok && holdsAny(taken, o.RoleIDs) {
			rec.OptionKey = ""
			if err := p.store.SetPick(ctx, guildID, rec); err != nil {
				p.log.Error("rolemenus: record left", "menu", m.ID, "user", userID, "err", err)
			}
		}
	}
}

// enforced is whether m takes roles back on a lost requirement.
func enforced(m Menu) bool { return m.Strict && m.Posted() }

// unmet is the roles in held that some enforced menu hands out only behind
// a requirement held no longer meets, and that no option (on any menu)
// whose requirements are met also hands out. A requirement naming a role that no longer
// exists counts as met: a deleted role is pruned from the menus
// (HandleRoleDeleted), and until then it must not strip anyone.
func unmet(menus []Menu, held []string, exists func(string) bool) []string {
	has := func(id string) bool { return slices.Contains(held, id) || !exists(id) }
	justified := map[string]bool{}
	var suspect []string
	for _, m := range menus {
		menuOK := len(m.Requires) == 0 || slices.ContainsFunc(m.Requires, has)
		for _, o := range m.Options {
			ok := menuOK && (o.Requires == "" || has(o.Requires))
			for _, id := range o.RoleIDs {
				switch {
				case ok:
					justified[id] = true
				case enforced(m) && slices.Contains(held, id) && !slices.Contains(suspect, id):
					suspect = append(suspect, id)
				}
			}
		}
	}
	var out []string
	for _, id := range suspect {
		if !justified[id] {
			out = append(out, id)
		}
	}
	slices.Sort(out)
	return out
}

// restore gives members on record on one-of menu id the roles of the
// option they picked, where they are missing and they still meet its
// requirements: the way back after a role was wiped or recreated. Members
// gone or on hold are skipped; at most maxRestore roles a run.
func (p *Plugin) restore(ctx context.Context, ix *core.Ix, id int64) string {
	ctx, done, ok := p.longRun(ctx, fmt.Sprintf("restore:%d", id))
	if !ok {
		return "✗ Already giving roles back on this menu; give it a minute."
	}
	defer done()
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	picks, err := p.store.Picks(ctx, id)
	if err != nil {
		return "✗ Could not read the record: " + err.Error()
	}
	for _, o := range m.Options {
		for _, r := range o.RoleIDs {
			if err := p.pickable(ix.GuildID, r); err != nil {
				return "✗ " + core.MentionRole(r) + " can't be handed out: " + err.Error()
			}
		}
	}
	all, _, err := p.members(ctx, ix.GuildID)
	if err != nil {
		return "✗ Discord would not list the members (" + err.Error() + "). This needs the Server Members intent."
	}
	byID := make(map[string][]string, len(all))
	for _, mem := range all {
		byID[mem.User.ID.String()] = core.IDStrings(mem.RoleIDs)
	}
	given, members, skipped, left := 0, 0, 0, 0
	for _, pk := range picks {
		o, ok := m.Option(pk.OptionKey)
		if !ok {
			continue
		}
		roles, here := byID[pk.UserID]
		if !here || (len(m.Requires) > 0 && !holdsAny(roles, m.Requires)) || (o.Requires != "" && !slices.Contains(roles, o.Requires)) {
			skipped++
			continue
		}
		var missing []string
		for _, r := range o.RoleIDs {
			if !slices.Contains(roles, r) {
				missing = append(missing, r)
			}
		}
		if len(missing) == 0 {
			continue
		}
		if given+len(missing) > maxRestore {
			left++
			continue
		}
		n, err := p.restoreOne(ctx, ix.GuildID, m, pk)
		given += n
		switch {
		case err != nil:
			return fmt.Sprintf("✗ Stopped after %d %s: %v", given, plural(given, "role"), err)
		case n > 0:
			members++
		default:
			skipped++
		}
	}
	p.auditConfig(ctx, ix, "rolemenus.restored", fmt.Sprintf("menu=%s members=%d roles=%d skipped=%d", quote(m.Name), members, given, skipped))
	note := fmt.Sprintf("✓ Gave %d %s back to %d %s; %d skipped (gone, on hold, or no longer meeting a requirement).",
		given, plural(given, "role"), members, plural(members, "member"), skipped)
	if left > 0 {
		note += fmt.Sprintf(" %d more are waiting: run it again in a while.", left)
	}
	return note
}

// restoreOne gives one member their recorded option's missing roles,
// under their lock and from their record and roles as they are now: a
// member who switched since the run began keeps what they switched to.
func (p *Plugin) restoreOne(ctx context.Context, guildID string, m Menu, pk Pick) (int, error) {
	defer p.lockMember(guildID, pk.UserID)()
	cur, ok, err := p.store.Pick(ctx, m.ID, pk.UserID)
	if err != nil || !ok || cur.OptionKey != pk.OptionKey {
		return 0, nil
	}
	o, _ := m.Option(cur.OptionKey)
	if p.sentences != nil {
		if held, err := p.sentences.Restricted(ctx, guildID, pk.UserID); err != nil || held {
			return 0, nil
		}
	}
	ops := p.ops(guildID)
	mem, err := ops.GetMember(core.ID(guildID), core.ID(pk.UserID))
	if err != nil {
		return 0, nil
	}
	roles := core.IDStrings(mem.RoleIDs)
	given := 0
	for _, r := range o.RoleIDs {
		if slices.Contains(roles, r) {
			continue
		}
		if err := ops.AddPickedRole(core.ID(guildID), core.ID(pk.UserID), core.ID(r)); err != nil {
			return given, err
		}
		given++
	}
	return given, nil
}

// trimLabel is an option's label for an autocomplete choice.
func trimLabel(s string) string { return strings.TrimSpace(clip(s, 100)) }
