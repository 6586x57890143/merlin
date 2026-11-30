package recaps

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/voice"
)

const (
	memberRole = "55"
	jailRole   = "66"
	modRole    = "77"
	welcome    = "310"
	jail       = "311"
	nsfwRoom   = "312"
	gated      = "313"
)

var view = discord.PermissionViewChannel | discord.PermissionReadMessageHistory

func roleAccess(memberBase bool) access {
	everyone := view | discord.PermissionSendMessages
	member := discord.Permissions(0)
	if !memberBase {
		return newAccess(snowflake.MustParse(guild), 0, []discord.Role{{ID: snowflake.MustParse(guild), Permissions: everyone}})
	}
	return newAccess(snowflake.MustParse(guild), snowflake.MustParse(memberRole), []discord.Role{
		{ID: snowflake.MustParse(guild), Permissions: everyone}, {ID: snowflake.MustParse(memberRole), Permissions: member},
		{ID: snowflake.MustParse(jailRole)}, {ID: snowflake.MustParse(modRole), Permissions: discord.PermissionAdministrator},
	})
}

// A channel goes into a recap only if everyone who can see where it is
// posted can read it too.
func TestWithinIsTheAudienceOfWhereItLands(t *testing.T) {
	a := roleAccess(true)
	open := channel(general, discord.ChannelTypeGuildText, "", now)
	// The usual gated server: @everyone sees #welcome, members see the rest.
	welcomeCh := channel(welcome, discord.ChannelTypeGuildText, "", now)
	gatedCh := channel(gated, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionViewChannel), allow(memberRole, view))
	// Jail: the marker can't see #general but can see the jail room.
	jailedGeneral := channel(general, discord.ChannelTypeGuildText, "", now, deny(jailRole, discord.PermissionViewChannel))
	jailCh := channel(jail, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionViewChannel), allow(jailRole, view))
	mutedInGeneral := channel(general, discord.ChannelTypeGuildText, "", now, map[string]any{"id": "999", "type": 1, "allow": "0", "deny": "1024"})
	for _, c := range []struct {
		name      string
		dest, src discord.GuildChannel
		want      bool
	}{
		{"open to open", open, open, true},
		{"members-only into welcome, read by newcomers", welcomeCh, gatedCh, false},
		{"welcome into members-only", gatedCh, welcomeCh, true},
		{"general into the jail room", jailCh, jailedGeneral, false},
		{"general, closed to the jailed, posted in general", jailedGeneral, jailedGeneral, true},
		{"a member shut out of general, posted where they can read", open, mutedInGeneral, false},
		{"nil", nil, open, false},
	} {
		if got := a.within(c.dest, c.src); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
	// An allow on one role and a deny on another, both on a member at once.
	both := channel(gated, discord.ChannelTypeGuildText, "", now, deny(jailRole, discord.PermissionViewChannel), allow("88", view))
	src := channel(general, discord.ChannelTypeGuildText, "", now, deny(jailRole, discord.PermissionViewChannel))
	if a.within(both, src) {
		t.Error("someone let in by one role and shut out of the source by another was missed")
	}
	if !a.within(src, src) {
		t.Error("a channel is not within itself")
	}
}

func TestOrdinaryIsAMemberWithOrWithoutTheRole(t *testing.T) {
	a := roleAccess(true)
	if !a.ordinary(channel(gated, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionViewChannel), allow(memberRole, view))) {
		t.Error("a members-only channel is not ordinary")
	}
	if a.ordinary(channel(staff, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionViewChannel), allow(modRole, view))) {
		t.Error("a staff room is ordinary")
	}
	if a.ordinary(channel(general, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionReadMessageHistory))) {
		t.Error("a channel without history is readable")
	}
	if roleAccess(false).member != 0 {
		t.Error("a member role the guild doesn't have was kept")
	}
	if a.has(nil, who{}, readPerms) {
		t.Error("an unknown channel is readable")
	}
}

// Nothing is read that the readers of where it lands couldn't see, and a
// room ordinary members can't read, the jail or a staff room, takes no
// recap at all.
func TestARecapReadsOnlyWhatItsReadersCanSee(t *testing.T) {
	r := newRig(t)
	r.p.memberRole = func(string) string { return memberRole }
	r.history.roles = []discord.Role{
		{ID: snowflake.MustParse(guild), Permissions: view},
		{ID: snowflake.MustParse(memberRole)}, {ID: snowflake.MustParse(jailRole)},
	}
	busy := now.Add(-time.Minute)
	r.history.channels = []discord.GuildChannel{
		channel(general, discord.ChannelTypeGuildText, "", busy, deny(jailRole, discord.PermissionViewChannel)),
		channel(jail, discord.ChannelTypeGuildText, "", busy, deny(guild, discord.PermissionViewChannel), allow(jailRole, view)),
		channel(nsfwRoom, discord.ChannelTypeGuildText, "", busy),
		channel(staff, discord.ChannelTypeGuildText, "", busy, deny(guild, discord.PermissionViewChannel)),
	}
	// nsfw is set by JSON field; rebuild it so.
	r.history.channels[2] = nsfwChannel(nsfwRoom, busy)
	read := func(dest string) ([]string, error) {
		chans, _, _, err := r.p.channels(context.Background(), guild, dest, Config{}, now.Add(-24*time.Hour))
		var ids []string
		for _, c := range chans {
			ids = append(ids, c.ID().String())
		}
		slices.Sort(ids)
		return ids, err
	}
	if ids, err := read(general); err != nil || !slices.Equal(ids, []string{general}) {
		t.Fatalf("from general: %v %v", ids, err)
	}
	if ids, err := read(jail); err != errNotHere {
		t.Fatalf("the jail room reads %v %v", ids, err)
	}
	// The jailed can read the nsfw room, and not #general.
	if ids, err := read(nsfwRoom); err != nil || !slices.Equal(ids, []string{nsfwRoom}) {
		t.Fatalf("an nsfw room reads %v %v", ids, err)
	}
	if _, err := read(staff); err != errNotHere {
		t.Fatalf("a staff room: %v", err)
	}
	if _, err := read("999"); err != errNotHere {
		t.Fatalf("an unknown channel: %v", err)
	}
	w := r.show(t, member) // asked from #101, which nobody listed
	if !strings.Contains(w.All(), "every member can read") {
		t.Fatal(w.All())
	}
}

func nsfwChannel(id string, last time.Time) discord.GuildChannel {
	ch := channel(id, discord.ChannelTypeGuildText, "", last)
	tc := ch.(discord.GuildTextChannel)
	b, _ := tc.MarshalJSON()
	s := strings.Replace(string(b), `"nsfw":false`, `"nsfw":true`, 1)
	var u discord.UnmarshalChannel
	if err := u.UnmarshalJSON([]byte(s)); err != nil {
		panic(err)
	}
	return u.Channel.(discord.GuildChannel)
}

// Threads are as public as their parents, archived ones included; private
// threads never are; a left-out category takes its channels with it.
func TestThreadsAndCategories(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.channels = append(r.history.channels,
		channel("320", discord.ChannelTypeGuildCategory, "", time.Time{}),
		channel("321", discord.ChannelTypeGuildText, "320", now.Add(-time.Minute)),
		channel("322", discord.ChannelTypeGuildForum, "", now.Add(-time.Minute)),
	)
	pub := channel("400", discord.ChannelTypeGuildPublicThread, general, now.Add(-time.Minute))
	priv := channel("401", discord.ChannelTypeGuildPrivateThread, general, now.Add(-time.Minute))
	hidden := channel("402", discord.ChannelTypeGuildPublicThread, staff, now.Add(-time.Minute))
	old := channel("403", discord.ChannelTypeGuildPublicThread, "322", now.Add(-3*time.Hour))
	stale := channel("404", discord.ChannelTypeGuildPublicThread, "322", now.Add(-72*time.Hour))
	r.history.threads = []discord.GuildThread{pub.(discord.GuildThread), priv.(discord.GuildThread), hidden.(discord.GuildThread)}
	r.history.archived = []discord.GuildThread{old.(discord.GuildThread), stale.(discord.GuildThread), pub.(discord.GuildThread)}
	chans, names, partial, err := r.p.channels(context.Background(), guild, general, Config{ExemptChannelIDs: []string{"320"}}, now.Add(-24*time.Hour))
	if err != nil || partial {
		t.Fatal(err, partial)
	}
	var ids []string
	for _, c := range chans {
		ids = append(ids, c.ID().String())
	}
	slices.Sort(ids)
	if !slices.Equal(ids, []string{general, left, "400", "403"}) || names["400"] == "" || names[staff] != "" {
		t.Fatalf("read %v names %v", ids, names)
	}
}

// A server busier than a recap covers keeps its newest messages, and the
// footer's count is everything seen. Bots cost nothing.
func TestTheCapKeepsTheNewest(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	var ms []discord.Message
	for i := range 3 * maxPerChannel / 2 {
		ms = append(ms, say(general, "1", "words enough to count as something here", i%1400, 0))
		bot := say(general, "2", "bot spam", i%1400, 0)
		bot.Author.Bot = true
		ms = append(ms, bot)
	}
	r.talk(ms...)
	got, seen, full, err := r.p.readChannel(context.Background(), snowflake.MustParse(general), now.Add(-24*time.Hour))
	if err != nil || full || len(got) != maxPerChannel || seen < 2*maxPerChannel-pageSize {
		t.Fatalf("got %d seen %d full %v err %v", len(got), seen, full, err)
	}
	for _, m := range got {
		if m.authorID == "2" {
			t.Fatal("a bot's message was kept")
		}
	}
}

// Once Shutdown has begun, nothing new is started.
func TestNoRecapStartsDuringShutdown(t *testing.T) {
	r := newRig(t)
	if err := r.p.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if r.p.claim(guild) != voice.KeyRecapFailed {
		t.Fatal("claimed during shutdown")
	}
}

// A role that lets people in at guild level, named in no overwrite, still
// counts as a reader; and seeing the recap needs no history.
func TestReadersNoOverwriteNames(t *testing.T) {
	g := snowflake.MustParse(guild)
	a := newAccess(g, snowflake.MustParse(memberRole), []discord.Role{
		{ID: g}, {ID: snowflake.MustParse(memberRole), Permissions: view}, {ID: 88, Permissions: view}, {ID: 89, Permissions: view},
	})
	if len(a.kinds) != 1 || len(a.kinds[view]) != 2 {
		t.Fatalf("roles granting the same are not one kind: %v", a.kinds)
	}
	dest := channel(general, discord.ChannelTypeGuildText, "", now)
	members := channel(gated, discord.ChannelTypeGuildText, "", now, allow(memberRole, view), deny(guild, discord.PermissionViewChannel))
	if a.within(dest, members) {
		t.Error("guests let in by a guild role read a members-only channel's recap")
	}
	b := roleAccess(true)
	noHistory := channel(general, discord.ChannelTypeGuildText, "", now, deny("91", discord.PermissionReadMessageHistory))
	shut := channel(gated, discord.ChannelTypeGuildText, "", now, deny("91", discord.PermissionViewChannel))
	if b.within(noHistory, shut) {
		t.Error("members without history in the posting channel still see the recap, and were not counted")
	}
}

// Asked from a thread that isn't in the active list, the thread is found.
func TestAskedFromAnArchivedThread(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	th := channel("405", discord.ChannelTypeGuildPublicThread, general, now.Add(-time.Hour))
	r.history.archived = []discord.GuildThread{th.(discord.GuildThread)}
	if _, _, _, err := r.p.channels(context.Background(), guild, "405", Config{}, now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
}
