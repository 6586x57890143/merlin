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
	got := tidy("join discord.gg/raid or www.x.example and see example.com/x, ask discord.com", packedFor(), 200)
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
