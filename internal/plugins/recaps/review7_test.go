package recaps

import (
	"strings"
	"testing"
	"time"
)

// A rewrite that fails still starts the wait: the next click pays nothing.
func TestAFailedRewriteWaits(t *testing.T) {
	r := newRig(t)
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
	_ = r.store.ResetNotes(t.Context(), guild)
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
