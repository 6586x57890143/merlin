package statistics

import (
	"context"
	"testing"
	"time"
)

// TestActiveSaysWhatTheCountsCover: who posted in the window, and coverage
// from the later of counting's start and the retention cutoff, since rows
// older than retention are gone and their silence is not real.
func TestActiveSaysWhatTheCountsCover(t *testing.T) {
	store := newFakeStore()
	p := newTestPlugin(store, nil)
	now := p.now()
	store.hourly[bucketKey{"1", "c", "talker", now.Add(-2 * time.Hour).Truncate(time.Hour)}] = 3
	store.hourly[bucketKey{"1", "c", "old", now.AddDate(0, 0, -20).Truncate(time.Hour)}] = 1
	store.config["1"] = Config{GuildID: "1", RetentionDays: 3, LiveSince: now.AddDate(0, -6, 0)}

	active, covered, err := p.Active(context.Background(), "1", now.AddDate(0, 0, -7))
	if err != nil {
		t.Fatal(err)
	}
	if !active["talker"] || active["old"] {
		t.Fatalf("active: %v", active)
	}
	if want := now.AddDate(0, 0, -3).Truncate(time.Hour); !covered.Equal(want) {
		t.Fatalf("covered from %v, want the retention cutoff %v", covered, want)
	}

	store.config["1"] = Config{GuildID: "1", RetentionDays: 90, LiveSince: now.AddDate(0, 0, -30)}
	if _, covered, _ := p.Active(context.Background(), "1", now); !covered.Equal(now.AddDate(0, 0, -30)) {
		t.Fatalf("covered from %v, want live_since", covered)
	}
}
