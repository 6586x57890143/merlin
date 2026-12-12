package rolemenus

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
)

// What spec.MD section 7 asks of factions beyond picking one: membership
// on record even for those who held a faction before the menu existed
// (adoption), and dependent roles that go when what they depend on goes.

// maxAdoptScan bounds the member list a bulk adoption walks: a thousand a
// page, so a hundred pages at most.
const maxAdoptScan = 100_000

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

// adopt walks the guild's members once and records everyone who holds
// exactly one option of one-of menu id and has no record yet. Members
// holding more than one are named in one audit entry for a moderator to
// sort out, never stripped: they may well have been given both on purpose.
func (p *Plugin) adopt(ctx context.Context, ix *core.Ix, id int64) string {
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
	ops := p.ops(ix.GuildID)
	adopted := map[string]string{}
	var conflicts []string
	var after snowflake.ID
	for scanned := 0; scanned < maxAdoptScan; {
		page, err := ops.GetMembers(core.ID(ix.GuildID), 1000, after)
		if err != nil {
			return "✗ Discord would not list the members (" + err.Error() + "). This needs the Server Members intent."
		}
		for _, mem := range page {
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
		scanned += len(page)
		if len(page) < 1000 {
			break
		}
		after = page[len(page)-1].User.ID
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
	return note
}

// HandleMemberUpdate takes away menu roles whose requirement a member no
// longer meets: a faction's own sub-roles once the faction is gone. Only
// roles some menu hands out are ever touched, and only those no menu would
// still let the member keep. Needs GUILD_MEMBERS, which is what delivers
// the event; without it requirements are checked only at the next pick.
//
// Runs on every member update in the guild, so the common case (nothing
// to take) is answered from memory with no call anywhere.
func (p *Plugin) HandleMemberUpdate(ctx context.Context, guildID, userID string, roles []string) {
	p.mu.RLock()
	menus := make([]Menu, 0, len(p.menus[guildID]))
	for _, m := range p.menus[guildID] {
		menus = append(menus, m)
	}
	p.mu.RUnlock()
	exists := func(string) bool { return true }
	if p.roleExists != nil {
		exists = func(id string) bool { return p.roleExists(guildID, id) }
	}
	take := unmet(menus, roles, exists)
	if len(take) == 0 || !p.settings.PluginEnabled(guildID, p.Name()) {
		return
	}
	if p.sentences != nil {
		// A jail's strip is itself a member update; what it took comes back
		// whole at release, so a member on hold is never touched here.
		if held, err := p.sentences.Restricted(ctx, guildID, userID); err != nil || held {
			return
		}
	}
	defer p.lockMember(guildID, userID)()
	ops := p.ops(guildID)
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
	if err := p.audit.Record(ctx, guildID, core.ActorSystem, "rolemenus.requirement_lost", "",
		"user="+core.MentionUser(userID)+" roles=["+core.MentionRoles(taken)+"]"); err != nil {
		p.log.Error("rolemenus: audit", "guild", guildID, "err", err)
	}
}

// unmet is the roles in held that some menu hands out only behind a
// requirement held no longer meets, and that no option whose requirements
// are met also hands out. A requirement naming a role that no longer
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
				case slices.Contains(held, id) && !slices.Contains(suspect, id):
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

// restore gives every member on record on one-of menu id the roles of the
// option they picked, where they are missing: the way back after a role
// was wiped or recreated. Members gone or on hold are skipped.
func (p *Plugin) restore(ctx context.Context, ix *core.Ix, id int64) string {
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
	ops := p.ops(ix.GuildID)
	given, members, skipped := 0, 0, 0
	for _, pk := range picks {
		o, ok := m.Option(pk.OptionKey)
		if !ok {
			continue
		}
		mem, err := ops.GetMember(core.ID(ix.GuildID), core.ID(pk.UserID))
		if err != nil {
			skipped++
			continue
		}
		if p.sentences != nil {
			if held, err := p.sentences.Restricted(ctx, ix.GuildID, pk.UserID); err != nil || held {
				skipped++
				continue
			}
		}
		roles := core.IDStrings(mem.RoleIDs)
		touched := false
		for _, r := range o.RoleIDs {
			if slices.Contains(roles, r) {
				continue
			}
			if err := ops.AddPickedRole(core.ID(ix.GuildID), core.ID(pk.UserID), core.ID(r)); err != nil {
				return fmt.Sprintf("✗ Stopped after %d %s: %v", given, plural(given, "role"), err)
			}
			given++
			touched = true
		}
		if touched {
			members++
		}
	}
	p.auditConfig(ctx, ix, "rolemenus.restored", fmt.Sprintf("menu=%s members=%d roles=%d skipped=%d", quote(m.Name), members, given, skipped))
	return fmt.Sprintf("✓ Gave %d %s back to %d %s; %d skipped (gone, or on hold).", given, plural(given, "role"), members, plural(members, "member"), skipped)
}

// trimLabel is an option's label for an autocomplete choice.
func trimLabel(s string) string { return strings.TrimSpace(clip(s, 100)) }
