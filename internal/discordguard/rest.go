package discordguard

import (
	"encoding/json"
	"errors"
	"net/url"
	"slices"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/omit"
	"github.com/disgoorg/snowflake/v2"
)

// The calls below are GuildOps on disgo's REST, named and shaped as disgo
// has them. Reads go straight through; every write passes the gate: pause,
// dry-run, the guild's cap for its op, the breaker and the journal.

// errNoID is a call naming ID 0, which is what core.ID makes of a stored ID
// that is not a snowflake. Refused here rather than spent on a 404 that
// counts against Discord's invalid request limit.
var errNoID = errors.New("discordguard: no such ID")

func known(ids ...snowflake.ID) error {
	if slices.Contains(ids, 0) {
		return errNoID
	}
	return nil
}

// noPings is the AllowedMentions every message merlin sends carries: an
// explicit empty parse list. disgo writes an empty AllowedMentions as
// "parse":null, and what nothing pinging rests on should not be how
// Discord reads a null.
func noPings() *discord.AllowedMentions {
	return &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}
}

// gated runs call as op against target under the guild's gate, recording
// the outcome.
func gated[T any](o *GuildOps, op string, target snowflake.ID, call func() (T, error)) (T, error) {
	return gatedDetail(o, op, target, "", call)
}

// gatedDetail is gated with a note of what the call sets, kept in the
// journal row: which role or member an overwrite was for and its bits, the
// roles a member edit left them with, the role added or removed. For the
// writes that change who can see what, so the question "who wrote this
// overwrite, and when" has an answer here rather than only in Discord's own
// 45-day audit log.
func gatedDetail[T any](o *GuildOps, op string, target snowflake.ID, detail string, call func() (T, error)) (T, error) {
	var zero T
	if err := o.allow(op); err != nil {
		return zero, err
	}
	jid := o.beginJournal(op, target.String(), detail)
	v, err := call()
	return v, o.record(jid, err)
}

func gatedErr(o *GuildOps, op string, target snowflake.ID, call func() error) error {
	return gatedErrDetail(o, op, target, "", call)
}

func gatedErrDetail(o *GuildOps, op string, target snowflake.ID, detail string, call func() error) error {
	_, err := gatedDetail(o, op, target, detail, func() (struct{}, error) { return struct{}{}, call() })
	return err
}

// describe renders a request body for the journal. A body that will not
// marshal is noted rather than dropped, since the call still goes ahead.
func describe(prefix string, v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return prefix + "(unrecorded: " + err.Error() + ")"
	}
	return prefix + string(b)
}

// --- reads: never gated ---

func (o *GuildOps) GetChannel(channelID snowflake.ID) (discord.Channel, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetChannel(channelID)
}

func (o *GuildOps) GetGuildChannels(guildID snowflake.ID) ([]discord.GuildChannel, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetGuildChannels(guildID)
}

// GetActiveGuildThreads is every active thread in the guild; callers filter
// by parent. The channel-scoped endpoint was removed in API v10.
func (o *GuildOps) GetActiveGuildThreads(guildID snowflake.ID) (*discord.GuildActiveThreads, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetActiveGuildThreads(guildID)
}

func (o *GuildOps) GetRoles(guildID snowflake.ID) ([]discord.Role, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetRoles(guildID)
}

// GetPublicArchivedThreads is the other half of "every thread under this
// channel": the active list leaves archived threads out, and a forum post
// archives itself after its parent's inactivity window. Pages run from
// before (zero for the newest) backwards.
func (o *GuildOps) GetPublicArchivedThreads(channelID snowflake.ID, before time.Time, limit int) (*discord.GetThreads, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetPublicArchivedThreads(channelID, before, limit)
}

func (o *GuildOps) GetMessage(channelID, messageID snowflake.ID) (*discord.Message, error) {
	if err := known(channelID, messageID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetMessage(channelID, messageID)
}

// GetMessages is up to limit of channelID's messages older than before (0
// for the newest), newest first.
func (o *GuildOps) GetMessages(channelID, before snowflake.ID, limit int) ([]discord.Message, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetMessages(channelID, 0, before, 0, limit)
}

func (o *GuildOps) GetWebhooks(channelID snowflake.ID) ([]discord.Webhook, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetWebhooks(channelID)
}

func (o *GuildOps) GetMember(guildID, userID snowflake.ID) (*discord.Member, error) {
	if err := known(guildID, userID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetMember(guildID, userID)
}

func (o *GuildOps) GetGuild(guildID snowflake.ID) (*discord.RestGuild, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetGuild(guildID, false)
}

// GetMembers pages the guild's member list. A read, but the one whose cost
// scales with guild size, and it needs the GUILD_MEMBERS intent to return
// anything.
func (o *GuildOps) GetMembers(guildID snowflake.ID, limit int, after snowflake.ID) ([]discord.Member, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetMembers(guildID, limit, after)
}

// GetAuditLog reads Discord's own audit log, filtered by who acted and what
// kind of action. Needs View Audit Log.
func (o *GuildOps) GetAuditLog(guildID, userID snowflake.ID, action discord.AuditLogEvent, before, after snowflake.ID, limit int) (*discord.AuditLog, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetAuditLog(guildID, userID, action, before, after, limit)
}

func (o *GuildOps) GetUser(userID snowflake.ID) (*discord.User, error) {
	if err := known(userID); err != nil {
		return nil, err
	}
	return o.guard.rest.GetUser(userID)
}

// CreateDMChannel opens (or returns the existing) DM with userID. Ungated
// despite the name: it changes nothing anybody can see and is idempotent.
// The message that follows is gated, which is where the cost is.
func (o *GuildOps) CreateDMChannel(userID snowflake.ID) (*discord.DMChannel, error) {
	if err := known(userID); err != nil {
		return nil, err
	}
	return o.guard.rest.CreateDMChannel(userID)
}

// --- writes: gated ---

func (o *GuildOps) CreateGuildChannel(guildID snowflake.ID, c discord.GuildChannelCreate) (discord.GuildChannel, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return gated(o, opChannelCreate, guildID, func() (discord.GuildChannel, error) {
		return o.guard.rest.CreateGuildChannel(guildID, c)
	})
}

func (o *GuildOps) UpdateChannel(channelID snowflake.ID, u discord.ChannelUpdate) (discord.Channel, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return gatedDetail(o, opChannelEdit, channelID, describe("", u), func() (discord.Channel, error) {
		return o.guard.rest.UpdateChannel(channelID, u)
	})
}

// UpdatePermissionOverwrite replaces one target's overwrite on channelID.
func (o *GuildOps) UpdatePermissionOverwrite(channelID, targetID snowflake.ID, u discord.PermissionOverwriteUpdate) error {
	if err := known(channelID, targetID); err != nil {
		return err
	}
	return gatedErrDetail(o, opChannelPermissions, channelID, describe("for="+targetID.String()+" ", u), func() error {
		return o.guard.rest.UpdatePermissionOverwrite(channelID, targetID, u)
	})
}

func (o *GuildOps) DeleteChannel(channelID snowflake.ID) error {
	if err := known(channelID); err != nil {
		return err
	}
	return gatedErr(o, opChannelDelete, channelID, func() error { return o.guard.rest.DeleteChannel(channelID) })
}

func (o *GuildOps) PinMessage(channelID, messageID snowflake.ID) error {
	if err := known(channelID, messageID); err != nil {
		return err
	}
	return gatedErr(o, opMessagePin, channelID, func() error { return o.guard.rest.PinMessage(channelID, messageID) })
}

// DeleteMessage removes somebody else's message: the one operation that
// destroys something a member wrote, with no archive behind it. aimod keeps
// its own copy for the guild's evidence window because this is final.
func (o *GuildOps) DeleteMessage(channelID, messageID snowflake.ID) error {
	if err := known(channelID, messageID); err != nil {
		return err
	}
	return gatedErr(o, opMessageDelete, messageID, func() error { return o.guard.rest.DeleteMessage(channelID, messageID) })
}

// CreateMessage posts m with every mention suppressed, whatever m says.
// Rotation reposts operator-supplied sticky text every cycle, so a mention
// in one would otherwise ping on a schedule forever. A caller that needs to
// ping gets its own method with an allowlist, not an override here.
func (o *GuildOps) CreateMessage(channelID snowflake.ID, m discord.MessageCreate) (*discord.Message, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	m.AllowedMentions = noPings()
	return gated(o, opMessageSend, channelID, func() (*discord.Message, error) {
		return o.guard.rest.CreateMessage(channelID, m)
	})
}

// CreateMessageMentioning posts m pinging exactly users and nobody else:
// role menus' newcomer nudge, which exists to reach the member it names.
// No roles, no @everyone, whatever m says.
func (o *GuildOps) CreateMessageMentioning(channelID snowflake.ID, m discord.MessageCreate, users []snowflake.ID) (*discord.Message, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	m.AllowedMentions = &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}, Users: slices.Clone(users)}
	return gated(o, opWelcome, channelID, func() (*discord.Message, error) {
		return o.guard.rest.CreateMessage(channelID, m)
	})
}

// SendWelcomeDM is role menus' newcomer DM, on the welcome budget rather
// than the guild's shared message.send. Pings nobody.
func (o *GuildOps) SendWelcomeDM(channelID snowflake.ID, m discord.MessageCreate) (*discord.Message, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	m.AllowedMentions = &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}
	return gated(o, opWelcome, channelID, func() (*discord.Message, error) {
		return o.guard.rest.CreateMessage(channelID, m)
	})
}

func (o *GuildOps) CreateWebhook(channelID snowflake.ID, name string) (*discord.IncomingWebhook, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	return gated(o, opWebhookCreate, channelID, func() (*discord.IncomingWebhook, error) {
		return o.guard.rest.CreateWebhook(channelID, discord.WebhookCreate{Name: name})
	})
}

// CreateWebhookMessage posts through a webhook with every mention
// suppressed. It carries text a member wrote moments ago, reposted under
// their own name: without this a rewrite of "@everyone" would ping the
// server in that member's name. threadID is the thread to post into, 0 for
// the webhook's own channel. wait returns the message posted.
func (o *GuildOps) CreateWebhookMessage(webhookID snowflake.ID, token string, threadID snowflake.ID, m discord.WebhookMessageCreate, wait bool) (*discord.Message, error) {
	if err := known(webhookID); err != nil {
		return nil, err
	}
	m.AllowedMentions = noPings()
	return gated(o, opWebhookExecute, webhookID, func() (*discord.Message, error) {
		return o.guard.rest.CreateWebhookMessage(webhookID, token, m, rest.CreateWebhookMessageParams{Wait: wait, ThreadID: threadID})
	})
}

// UpdateMember edits a member: in merlin, replaces their roles.
func (o *GuildOps) UpdateMember(guildID, userID snowflake.ID, u discord.MemberUpdate) (*discord.Member, error) {
	if err := known(guildID, userID); err != nil {
		return nil, err
	}
	return gatedDetail(o, opMemberEdit, userID, describe("", u), func() (*discord.Member, error) {
		return o.guard.rest.UpdateMember(guildID, userID, u)
	})
}

// DisconnectMember drops userID from whatever voice channel they are in.
// That is a channel_id of null, which disgo's MemberUpdate cannot say (a
// nil pointer is left out), so the request is written by hand.
func (o *GuildOps) DisconnectMember(guildID, userID snowflake.ID) error {
	if err := known(guildID, userID); err != nil {
		return err
	}
	return gatedErrDetail(o, opMemberEdit, userID, "voice disconnect", func() error {
		return o.guard.rest.Do(rest.UpdateMember.Compile(nil, guildID, userID), map[string]any{"channel_id": nil}, nil)
	})
}

// AddMemberRole adds one role. opts carries an audit log reason where the
// caller has one.
func (o *GuildOps) AddMemberRole(guildID, userID, roleID snowflake.ID, opts ...rest.RequestOpt) error {
	if err := known(guildID, userID, roleID); err != nil {
		return err
	}
	return gatedErrDetail(o, opMemberRoleAdd, userID, "role="+roleID.String(), func() error {
		return o.guard.rest.AddMemberRole(guildID, userID, roleID, opts...)
	})
}

func (o *GuildOps) RemoveMemberRole(guildID, userID, roleID snowflake.ID) error {
	if err := known(guildID, userID, roleID); err != nil {
		return err
	}
	return gatedErrDetail(o, opMemberRoleRemove, userID, "role="+roleID.String(), func() error {
		return o.guard.rest.RemoveMemberRole(guildID, userID, roleID)
	})
}

func (o *GuildOps) CreateRole(guildID snowflake.ID, r discord.RoleCreate) (*discord.Role, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return gatedDetail(o, opRoleCreate, guildID, describe("", r), func() (*discord.Role, error) {
		return o.guard.rest.CreateRole(guildID, r)
	})
}

// DeleteRole removes a role.
func (o *GuildOps) DeleteRole(guildID, roleID snowflake.ID) error {
	if err := known(guildID, roleID); err != nil {
		return err
	}
	return gatedErrDetail(o, opRoleEdit, guildID, "delete role="+roleID.String(), func() error {
		return o.guard.rest.DeleteRole(guildID, roleID)
	})
}

// UpdateRole edits a role's name, colour, permissions and the like.
func (o *GuildOps) UpdateRole(guildID, roleID snowflake.ID, r discord.RoleUpdate) (*discord.Role, error) {
	if err := known(guildID, roleID); err != nil {
		return nil, err
	}
	return gatedDetail(o, opRoleEdit, guildID, describe("role="+roleID.String(), r), func() (*discord.Role, error) {
		return o.guard.rest.UpdateRole(guildID, roleID, r)
	})
}

// UpdateRolePositions moves roles in the hierarchy. Same budget as an
// edit, since to Discord it is one: a PATCH on the roles collection.
func (o *GuildOps) UpdateRolePositions(guildID snowflake.ID, u []discord.RolePositionUpdate) ([]discord.Role, error) {
	if err := known(guildID); err != nil {
		return nil, err
	}
	return gatedDetail(o, opRoleEdit, guildID, describe("", u), func() ([]discord.Role, error) {
		return o.guard.rest.UpdateRolePositions(guildID, u)
	})
}

func (o *GuildOps) DeletePermissionOverwrite(channelID, targetID snowflake.ID) error {
	if err := known(channelID, targetID); err != nil {
		return err
	}
	return gatedErrDetail(o, opChannelPermissions, channelID, "delete for="+targetID.String(), func() error {
		return o.guard.rest.DeletePermissionOverwrite(channelID, targetID)
	})
}

// AddBan bans userID, deleting deleteMessages of their history. The reason
// lands in Discord's own audit log next to merlin's name.
func (o *GuildOps) AddBan(guildID, userID snowflake.ID, deleteMessages time.Duration, reason string) error {
	if err := known(guildID, userID); err != nil {
		return err
	}
	return gatedErr(o, opMemberBan, userID, func() error {
		return o.guard.rest.AddBan(guildID, userID, deleteMessages, rest.WithReason(reason))
	})
}

func (o *GuildOps) DeleteBan(guildID, userID snowflake.ID) error {
	if err := known(guildID, userID); err != nil {
		return err
	}
	return gatedErr(o, opMemberUnban, userID, func() error { return o.guard.rest.DeleteBan(guildID, userID) })
}

// RemoveMember kicks userID, with reason in Discord's audit log.
func (o *GuildOps) RemoveMember(guildID, userID snowflake.ID, reason string) error {
	if err := known(guildID, userID); err != nil {
		return err
	}
	return gatedErr(o, opMemberKick, userID, func() error {
		return o.guard.rest.RemoveMember(guildID, userID, rest.WithReason(reason))
	})
}

// CreatePostInThreadChannel opens a forum post, its starter message
// pinging nobody.
func (o *GuildOps) CreatePostInThreadChannel(channelID snowflake.ID, c discord.ThreadChannelPostCreate) (*discord.ThreadChannelPost, error) {
	if err := known(channelID); err != nil {
		return nil, err
	}
	c.Message.AllowedMentions = noPings()
	return gated(o, opThreadCreate, channelID, func() (*discord.ThreadChannelPost, error) {
		return o.guard.rest.CreatePostInThreadChannel(channelID, c)
	})
}

// UpdateMessage edits one of merlin's own messages, pinging nobody.
func (o *GuildOps) UpdateMessage(channelID, messageID snowflake.ID, u discord.MessageUpdate) (*discord.Message, error) {
	if err := known(channelID, messageID); err != nil {
		return nil, err
	}
	u.AllowedMentions = noPings()
	return gated(o, opMessageEdit, messageID, func() (*discord.Message, error) {
		return o.guard.rest.UpdateMessage(channelID, messageID, u)
	})
}

// TimeoutMember times userID out until until; nil lifts a timeout.
func (o *GuildOps) TimeoutMember(guildID, userID snowflake.ID, until *time.Time) error {
	if err := known(guildID, userID); err != nil {
		return err
	}
	return gatedErr(o, opMemberTimeout, userID, func() error {
		_, err := o.guard.rest.UpdateMember(guildID, userID, discord.MemberUpdate{CommunicationDisabledUntil: omit.New(until)})
		return err
	})
}

// AddPickedRole and RemovePickedRole are a member giving themselves a role
// from a role menu, or taking it back. The same calls as AddMemberRole and
// RemoveMemberRole on their own budget (opMemberRolePick), so self-serve
// traffic can never use up what jail and grants need.
func (o *GuildOps) AddPickedRole(guildID, userID, roleID snowflake.ID) error {
	if err := known(guildID, userID, roleID); err != nil {
		return err
	}
	return gatedErrDetail(o, opMemberRolePick, userID, "add role="+roleID.String(), func() error {
		return o.guard.rest.AddMemberRole(guildID, userID, roleID, rest.WithReason(pickReason))
	})
}

// pickReason is what Discord's own audit log says for a self-serve role,
// since merlin's audit records only one-of moves.
const pickReason = "picked from a role menu"

func (o *GuildOps) RemovePickedRole(guildID, userID, roleID snowflake.ID) error {
	if err := known(guildID, userID, roleID); err != nil {
		return err
	}
	return gatedErrDetail(o, opMemberRolePick, userID, "remove role="+roleID.String(), func() error {
		return o.guard.rest.RemoveMemberRole(guildID, userID, roleID, rest.WithReason(pickReason))
	})
}

// AddReaction is merlin reacting to her own message: a reaction menu's
// emoji, seeded so members only have to click. disgo puts the emoji into
// the path as given, so it is escaped here: a keycap like #️⃣ would
// otherwise end the path at its "#".
func (o *GuildOps) AddReaction(channelID, messageID snowflake.ID, emoji string) error {
	if err := known(channelID, messageID); err != nil {
		return err
	}
	return gatedErrDetail(o, opReactionAdd, messageID, emoji, func() error {
		return o.guard.rest.AddReaction(channelID, messageID, url.PathEscape(emoji))
	})
}

// RemoveUserReaction takes back a member's reaction on a reaction menu,
// when the pick it asked for was refused or swapped for another. Needs
// Manage Messages.
func (o *GuildOps) RemoveUserReaction(channelID, messageID snowflake.ID, emoji string, userID snowflake.ID) error {
	if err := known(channelID, messageID, userID); err != nil {
		return err
	}
	return gatedErrDetail(o, opReactionRemove, userID, emoji, func() error {
		return o.guard.rest.RemoveUserReaction(channelID, messageID, url.PathEscape(emoji), userID)
	})
}
