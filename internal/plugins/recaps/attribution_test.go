package recaps

import (
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// A reply always says whom it answers. When what it answers is not sent, the
// line names its author and quotes it, so "you" has someone to mean; an
// opted-out author is neither named nor quoted. Whom a line answers is
// someone a highlight citing it may name.
func TestARepliesSaysWhomItAnswers(t *testing.T) {
	q := msgAt("1", general, "1", "did the ban on the other server stick", 30)
	a := msgAt("2", general, "2", "no, they were unbanned this morning", 29)
	a.replyTo = "1"
	b := msgAt("3", general, "3", "you are wrong about that and you know it", 28)
	b.replyTo, b.replyAuthorID, b.replyAuthor, b.replyText = "old", "4", "user4", "the patch was\nfine actually"
	c := msgAt("5", general, "5", "agree with you on that point honestly", 27)
	c.replyTo, c.replyAuthorID, c.replyAuthor, c.replyText = "old2", "7777", "hidden", "a secret take"
	for _, m := range []*message{&q, &a, &b, &c} {
		m.words, m.score = 8, 1
	}
	pk := pack(planFor([]message{q, a, b, c}, longWindow), nil, []string{"7777"}, nil)
	for _, want := range []string{
		"m2 user2: no, they were unbanned this morning (to m1)",
		`m3 user3: you are wrong about that and you know it (to user4: "the patch was fine actually")`,
		"m4 user5: agree with you on that point honestly (to someone)",
	} {
		if !strings.Contains(pk.text, want) {
			t.Errorf("missing %q in\n%s", want, pk.text)
		}
	}
	if strings.Contains(pk.text, "secret") || strings.Contains(pk.text, "hidden") {
		t.Errorf("an opted-out author leaked:\n%s", pk.text)
	}
	grounds := func(ref string) string { return strings.Join(pk.grounds[ref], ",") }
	if grounds("m2") != "2,1" || grounds("m3") != "3,4" || grounds("m4") != "5" {
		t.Errorf("grounds %v", pk.grounds)
	}
}

// "yes" on its own is noise; as the answer to someone it is the answer.
func TestAShortAnswerIsKept(t *testing.T) {
	q := msgAt("1", general, "1", "did anyone get the new build working", 30)
	yes := msgAt("2", general, "2", "yes", 29)
	yes.replyTo = "1"
	alone := msgAt("3", general, "3", "yes", 28)
	got := sift([]message{q, yes, alone}, nil)
	if len(got) != 2 || got[1].id != "2" {
		t.Fatalf("%+v", got)
	}
}

// Discord's copy of a reply's target is read for who wrote it, but never a
// bot's words.
func TestTheReplyTargetIsRead(t *testing.T) {
	target := snowflake.ID(5)
	m := discord.Message{ID: 9, ChannelID: 1, Type: discord.MessageTypeReply, Content: "no",
		Author:            discord.User{ID: 2, Username: "two"},
		MessageReference:  &discord.MessageReference{MessageID: &target},
		ReferencedMessage: &discord.Message{ID: target, Content: "is it out", Author: discord.User{ID: 3, Username: "three"}}}
	if got := toMessage(m); got.replyAuthorID != "3" || got.replyAuthor != "three" || got.replyText != "is it out" {
		t.Fatalf("%+v", got)
	}
	m.ReferencedMessage.Author.Bot = true
	if got := toMessage(m); got.replyAuthorID != "" || got.replyText != "" || got.replyTo != "5" {
		t.Fatalf("a bot's words were read: %+v", got)
	}
}
