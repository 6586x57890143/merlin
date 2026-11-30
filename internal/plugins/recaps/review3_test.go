package recaps

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

// A clip through "{u12}" never leaves "u1" to name someone else.
func TestAClipNeverNamesTheWrongMember(t *testing.T) {
	pk := packed{users: map[string]string{"u1": "11", "u12": "1212"}}
	text := strings.Repeat("a", 30) + " asked {u12} about it"
	for n := 30; n < len(text)+5; n++ {
		got := tidy(text, pk, n)
		if strings.Contains(got, "<@11>") || strings.Contains(got, "{") || strings.Contains(got, "<@1212") && !strings.Contains(got, "<@1212>") {
			t.Fatalf("clipped at %d: %q", n, got)
		}
	}
}

// A window that could not be read is never called quiet.
func TestAnUnreadWindowIsNotQuiet(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.pageErr = errors.New("missing access")
	w := r.show(t, member)
	if strings.Contains(w.All(), "nothing much happened") || !strings.Contains(w.All(), "no recap") || len(r.store.runs) != 0 {
		t.Fatalf("%s %+v", w.All(), r.store.runs)
	}
}

// One member can't buy the same day again in every channel.
func TestAskingIsLimited(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.channels = append(r.history.channels, channel("102", discord.ChannelTypeGuildText, "", time.Time{}))
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = good("m1")
	r.show(t, member)
	if r.engine.asked() != 1 {
		t.Fatal("the first ask was refused")
	}
	ix, w := paneltest.IxCommand(t, member, "recap", nil)
	ix.ChannelID = "102"
	r.p.handleShow(context.Background(), ix)
	r.p.wg.Wait()
	if r.engine.asked() != 1 || !strings.Contains(w.All(), `"flags":64`) {
		t.Fatalf("asked %d: %s", r.engine.asked(), w.All())
	}
	// Another member is fine, until the guild has had its day.
	for range maxDaily {
		r.store.runs = append(r.store.runs, Run{CreatedAt: now, Cost: 0.001})
	}
	ix, w = paneltest.IxCommand(t, "951", "recap", nil)
	ix.ChannelID = "102"
	r.p.handleShow(context.Background(), ix)
	r.p.wg.Wait()
	if r.engine.asked() != 1 || !strings.Contains(w.All(), `"flags":64`) {
		t.Fatalf("over the daily cap: asked %d: %s", r.engine.asked(), w.All())
	}
}

// Turning recaps on or off tells what merlin asks servers for.
func TestTogglingPublishesTheChange(t *testing.T) {
	r := newRig(t)
	var heard atomic.Int32
	r.bus.Subscribe(core.EventConfigChanged, "test", func(context.Context, core.Event) { heard.Add(1) })
	ix, _ := paneltest.IxClick(t, op, panelSet+"on", nil)
	r.p.handlePanelSet(t.Context(), ix, panelSet+"on")
	if heard.Load() != 1 {
		t.Fatal("no config change published")
	}
}

// A member named by an overwrite, holding a role another overwrite denies.
func TestAMemberAllowedButTheirRoleDenied(t *testing.T) {
	a := roleAccess(true)
	dest := channel(gated, discord.ChannelTypeGuildText, "", now, deny(jailRole, discord.PermissionViewChannel),
		map[string]any{"id": "4242", "type": 1, "allow": "1024", "deny": "0"})
	src := channel(general, discord.ChannelTypeGuildText, "", now, deny(jailRole, discord.PermissionViewChannel))
	if a.within(dest, src) {
		t.Fatal("a member let in by name while their role is shut out of the source was missed")
	}
}

// A staff room gets no recap, reads nothing and pays nothing.
func TestAStaffRoomGetsNoRecap(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	ix, w := paneltest.IxCommand(t, member, "recap", nil)
	ix.ChannelID = staff
	r.p.handleShow(context.Background(), ix)
	r.p.wg.Wait()
	if !strings.Contains(w.All(), "every member can read") || r.engine.asked() != 0 || r.history.read(general) || r.p.claim(guild) != "" {
		t.Fatalf("%s", w.All())
	}
}

// An opted-out member mentioned by somebody else is "someone".
func TestAnOptedOutMentionIsSomeone(t *testing.T) {
	a := msgAt("1", general, "1", "<@7777> made the best mod of the year, honestly", 10)
	a.mentions = map[string]string{"7777": "private person"}
	b := msgAt("2", general, "2", "agreed, that mod changed how the whole game plays", 9)
	c := msgAt("3", general, "3", "where do i download it, the link is broken", 8)
	for _, m := range []*message{&a, &b, &c} {
		m.words, m.score = 8, 1
	}
	pk := pack(planFor([]message{a, b, c}, longWindow), nil, []string{"7777"})
	if strings.Contains(pk.text, "private person") || !strings.Contains(pk.text, "someone made") {
		t.Fatalf("%s", pk.text)
	}
}

// Greentext is talk, and a command the room took up stays.
func TestCommandsAreNotTalk(t *testing.T) {
	green := msgAt("1", general, "1", ">be me, finally beat the last boss after a week", 10)
	cmd := msgAt("2", general, "2", "!play some song", 9)
	took := msgAt("3", general, "2", "!roll d20 for initiative", 8)
	took.reactions = 5
	got := sift([]message{green, cmd, took}, nil)
	if len(got) != 2 || got[0].id != "1" || got[1].id != "3" {
		t.Fatalf("%+v", got)
	}
	_ = snowflake.ID(0)
}
