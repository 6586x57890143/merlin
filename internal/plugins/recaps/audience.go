package recaps

import (
	"slices"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// Who may read what, worked out the way Discord does it: a member's roles'
// permissions together, Administrator sees everything, then the channel's
// overwrites for @everyone, for their roles (every deny, then every allow)
// and for them.
//
// A recap is read by whoever can see the channel it is posted in, so a
// channel may go into one only if every one of those people can read it
// too. That can't be checked member by member, so it is checked for every
// kind of member the guild's roles and the two channels' overwrites tell
// apart: someone with no role or the member role, holding any one or two of
// the roles that matter, or named by an overwrite themselves. A role matters
// if an overwrite on either channel names it, or if it grants viewing or
// history at guild level; roles that only grant those the same way behave
// the same, so one of each kind stands for the rest. Unsure is no.

const (
	// readPerms is reading a channel's history, which a source needs.
	readPerms = discord.PermissionViewChannel | discord.PermissionReadMessageHistory
	// seePerms is seeing a message as it is posted, which is all a reader
	// of the recap needs.
	seePerms = discord.PermissionViewChannel
	// granting is what makes a role matter without any overwrite.
	granting = readPerms | discord.PermissionAdministrator
)

type access struct {
	everyone, member snowflake.ID
	perms            map[snowflake.ID]discord.Permissions
	// kinds are the roles that grant granting bits at guild level, other
	// than @everyone and the member role, by what they grant.
	kinds map[discord.Permissions][]snowflake.ID
}

func newAccess(guildID, member snowflake.ID, roles []discord.Role) access {
	a := access{everyone: guildID, member: member, perms: make(map[snowflake.ID]discord.Permissions, len(roles)),
		kinds: map[discord.Permissions][]snowflake.ID{}}
	for _, r := range roles {
		a.perms[r.ID] = r.Permissions
		if k := r.Permissions & granting; k != 0 && r.ID != guildID && r.ID != member {
			a.kinds[k] = append(a.kinds[k], r.ID)
		}
	}
	if _, ok := a.perms[member]; !ok {
		a.member = 0
	}
	return a
}

// who is one kind of member: roles beyond @everyone, and their own ID
// where an overwrite names them.
type who struct {
	roles []snowflake.ID
	user  snowflake.ID
}

// has is whether w holds every bit of need in ch.
func (a access) has(ch discord.GuildChannel, w who, need discord.Permissions) bool {
	if ch == nil {
		return false
	}
	perms := a.perms[a.everyone]
	for _, r := range w.roles {
		perms |= a.perms[r]
	}
	if perms.Has(discord.PermissionAdministrator) {
		return true
	}
	ows := ch.PermissionOverwrites()
	if ow, ok := ows.Role(a.everyone); ok {
		perms = perms&^ow.Deny | ow.Allow
	}
	var deny, allow discord.Permissions
	for _, r := range w.roles {
		if ow, ok := ows.Role(r); ok {
			deny, allow = deny|ow.Deny, allow|ow.Allow
		}
	}
	perms = perms&^deny | allow
	if w.user != 0 {
		if ow, ok := ows.Member(w.user); ok {
			perms = perms&^ow.Deny | ow.Allow
		}
	}
	return perms&need == need
}

// bases are an ordinary member without and with the member role.
func (a access) bases() []who {
	out := []who{{}}
	if a.member != 0 {
		out = append(out, who{roles: []snowflake.ID{a.member}})
	}
	return out
}

// ordinary is whether an ordinary member, with or without the member role,
// can read ch.
func (a access) ordinary(ch discord.GuildChannel) bool {
	for _, w := range a.bases() {
		if a.has(ch, w, readPerms) {
			return true
		}
	}
	return false
}

// within is whether everyone who can see dest can read src.
//
// ponytail: members holding three or more of the roles that matter at once
// are not tried; pairs cover an allow from one and a deny from another,
// which is the shape that leaks. Trying every subset is the upgrade.
func (a access) within(dest, src discord.GuildChannel) bool {
	if dest == nil || src == nil {
		return false
	}
	var roles, users []snowflake.ID
	for _, ch := range []discord.GuildChannel{dest, src} {
		for _, ow := range ch.PermissionOverwrites() {
			switch o := ow.(type) {
			case discord.RolePermissionOverwrite:
				if o.RoleID != a.everyone && o.RoleID != a.member && !slices.Contains(roles, o.RoleID) {
					roles = append(roles, o.RoleID)
				}
			case discord.MemberPermissionOverwrite:
				if !slices.Contains(users, o.UserID) {
					users = append(users, o.UserID)
				}
			}
		}
	}
	// Roles named above behave by their overwrites; of the rest, those that
	// grant alike behave alike, so one of each kind stands in.
	for _, ids := range a.kinds {
		if i := slices.IndexFunc(ids, func(id snowflake.ID) bool { return !slices.Contains(roles, id) }); i >= 0 {
			roles = append(roles, ids[i])
		}
	}
	try := func(w who) bool { return !a.has(dest, w, seePerms) || a.has(src, w, readPerms) }
	for _, b := range a.bases() {
		with := func(extra ...snowflake.ID) who {
			return who{roles: append(slices.Clone(b.roles), extra...)}
		}
		if !try(b) {
			return false
		}
		for i, r := range roles {
			if !try(with(r)) {
				return false
			}
			for _, s := range roles[i+1:] {
				if !try(with(r, s)) {
					return false
				}
			}
		}
		// A member named by an overwrite, alone and with each role: an allow
		// on them and a deny on one of their roles is the same leak.
		for _, u := range users {
			for _, extra := range append([][]snowflake.ID{nil}, singles(roles)...) {
				w := with(extra...)
				w.user = u
				if !try(w) {
					return false
				}
			}
		}
	}
	return true
}

func singles(ids []snowflake.ID) [][]snowflake.ID {
	out := make([][]snowflake.ID, len(ids))
	for i, id := range ids {
		out[i] = []snowflake.ID{id}
	}
	return out
}
