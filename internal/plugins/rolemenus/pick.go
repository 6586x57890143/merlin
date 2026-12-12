package rolemenus

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// how is what a pick asks for. A button or a dropdown toggles; a reaction
// says outright whether it is being added or taken away.
type how int

const (
	howToggle how = iota
	howAdd
	howRemove
)

// pick is one member's request on one menu.
type pick struct {
	guildID, userID string
	// roles is what the member holds now, from the interaction or the
	// reaction event: no REST call to find out.
	roles []string
	menu  Menu
	keys  []string
	how   how
	// actor is a moderator moving somebody (/rolemenus move), "" for the
	// member picking for themselves. A moderator's move skips the throttle
	// and the cooldown, and keeps the member's cooldown clock as it was;
	// requirements still hold (a strict menu would take the role straight
	// back), and so does everything else.
	actor string
}

// outcome is what a pick did. key is the voiced line to answer with;
// added and removed what changed; err a Discord failure part way.
type outcome struct {
	key            voice.Key
	vars           map[string]string
	added, removed []string
	err            error
	// joined is the option a one-of pick swapped in, left the option it
	// took out, for the audit line and the reaction path.
	joined, left []Option
}

// refused is whether nothing was attempted.
func (o outcome) refused() bool {
	return o.key != voice.KeyRoleMenuChanged && o.key != voice.KeyRoleMenuUnchanged
}

// apply is the one path every pick takes, buttons, dropdowns and reactions
// alike. It refuses whole or acts whole: a pick is never half allowed.
func (p *Plugin) apply(ctx context.Context, r pick) outcome {
	defer p.lockMember(r.guildID, r.userID)()
	if r.actor == "" && !p.allow(r.guildID, r.userID) {
		return outcome{key: voice.KeyRoleMenuSlow}
	}
	if p.sentences != nil {
		held, err := p.sentences.Restricted(ctx, r.guildID, r.userID)
		if err != nil {
			// Failing closed: a member who might be jailed gets nothing.
			p.log.Error("rolemenus: read restrictions", "guild", r.guildID, "user", r.userID, "err", err)
			return outcome{key: voice.KeyRoleMenuRestricted}
		}
		if held {
			return outcome{key: voice.KeyRoleMenuRestricted}
		}
	}
	m := r.menu
	has := func(o Option) bool { return holdsAll(r.roles, o.RoleIDs) }
	// otherHeld is a one-of member holding a second option besides o: what
	// a swap that failed half way leaves behind.
	otherHeld := func(o Option) bool {
		return slices.ContainsFunc(m.Options, func(x Option) bool { return x.Key != o.Key && holdsAny(r.roles, x.RoleIDs) })
	}
	var adds, drops []Option
	for _, key := range r.keys {
		o, ok := m.Option(key)
		if !ok {
			continue // a stale card naming an option since removed
		}
		switch {
		case m.Mode == ModeOne && r.how != howRemove && has(o) && otherHeld(o):
			// Picking the one already held while holding another finishes
			// the swap instead of leaving: the retry after a half-failed
			// switch must not take away the new faction.
			adds = append(adds, o)
		case r.how == howAdd || (r.how == howToggle && !has(o)):
			if !has(o) {
				adds = append(adds, o)
			}
		case m.Mode != ModeAddOnly && has(o):
			drops = append(drops, o)
		}
	}
	if m.Mode == ModeOne && len(adds) > 1 {
		adds = adds[:1]
	}
	// The menu's requirement gates adding only: a member who lost it can
	// still take the menu's roles off.
	if len(adds) > 0 && len(m.Requires) > 0 && !holdsAny(r.roles, m.Requires) {
		return outcome{key: voice.KeyRoleMenuNeeds, vars: map[string]string{"roles": mentionsOr(m.Requires)}}
	}
	for _, o := range adds {
		if o.Requires != "" && !slices.Contains(r.roles, o.Requires) {
			return outcome{key: voice.KeyRoleMenuNeeds, vars: map[string]string{"roles": core.MentionRole(o.Requires)}}
		}
	}

	var last Pick
	var hasLast bool
	if m.Mode == ModeOne {
		var err error
		if last, hasLast, err = p.store.Pick(ctx, m.ID, r.userID); err != nil {
			p.log.Error("rolemenus: read pick", "menu", m.ID, "user", r.userID, "err", err)
			return outcome{key: voice.KeyRoleMenuRefused}
		}
		if !hasLast {
			last, hasLast = p.adoptOnSight(ctx, r)
		}
		if len(adds) == 1 {
			// Swapping in means every other option goes, held whole or in
			// part: one is one.
			drops = drops[:0]
			for _, o := range m.Options {
				if o.Key != adds[0].Key && holdsAny(r.roles, o.RoleIDs) {
					drops = append(drops, o)
				}
			}
			// A row left empty by leaving still holds the time of the last
			// pick, so leaving and picking again, the same option or
			// another, waits out the same window: leaving never resets it.
			// Finishing a swap already half made (the option is held) is
			// not a new switch either.
			if cd := m.Cooldown(); r.actor == "" && cd > 0 && hasLast && !last.Adopted && last.OptionKey != adds[0].Key && !has(adds[0]) {
				if until := last.PickedAt.Add(cd); p.now().Before(until) {
					return outcome{key: voice.KeyRoleMenuCooldown, vars: map[string]string{"when": fmt.Sprintf("<t:%d:R>", until.Unix())}}
				}
			}
		}
	} else if m.MaxPicks > 0 && len(adds) > 0 {
		held := 0
		for _, o := range m.Options {
			if has(o) {
				held++
			}
		}
		if held-len(drops)+len(adds) > m.MaxPicks {
			return outcome{key: voice.KeyRoleMenuFull, vars: map[string]string{"max": fmt.Sprint(m.MaxPicks)}}
		}
	}
	if len(adds) == 0 && len(drops) == 0 {
		return outcome{key: voice.KeyRoleMenuUnchanged}
	}

	// Roles an option still held or being added hands out stay, so two
	// options sharing a role do not take it from each other.
	keep := map[string]bool{}
	for _, o := range m.Options {
		if (has(o) && !containsOption(drops, o.Key)) || containsOption(adds, o.Key) {
			for _, id := range o.RoleIDs {
				keep[id] = true
			}
		}
	}
	var give, take []string
	for _, o := range adds {
		for _, id := range o.RoleIDs {
			if !slices.Contains(r.roles, id) && !slices.Contains(give, id) {
				give = append(give, id)
			}
		}
	}
	for _, o := range drops {
		for _, id := range o.RoleIDs {
			if slices.Contains(r.roles, id) && !keep[id] && !slices.Contains(take, id) {
				take = append(take, id)
			}
		}
	}
	// Checked at the moment of the pick, not when the menu was built: a
	// role edited since into a moderator's is never handed out, nor taken
	// from anyone by a menu.
	for _, id := range append(slices.Clone(give), take...) {
		if err := p.pickable(r.guildID, id); err != nil {
			p.log.Warn("rolemenus: role refused", "guild", r.guildID, "menu", m.ID, "role", id, "err", err)
			return outcome{key: voice.KeyRoleMenuRefused}
		}
	}

	// The one-of record is written before any role moves: a pick whose
	// record cannot be kept would let the next switch skip the cooldown,
	// so it is refused like an unreadable one.
	var rec Pick
	if m.Mode == ModeOne {
		rec = pickRecord(r, adds, last, hasLast, p.now())
		if err := p.store.SetPick(ctx, r.guildID, rec); err != nil {
			p.log.Error("rolemenus: record pick", "menu", m.ID, "user", r.userID, "err", err)
			return outcome{key: voice.KeyRoleMenuRefused}
		}
	}

	out := outcome{key: voice.KeyRoleMenuChanged, joined: adds, left: drops}
	ops := p.ops(r.guildID)
	g, u := core.ID(r.guildID), core.ID(r.userID)
	// New first: a one-of swap that fails half way leaves the member with
	// both for a moment, never with neither.
	for _, id := range give {
		if err := ops.AddPickedRole(g, u, core.ID(id)); err != nil {
			out.err = err
			break
		}
		out.added = append(out.added, id)
	}
	if out.err == nil {
		for _, id := range take {
			if err := ops.RemovePickedRole(g, u, core.ID(id)); err != nil {
				out.err = err
				break
			}
			out.removed = append(out.removed, id)
		}
	}
	if m.Mode == ModeOne {
		switch {
		case out.err == nil:
			p.auditPick(ctx, r, adds, drops)
		case len(out.added) == 0:
			// Nothing landed: the record goes back to what it was.
			p.restorePick(ctx, r, last, hasLast)
		}
	}
	return out
}

// pickRecord is the one-of row (spec.MD section 7) after a pick of adds,
// none meaning leaving. Leaving keeps the row's time, so leaving and
// picking another is still a switch inside the cooldown.
func pickRecord(r pick, adds []Option, last Pick, hasLast bool, now time.Time) Pick {
	rec := Pick{MenuID: r.menu.ID, UserID: r.userID, PickedAt: now}
	switch {
	case len(adds) == 1:
		rec.OptionKey = adds[0].Key
		if r.actor != "" {
			// A moderator's fix does not put the member under a fresh
			// cooldown: their clock stays, or they switch freely once.
			rec.PickedAt, rec.Adopted = last.PickedAt, last.Adopted || !hasLast
		}
	case hasLast:
		rec.PickedAt, rec.Adopted = last.PickedAt, last.Adopted
	}
	return rec
}

func (p *Plugin) restorePick(ctx context.Context, r pick, last Pick, hasLast bool) {
	var err error
	if hasLast {
		err = p.store.SetPick(ctx, r.guildID, last)
	} else {
		err = p.store.DeletePick(ctx, r.menu.ID, r.userID)
	}
	if err != nil {
		p.log.Error("rolemenus: restore pick", "menu", r.menu.ID, "user", r.userID, "err", err)
	}
}

// auditPick records a one-of move.
func (p *Plugin) auditPick(ctx context.Context, r pick, adds, drops []Option) {
	action := "rolemenus.left"
	if len(adds) == 1 {
		action = "rolemenus.joined"
		if len(drops) > 0 {
			action = "rolemenus.switched"
		}
	}
	fields := []string{"user=" + core.MentionUser(r.userID), "menu=" + quote(r.menu.Name)}
	if len(adds) == 1 {
		fields = append(fields, "to="+quote(adds[0].Label))
	}
	if len(drops) > 0 {
		fields = append(fields, "from="+quote(labels(drops)))
	}
	// Recorded as merlin's (or the moderator's who moved them), naming the
	// member: runs of one actor batch into one card, so a crowd joining
	// after an announcement is a handful of cards rather than one each.
	actor := core.ActorSystem
	if r.actor != "" {
		actor = r.actor
	}
	if err := p.audit.Record(ctx, r.guildID, actor, action, "", strings.Join(fields, " ")); err != nil {
		p.log.Error("rolemenus: audit pick", "guild", r.guildID, "err", err)
	}
}

// answer is an outcome as a member reads it: merlin's line, then the roles
// that moved, which she lists herself.
func (p *Plugin) answer(ctx context.Context, guildID string, o outcome) string {
	line := p.voice.Line(ctx, guildID, o.key, o.vars)
	var b strings.Builder
	b.WriteString(line)
	if len(o.added) > 0 {
		b.WriteString("\n+ " + core.MentionRoles(o.added))
	}
	if len(o.removed) > 0 {
		b.WriteString("\n- " + core.MentionRoles(o.removed))
	}
	if o.err != nil {
		b.WriteString("\n-# Discord refused part of that, so it stopped there. Try again in a moment.")
	}
	return b.String()
}

func holdsAll(have, want []string) bool {
	for _, id := range want {
		if !slices.Contains(have, id) {
			return false
		}
	}
	return len(want) > 0
}

func holdsAny(have, want []string) bool {
	for _, id := range want {
		if slices.Contains(have, id) {
			return true
		}
	}
	return false
}

func containsOption(opts []Option, key string) bool {
	return slices.ContainsFunc(opts, func(o Option) bool { return o.Key == key })
}

func labels(opts []Option) string {
	out := make([]string, len(opts))
	for i, o := range opts {
		out[i] = o.Label
	}
	return strings.Join(out, ", ")
}

// mentionsOr is role mentions joined with "or", for a requirement any one
// of which will do.
func mentionsOr(ids []string) string {
	out := make([]string, len(ids))
	for i, id := range ids {
		out[i] = core.MentionRole(id)
	}
	return strings.Join(out, " or ")
}

// quote wraps an audit value that may hold spaces.
func quote(s string) string { return fmt.Sprintf("%q", s) }
