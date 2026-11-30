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
		for _, table := range []string{"recaps_config", "recaps_runs"} {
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
	n, err := s.PruneBefore(ctx, day.Add(-24*time.Hour))
	ok(err)
	if n < 1 {
		t.Fatalf("pruned %d", n)
	}
}
