package recaps

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
)

// The recap is booked the moment it is up: the audit, written after, finds
// the run already there, as would a vote clicked a moment later.
func TestARecapIsBookedBeforeItIsAudited(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = good("m1")
	seen := false
	r.p.audit = auditFunc(func(action string) {
		if action == "recaps.posted" {
			r.store.mu.Lock()
			seen = len(r.store.runs) == 1 && r.store.runs[0].MessageID != ""
			r.store.mu.Unlock()
		}
	})
	r.show(t, member)
	if !seen || len(r.store.runs) != 1 {
		t.Fatalf("booked before the audit %v, runs %d", seen, len(r.store.runs))
	}
}

type auditFunc func(action string)

func (f auditFunc) Record(_ context.Context, _, _, action, _, _ string) error {
	f(action)
	return nil
}

var _ core.AuditWriter = auditFunc(nil)

// A topic whose highlight aimod blocked is not taught as one the model left
// out.
func TestABlockedTopicIsNotNoise(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = strings.Replace(good("m1"), "the patch split the room", "badword", 1)
	r.show(t, member)
	for text, worth := range r.engine.taught {
		if !worth {
			t.Fatalf("taught %q as noise though the model wrote about it", text)
		}
	}
}

// A candidate that lost isn't proposed again from the same feedback.
func TestALoserIsNotProposedAgain(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = map[snowflake.ID]string{500: "a day\n\n**the patch argument**\nbody"}
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now.Add(-48 * time.Hour), Highlights: 1}}
	r.engine.out = notesJSON("the same rewrite")
	r.p.now = func() time.Time { return now.Add(-26 * time.Hour) }
	for _, u := range []string{"1", "2", "3", "4", "5"} {
		r.click(t, u, voteUp, "500")
	}
	r.p.now = func() time.Time { return now }
	if r.store.cfg.Candidate == "" {
		t.Fatal("no first proposal")
	}
	// It competed and lost; a day on, no new feedback.
	_, _ = r.store.Settle(t.Context(), guild, r.store.cfg.Candidate, false, now)
	r.store.cfg.ProposedAt = now.Add(-25 * time.Hour)
	asked := r.engine.asked()
	r.click(t, "1", voteUp, "500")
	if r.engine.asked() != asked {
		t.Fatal("the same feedback was paid for again after a loss")
	}
}

// The judge reads what would be posted, with people as aliases: no IDs.
func TestTheJudgeReadsWhatWouldBePosted(t *testing.T) {
	pk := packedFor()
	r := recap{headline: "a day with <@11>", highlights: []highlight{{title: "t", body: "<@12> and <@99> argued"}}}
	got := judged(r, pk)
	if got != "a day with {u1}\n- t: {u2} and someone argued" {
		t.Fatalf("%q", got)
	}
}

// With recaps switched off, votes are refused and nothing is learnt.
func TestNoVotesWhileOff(t *testing.T) {
	r := newRig(t)
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.store.cfg.Enabled = false
	r.click(t, "1", voteUp, "500")
	if len(r.store.votes) != 0 {
		t.Fatal("a vote was saved while recaps were off")
	}
}

// A recap in a staff room is for its readers: its votes never shape the
// guild's notes.
func TestAStaffRecapTeachesNothing(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: staff, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.out = notesJSON("staff matters")
	for _, u := range []string{"1", "2", "3", "4", "5"} {
		r.click(t, u, voteUp, "500")
	}
	if r.engine.asked() != 0 {
		t.Fatal("a staff room's recap shaped the notes")
	}
}
