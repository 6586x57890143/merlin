package statistics

import (
	"context"
	"errors"
	"testing"
	"time"
)

// TestActiveSaysWhatTheCountsCover: who posted in the window, and coverage
// from the latest of counting's start, the retention cutoff, and the day
// after the last whole day in which nothing was counted at all.
func TestActiveSaysWhatTheCountsCover(t *testing.T) {
	store := newFakeStore()
	p := newTestPlugin(store, nil)
	now := p.now()
	// Somebody every day for a month, so no day reads as not counting.
	for d := 1; d <= 30; d++ {
		store.hourly[bucketKey{"1", "c", "regular", now.AddDate(0, 0, -d).Truncate(time.Hour)}] = 1
	}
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

	store.config["1"] = Config{GuildID: "1", RetentionDays: 90, LiveSince: now.AddDate(0, 0, -25)}
	if got, err := p.Coverage(context.Background(), "1"); err != nil || !got.Equal(now.AddDate(0, 0, -25)) {
		t.Fatalf("covered from %v, want live_since", got)
	}
}

// TestCoverageSkipsPastAnEmptyDay: statistics off for a while leaves whole
// days with nothing, which must not read as a server where nobody spoke.
func TestCoverageSkipsPastAnEmptyDay(t *testing.T) {
	store := newFakeStore()
	p := newTestPlugin(store, nil)
	now := p.now()
	day := 24 * time.Hour
	for d := 1; d <= 30; d++ {
		if d == 5 || d == 6 {
			continue // off for two days
		}
		store.hourly[bucketKey{"1", "c", "regular", now.AddDate(0, 0, -d).Truncate(time.Hour)}] = 1
	}
	store.config["1"] = Config{GuildID: "1", RetentionDays: 90, LiveSince: now.AddDate(0, 0, -25)}
	got, err := p.Coverage(context.Background(), "1")
	if err != nil {
		t.Fatal(err)
	}
	if want := now.AddDate(0, 0, -5).Truncate(day).Add(day); !got.Equal(want) {
		t.Fatalf("covered from %v, want the day after the gap %v", got, want)
	}
}

// TestCoverageUnreadableIsAnError: a failed read is not "statistics off".
func TestCoverageUnreadableIsAnError(t *testing.T) {
	store := newFakeStore()
	p := newTestPlugin(store, nil)
	store.config["1"] = Config{GuildID: "1", RetentionDays: 90, LiveSince: p.now().AddDate(0, 0, -25)}
	store.reportErr = nil
	store.daysErr = errors.New("timeout")
	if _, err := p.Coverage(context.Background(), "1"); err == nil {
		t.Fatal("expected an error")
	}
}
