package recaps

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"
)

// A rewrite that fails still starts the wait: the next click pays nothing.
func TestAFailedRewriteWaits(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.out = "not json"
	for _, u := range []string{"1", "2", "3", "4", "5"} {
		r.click(t, u, voteUp, "500")
	}
	if r.engine.asked() != 1 || r.store.cfg.ProposedAt.IsZero() {
		t.Fatalf("asked %d", r.engine.asked())
	}
	r.click(t, "6", voteUp, "500")
	if r.engine.asked() != 1 {
		t.Fatal("a failed rewrite was paid for again")
	}
}

// One member alone can't rewrite the notes, however much they mark.
func TestOneMemberIsNotEnough(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 6}}
	r.engine.out = notesJSON("whatever one member wants")
	r.click(t, "1", voteMark, "500", "0", "1", "2", "3", "4", "5")
	r.click(t, "1", voteDown, "500")
	if r.engine.asked() != 0 {
		t.Fatal("one member's marks proposed a rewrite")
	}
}

// Learning is paid for, but takes nobody's recaps.
func TestLearningIsNotARecap(t *testing.T) {
	r := newRig(t)
	for range maxDaily {
		r.store.runs = append(r.store.runs, Run{CreatedAt: now, Cost: 0.01, Tier: "learning"})
	}
	sp, _ := r.store.SpentSince(t.Context(), guild, now.Add(-time.Hour))
	if sp.Calls != 0 || sp.Cost < 0.2 {
		t.Fatalf("%+v", sp)
	}
}

// A rival whose recap couldn't be posted can't win.
func TestAnUnpostableRivalLoses(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.cfg.Candidate = "- new"
	rival := strings.Replace(good("m3"), "the patch split the room", "badword everywhere", 1)
	rival = strings.Replace(rival, "{u1} asked", "badword", 1)
	r.engine.outs = []string{good("m1"), rival}
	w := r.show(t, member)
	if r.engine.asked() != 2 || !strings.Contains(w.All(), "the patch split") || r.store.cfg.Notes != "" {
		t.Fatalf("asked %d notes %q", r.engine.asked(), r.store.cfg.Notes)
	}
}

// A reset lets learning start at once.
func TestAResetLearnsAgain(t *testing.T) {
	r := newRig(t)
	r.store.cfg.Notes, r.store.cfg.ProposedAt = "- old", now
	_ = r.store.ResetNotes(t.Context(), guild, now)
	if !r.store.cfg.ProposedAt.IsZero() || r.store.cfg.Notes != "" {
		t.Fatalf("%+v", r.store.cfg)
	}
}

// A vote on something not a recap, or no longer one, says so.
func TestAVoteOnNoRecap(t *testing.T) {
	r := newRig(t)
	w := r.click(t, "1", voteUp, "999")
	if !strings.Contains(w.All(), "vote") {
		t.Fatal(w.All())
	}
}

// One member across several recaps is still one member.
func TestOneMemberAcrossRecaps(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	for _, id := range []string{"500", "501", "502"} {
		r.store.runs = append(r.store.runs, Run{GuildID: guild, ChannelID: general, MessageID: id, CreatedAt: now, Highlights: 2})
	}
	r.engine.out = notesJSON("one member's taste")
	for _, id := range []string{"500", "501", "502"} {
		r.click(t, "1", voteDown, id)
		r.click(t, "1", voteMark, id, "0", "1")
	}
	if r.engine.asked() != 0 {
		t.Fatal("one member across three recaps proposed a rewrite")
	}
}

// With the learning budget spent, feedback waits: no call, no stamp.
func TestNoBudgetKeepsTheFeedback(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.noKey = true
	for _, u := range []string{"1", "2", "3", "4", "5"} {
		r.click(t, u, voteUp, "500")
	}
	if r.engine.asked() != 0 || !r.store.cfg.ProposedAt.IsZero() {
		t.Fatal("spent the wait with no budget")
	}
}

// A champion with nothing postable loses to a rival that has something,
// without a judge and without touching the notes.
func TestAnUnpostableChampionGivesWay(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.cfg.Notes, r.store.cfg.Candidate = "- old", "- new"
	champ := strings.Replace(good("m1"), "the patch split the room", "badword", 1)
	rival := strings.Replace(good("m3"), "the patch split the room", "the rival highlight", 1)
	r.engine.outs = []string{champ, rival}
	w := r.show(t, member)
	if r.engine.asked() != 2 || !strings.Contains(w.All(), "the rival highlight") || r.store.cfg.Notes != "- old" {
		t.Fatalf("asked %d notes %q", r.engine.asked(), r.store.cfg.Notes)
	}
}

// The noise picker offers only what the embed shows.
func TestThePickerMatchesTheEmbed(t *testing.T) {
	var r recap
	for i := range 10 {
		r.highlights = append(r.highlights, highlight{title: fmt.Sprint("topic ", i), body: strings.Repeat("words ", 115),
			links: []message{{id: "21", channelID: general}}})
	}
	shown := fit(guild, r)
	if len(shown) == 10 || len(shown) == 0 {
		t.Fatalf("%d shown", len(shown))
	}
	r.highlights = shown
	b, _ := json.Marshal(feedback(outcome{recap: r}))
	if strings.Contains(string(b), fmt.Sprintf(`"value":"%d"`, len(shown))) {
		t.Fatal("the picker offers a highlight the embed doesn't show")
	}
}

// A failed attempt starts the wait but keeps the feedback: after the wait,
// what was said before still counts.
func TestAFailedAttemptKeepsTheFeedback(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.out = "not json"
	for _, u := range []string{"1", "2", "3", "4", "5"} {
		r.click(t, u, voteUp, "500")
	}
	r.store.cfg.ProposedAt = now.Add(-25 * time.Hour)
	r.engine.out = notesJSON("leave out greetings")
	r.click(t, "6", voteUp, "500")
	if r.store.cfg.Candidate == "" {
		t.Fatal("the feedback before a failed attempt was thrown away")
	}
}

// A reset during a tournament isn't undone by it.
func TestPlayedOnlyForTheCandidateThatCompeted(t *testing.T) {
	r := newRig(t)
	_ = r.store.Played(t.Context(), guild, "- gone", now)
	if !r.store.cfg.TournamentAt.IsZero() {
		t.Fatal("a tournament for a candidate since reset marked the day")
	}
}
