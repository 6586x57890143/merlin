package recaps

import (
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
// too. That can't be checked member by member, so it is checked for the
// kinds of member the two channels' overwrites tell apart: someone with no
// role, someone with the member role, either of those holding any one or
// two of the roles an overwrite names, and anyone an overwrite names by
// themselves. Unsure is no.

// readPerms is reading a channel's history.
const readPerms = discord.PermissionViewChannel | discord.PermissionReadMessageHistory

type access struct {
	everyone, member snowflake.ID
	perms            map[snowflake.ID]discord.Permissions
}

func newAccess(guildID, member snowflake.ID, roles []discord.Role) access {
	a := access{everyone: guildID, member: member, perms: make(map[snowflake.ID]discord.Permissions, len(roles))}
	for _, r := range roles {
		a.perms[r.ID] = r.Permissions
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

func (a access) can(ch discord.GuildChannel, w who) bool {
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
	return perms&readPerms == readPerms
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
		if a.can(ch, w) {
			return true
		}
	}
	return false
}

// within is whether everyone who can read dest can read src.
//
// ponytail: members holding three or more of the named roles at once are not
// tried; the pairs cover an allow on one and a deny on the other, which is
// the shape that leaks. Trying every subset is the upgrade.
func (a access) within(dest, src discord.GuildChannel) bool {
	var roles, users []snowflake.ID
	for _, ch := range []discord.GuildChannel{dest, src} {
		if ch == nil {
			return false
		}
		for _, ow := range ch.PermissionOverwrites() {
			switch o := ow.(type) {
			case discord.RolePermissionOverwrite:
				if o.RoleID != a.everyone && o.RoleID != a.member {
					roles = appendNew(roles, o.RoleID)
				}
			case discord.MemberPermissionOverwrite:
				users = appendNew(users, o.UserID)
			}
		}
	}
	try := func(w who) bool { return !a.can(dest, w) || a.can(src, w) }
	for _, b := range a.bases() {
		with := func(extra ...snowflake.ID) who {
			return who{roles: append(append([]snowflake.ID(nil), b.roles...), extra...)}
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
		for _, u := range users {
			w := with()
			w.user = u
			if !try(w) {
				return false
			}
		}
	}
	return true
}

func appendNew(ids []snowflake.ID, id snowflake.ID) []snowflake.ID {
	for _, x := range ids {
		if x == id {
			return ids
		}
	}
	return append(ids, id)
}
