package recaps

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
)

// One member reacting with five different emoji is one reaction's worth.
func TestReactionsAreTheTopEmoji(t *testing.T) {
	m := say(general, "1", "a line", 1, 0)
	m.Reactions = []discord.MessageReaction{{Count: 1}, {Count: 1}, {Count: 1}, {Count: 3}, {Count: 1}}
	if got := toMessage(m).reactions; got != 3 {
		t.Fatalf("%d", got)
	}
}

// Channels with messages in the window that showed none (no history for
// merlin) are no reading, so not a quiet day.
func TestSeeingNothingIsNotQuiet(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	w := r.show(t, member) // #general is active but holds no messages
	if strings.Contains(w.All(), "nothing much happened") || !strings.Contains(w.All(), "no recap") {
		t.Fatal(w.All())
	}
}

func TestBareLinksAreStripped(t *testing.T) {
	got := tidy("join discord.gg/raid or www.x.example and see example.com/x, ask discord.com", packedFor(), everyone, 200)
	if got != "join or and see ask discord.com" {
		t.Fatalf("%q", got)
	}
}

// An opted-out member's answer keeps nobody else's message.
func TestAnOptedOutAnswerCountsForNothing(t *testing.T) {
	q := msgAt("1", general, "1", "ok", 60)
	a := msgAt("2", general, "5", "yes it is out now and it works", 59)
	a.replyTo = "1"
	if got := sift([]message{q, a}, []string{"5"}); len(got) != 0 {
		t.Fatalf("%+v", got)
	}
}

// Markdown from the model is shown as typed, never formatted.
func TestMarkdownIsEscaped(t *testing.T) {
	want := `the \*patch\* \|\|secret\|\| ` + "\\`x\\` <@11>"
	if got := tidy("the *patch* ||secret|| `x` {u1}", packedFor(), everyone, 200); got != want {
		t.Fatalf("%q", got)
	}
}

// A reply to the second message of a folded run still points at it.
func TestARepliesToAFoldedRunPointsAtIt(t *testing.T) {
	a := msgAt("1", general, "1", "new patch is out today", 10)
	b := msgAt("2", general, "1", "nerfs to the sniper class", 9)
	c := msgAt("3", general, "2", "finally, the sniper nerf was overdue", 8)
	c.replyTo = "2"
	for _, m := range []*message{&a, &b, &c} {
		m.words, m.score = 8, 1
	}
	pk := pack(planFor([]message{a, b, c}, longWindow), nil, nil, nil)
	if !strings.Contains(pk.text, "(to m1)") {
		t.Fatalf("%s", pk.text)
	}
}

// A free quiet recap counts against nobody.
func TestAQuietRecapIsFree(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(say(general, "1", "gm", 30, 0))
	r.show(t, member)
	r.p.mu.Lock()
	_, counted := r.p.askers[guild+":"+member]
	r.p.mu.Unlock()
	if counted {
		t.Fatal("a quiet recap used up the asker's turn")
	}
}
