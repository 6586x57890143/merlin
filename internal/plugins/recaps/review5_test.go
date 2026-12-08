package recaps

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// An NSFW forum's threads never go into an SFW channel's recap.
func TestAnNSFWForumStaysOut(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	b, _ := json.Marshal(map[string]any{"id": "340", "guild_id": guild, "name": "after dark", "type": discord.ChannelTypeGuildForum, "nsfw": true})
	var u discord.UnmarshalChannel
	if err := json.Unmarshal(b, &u); err != nil {
		t.Fatal(err)
	}
	r.history.channels = append(r.history.channels, u.Channel.(discord.GuildChannel))
	th := channel("341", discord.ChannelTypeGuildPublicThread, "340", now.Add(-time.Minute))
	r.history.threads = append(r.history.threads, th.(discord.GuildThread))
	chans, _, _, err := r.p.channels(context.Background(), guild, general, Config{}, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chans {
		if c.ID().String() == "341" {
			t.Fatal("an nsfw forum's thread was read for an sfw channel")
		}
	}
	if !nsfw(u.Channel.(discord.GuildChannel)) {
		t.Fatal("an nsfw forum is not nsfw")
	}
}

// A granting role named in an overwrite doesn't stand in for the ones that
// aren't.
func TestAnUnnamedGranterIsStillTried(t *testing.T) {
	g := snowflake.MustParse(guild)
	a := newAccess(g, snowflake.MustParse(memberRole), []discord.Role{
		{ID: g}, {ID: snowflake.MustParse(memberRole), Permissions: view}, {ID: 88, Permissions: view}, {ID: 89, Permissions: view},
	})
	dest := channel(general, discord.ChannelTypeGuildText, "", now)
	src := channel(gated, discord.ChannelTypeGuildText, "", now, deny(guild, discord.PermissionViewChannel), allow(memberRole, view), allow("88", view))
	if a.within(dest, src) {
		t.Fatal("holders of role 89 can see the recap and not the source")
	}
}

// Highlights the model wrote and none survived is a failed recap, not a
// quiet one; and a check that panics after the call still books its cost.
func TestNothingUsableIsAFailure(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = good("m99")
	w := r.show(t, member)
	if strings.Contains(w.All(), "nothing much happened") || !strings.Contains(w.All(), "no recap") {
		t.Fatal(w.All())
	}
	if len(r.store.runs) != 1 || r.store.runs[0].MessageID != "" {
		t.Fatalf("%+v", r.store.runs)
	}

	r = newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	b, _ := json.Marshal(map[string]any{"headline": "panicword", "highlights": []any{}})
	r.engine.out = string(b)
	r.show(t, member)
	if len(r.store.runs) != 1 || r.store.runs[0].Cost == 0 {
		t.Fatalf("a panic after the call lost its cost: %+v", r.store.runs)
	}
}

// A person is named however the model wrote them, braced, bare (unless the
// bare name is also an English word) or after an
// @, but only where what the highlight cites shows them taking part: models
// drop the braces, and dropping the person with them left sentences with
// nobody in them. Message refs are dropped; what is no alias here stays.
func TestPeopleAreNamedOnlyWhereTheRefsShowThem(t *testing.T) {
	got := tidy("{u1} argued with @u2 over (m1, m2) and u1's u9 reunion", packedFor(), map[string]bool{"11": true}, 200)
	if got != "<@11> argued with someone over and <@11>'s u9 reunion" {
		t.Fatalf("%q", got)
	}
}
