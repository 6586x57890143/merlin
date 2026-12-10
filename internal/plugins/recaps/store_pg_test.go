package recaps

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/6586x57890143/merlin/internal/dbtest"
)

func TestPostgresStore(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	s := NewPostgresStore(pool)
	const g = "recaps-test"
	clear := func() {
		for _, table := range []string{"recaps_config", "recaps_runs", "recaps_pronouns"} {
			if _, err := pool.Exec(ctx, `DELETE FROM `+table+` WHERE guild_id LIKE $1`, g+"%"); err != nil {
				t.Fatal(err)
			}
		}
	}
	clear()
	t.Cleanup(clear)
	ok := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}

	c, err := s.Config(ctx, g)
	ok(err)
	if c.Enabled || c.FreshMinutes != defaultFresh || len(c.ExemptChannelIDs) != 0 {
		t.Fatalf("a guild with no row has %+v", c)
	}
	// Each setter makes the row, and leaves the other settings alone.
	ok(s.SetExempt(ctx, g, "c1", true))
	ok(s.SetExempt(ctx, g, "c2", true))
	ok(s.SetExempt(ctx, g, "c1", false))
	ok(s.SetOptOut(ctx, g, "u1", true))
	ok(s.SetEnabled(ctx, g, true))
	ok(s.SetFocus(ctx, g, "art"))
	ok(s.SetFresh(ctx, g, 180))
	c, err = s.Config(ctx, g)
	ok(err)
	if !c.Enabled || c.Focus != "art" || c.FreshMinutes != 180 || !slices.Equal(c.ExemptChannelIDs, []string{"c2"}) || !slices.Equal(c.OptOutUserIDs, []string{"u1"}) {
		t.Fatalf("%+v", c)
	}
	// Each member's own, per guild; the last set stands, and "" forgets it.
	ok(s.SetPronouns(ctx, g, "u1", setHe))
	ok(s.SetPronouns(ctx, g, "u1", setShe))
	ok(s.SetPronouns(ctx, g, "u2", nameOnly))
	ok(s.SetPronouns(ctx, g, "u2", ""))
	ok(s.SetPronouns(ctx, g+"-other", "u3", setThey))
	if got, err := s.Pronouns(ctx, g); err != nil || len(got) != 1 || got["u1"] != setShe {
		t.Fatalf("pronouns %v, %v", got, err)
	}
	if got, err := s.Pronouns(ctx, g+"-none"); err != nil || got == nil {
		t.Fatalf("nobody's pronouns must be empty, not unknown: %v, %v", got, err)
	}
	for _, set := range pronounSets {
		ok(s.SetPronouns(ctx, g, "u1", set))
	}
	if err := s.SetPronouns(ctx, g, "u1", "a message"); err == nil {
		t.Error("free text was stored as pronouns")
	}
	if err := s.SetFresh(ctx, g, 2); err == nil {
		t.Error("a fresh window under five minutes was stored")
	}

	if _, has, err := s.Latest(ctx, g, ""); err != nil || has {
		t.Fatalf("a guild with no runs has a latest: %v", err)
	}
	day := time.Now().UTC().Truncate(time.Second)
	ok(s.AddRun(ctx, Run{GuildID: g, ChannelID: "c", MessageID: "m1", CreatedAt: day.Add(-2 * time.Hour), WindowHours: 24, Tier: "normal", Read: 10, Kept: 5, Sent: 4, Highlights: 3, Cost: 0.01}))
	ok(s.AddRun(ctx, Run{GuildID: g, ChannelID: "c", CreatedAt: day.Add(-time.Hour), WindowHours: 12, Tier: "busy", Cost: 0.02}))
	ok(s.AddRun(ctx, Run{GuildID: g, ChannelID: "c", MessageID: "m0", CreatedAt: day.Add(-48 * time.Hour), WindowHours: 24, Tier: "light", Cost: 0.04}))
	if _, has, err := s.Latest(ctx, g, "elsewhere"); err != nil || has {
		t.Fatalf("a channel with no recap has one: %v", err)
	}
	last, has, err := s.Latest(ctx, g, "c")
	ok(err)
	if !has || last.MessageID != "m1" || last.Tier != "normal" || last.Highlights != 3 || !last.CreatedAt.Equal(day.Add(-2*time.Hour)) {
		t.Fatalf("latest %+v", last)
	}
	sp, err := s.SpentSince(ctx, g, day.Add(-24*time.Hour))
	ok(err)
	if sp.Recaps != 1 || sp.Calls != 2 || sp.Cost < 0.0299 || sp.Cost > 0.0301 {
		t.Fatalf("spend %+v", sp)
	}
	// Feedback: one row a member, useful and noise kept apart.
	if r, has, err := s.Posted(ctx, g, "m1"); err != nil || !has || r.ChannelID != "c" || r.Highlights != 3 {
		t.Fatalf("posted %+v %v %v", r, has, err)
	}
	if _, has, _ := s.Posted(ctx, g, "nope"); has {
		t.Fatal("a message that is no recap is one")
	}
	yes, no := true, false
	vote := func(user string, useful *bool, noise []int) []int {
		t.Helper()
		marked, err := s.Vote(ctx, g, "m1", user, useful, noise, day)
		ok(err)
		return marked
	}
	vote("u1", &yes, nil)
	vote("u1", nil, []int{0, 1})
	if marked := vote("u1", nil, []int{0, 2}); !slices.Equal(marked, []int{0, 2}) {
		t.Fatalf("a pick did not replace the last: %v", marked)
	}
	vote("u1", &no, nil)
	vote("u2", nil, []int{2})
	vote("u3", nil, nil)
	vs, err := s.Verdicts(ctx, g, day.Add(-3*time.Hour))
	ok(err)
	if len(vs) != 1 || vs[0].ChannelID != "c" || vs[0].Useful != 0 || vs[0].NotUseful != 1 || vs[0].Noise[0] != 1 || vs[0].Noise[2] != 2 {
		t.Fatalf("verdicts %+v", vs)
	}
	// What was wrong is apart from all of it: it makes no verdict and no
	// voter, and leaves what a member said and when alone.
	ok(s.MarkWrong(ctx, g, "m1", "u4", []int{0, 1}, day))
	ok(s.MarkWrong(ctx, g, "m1", "u1", []int{1}, day.Add(time.Hour)))
	ok(s.MarkWrong(ctx, g, "m1", "u2", []int{2}, day))
	ok(s.MarkWrong(ctx, g, "m1", "u2", []int{}, day))
	if again, err := s.Verdicts(ctx, g, day.Add(-3*time.Hour)); err != nil || len(again) != 1 || again[0].NotUseful != 1 || again[0].Noise[2] != 2 {
		t.Fatalf("wrong marks moved the verdicts: %+v %v", again, err)
	}
	var at time.Time
	ok(pool.QueryRow(ctx, `SELECT at FROM recaps_feedback WHERE guild_id = $1 AND user_id = 'u1'`, g).Scan(&at))
	if !at.Equal(day) {
		t.Fatalf("a wrong mark moved a vote's time to %v", at)
	}
	w, err := s.WrongSince(ctx, g, day.Add(-3*time.Hour))
	ok(err)
	if w.Posted != 3 || w.Marked != 2 || len(w.Worst) != 1 || w.Worst[0] != (WrongRecap{ChannelID: "c", MessageID: "m1", Marks: 3}) {
		t.Fatalf("wrong %+v", w)
	}
	if w, err := s.WrongSince(ctx, g, day); err != nil || w.Posted != 0 || w.Marked != 0 {
		t.Fatalf("recaps from before counted: %+v %v", w, err)
	}
	// Notes: proposed, settled only for the candidate that competed, reset.
	propose := func(notes string, at time.Time) {
		t.Helper()
		read, err := s.Config(ctx, g)
		ok(err)
		if took, err := s.Stamp(ctx, g, read, at); err != nil || !took {
			t.Fatal("stamp did not take", err)
		}
		if took, err := s.Propose(ctx, g, notes, at); err != nil || !took {
			t.Fatal("propose did not take", err)
		}
	}
	before, err := s.Config(ctx, g)
	ok(err)
	propose("- a", day)
	if took, err := s.Stamp(ctx, g, before, day.Add(time.Minute)); err != nil || took {
		t.Fatal("a stamp from a stale read took", err)
	}
	if applied, err := s.Settle(ctx, g, "- other", true, day); err != nil || applied {
		t.Fatal("a stale settle applied", err)
	}
	c, err = s.Config(ctx, g)
	ok(err)
	if c.Candidate != "- a" || c.Notes != "" || !c.ProposedAt.Equal(day) {
		t.Fatalf("a stale settle took: %+v", c)
	}
	if applied, err := s.Settle(ctx, g, "- a", true, day); err != nil || !applied {
		t.Fatal("settle did not apply", err)
	}
	c, err = s.Config(ctx, g)
	ok(err)
	if c.Notes != "- a" || c.Candidate != "" || !c.RevisedAt.Equal(day) || !c.TournamentAt.Equal(day) {
		t.Fatalf("settled %+v", c)
	}
	propose("- b", day.Add(30*time.Minute))
	if _, err := s.Settle(ctx, g, "- b", false, day.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	ok(s.Played(ctx, g, "", day.Add(2*time.Hour)))
	c, err = s.Config(ctx, g)
	ok(err)
	if c.Notes != "- a" || c.Candidate != "" || !c.TournamentAt.Equal(day.Add(2*time.Hour)) {
		t.Fatalf("lost %+v", c)
	}
	ok(s.ResetNotes(ctx, g, day.Add(3*time.Hour)))
	if c, _ = s.Config(ctx, g); c.Notes != "" || !c.ProposedAt.IsZero() || !c.RevisedAt.Equal(day.Add(3*time.Hour)) {
		t.Fatalf("reset %+v", c)
	}
	// A proposal takes only if nothing moved since its stamp.
	stamp := day.Add(4 * time.Hour)
	read, err := s.Config(ctx, g)
	ok(err)
	if took, err := s.Stamp(ctx, g, read, stamp); err != nil || !took {
		t.Fatal("stamp after reset did not take", err)
	}
	if took, err := s.Propose(ctx, g, "- c", stamp.Add(time.Second)); err != nil || took {
		t.Fatal("a proposal took over another's stamp", err)
	}
	if took, err := s.Propose(ctx, g, "- c", stamp); err != nil || !took {
		t.Fatal("a proposal did not take", err)
	}
	if n, err := s.Voters(ctx, g, day.Add(-48*time.Hour), nil); err != nil || n != 2 {
		t.Fatalf("voters %d %v", n, err)
	}
	if _, err := pool.Exec(ctx, `DELETE FROM recaps_feedback WHERE guild_id = $1`, g); err != nil {
		t.Fatal(err)
	}

	n, err := s.PruneBefore(ctx, day.Add(-24*time.Hour))
	ok(err)
	if n < 1 {
		t.Fatalf("pruned %d", n)
	}
}

// A click after a tournament starts the member over: old marks don't ride
// the new click past it.
func TestOldMarksAreClearedAfterATournament(t *testing.T) {
	pool := dbtest.Pool(t)
	ctx := context.Background()
	s := NewPostgresStore(pool)
	const g = "recaps-test-marks"
	clear := func() {
		for _, table := range []string{"recaps_config", "recaps_runs", "recaps_feedback"} {
			if _, err := pool.Exec(ctx, `DELETE FROM `+table+` WHERE guild_id = $1`, g); err != nil {
				t.Fatal(err)
			}
		}
	}
	clear()
	t.Cleanup(clear)
	day := time.Now().UTC().Truncate(time.Second)
	if err := s.SetEnabled(ctx, g, true); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Vote(ctx, g, "m", "u", nil, []int{0, 1}, day.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if err := s.Played(ctx, g, "", day.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	yes := true
	marked, err := s.Vote(ctx, g, "m", "u", &yes, nil, day)
	if err != nil || len(marked) != 0 {
		t.Fatalf("old marks rode a new click past a tournament: %v %v", marked, err)
	}
}
