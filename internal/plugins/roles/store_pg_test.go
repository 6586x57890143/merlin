package roles

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/6586x57890143/merlin/internal/dbtest"
)

func TestDeleteGrantPrunesJailSnapshotAtomically(t *testing.T) {
	pool := dbtest.Pool(t)
	store := NewPostgresStore(pool)
	ctx, guild := context.Background(), t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM role_jails WHERE guild_id=$1`, guild)
		_, _ = pool.Exec(ctx, `DELETE FROM role_grants WHERE guild_id=$1`, guild)
	})
	if err := store.InsertJail(ctx, JailRecord{GuildID: guild, UserID: "u1", JailRoleID: "marker", SnapshotRoleIDs: []string{"member", "temporary"}, JailedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.InsertGrant(ctx, GrantRecord{GuildID: guild, UserID: "u1", RoleID: "temporary", GrantedAt: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := store.DeleteGrant(ctx, guild, "u1", "temporary"); err != nil {
		t.Fatal(err)
	}
	if _, ok, err := store.GetGrant(ctx, guild, "u1", "temporary"); ok || err != nil {
		t.Fatalf("grant remains: %t %v", ok, err)
	}
	rec, ok, err := store.GetJail(ctx, guild, "u1")
	if err != nil || !ok || !slices.Equal(rec.SnapshotRoleIDs, []string{"member"}) {
		t.Fatalf("snapshot: %+v %v", rec, err)
	}
}

// The eternal-role copy is the one row in this package with a BYTEA column
// and a NULL-able one, which the in-memory fake cannot vouch for. Skips
// itself when TEST_DATABASE_URL is unset, like every other Postgres test.
func TestEternalRoleRoundTripThroughPostgres(t *testing.T) {
	store := NewPostgresStore(dbtest.Pool(t))
	ctx := context.Background()
	guild := t.Name()
	at := time.Now().UTC().Truncate(time.Second)

	rec := EternalRoleRecord{GuildID: guild, UserID: "u1", OriginRoleID: "r1", RoleID: "r1", Name: "neumale", Color: 0xABCDEF,
		Hoist: true, Mentionable: true, Permissions: 1 << 40, UnicodeEmoji: "", IconHash: "h", Icon: []byte{0x89, 'P', 'N', 'G'}, CapturedAt: at}
	if err := store.PutEternalRole(ctx, rec); err != nil {
		t.Fatalf("put: %v", err)
	}
	// A second member with no icon at all: NULL round-trips as nil.
	if err := store.PutEternalRole(ctx, EternalRoleRecord{GuildID: guild, UserID: "u2", OriginRoleID: "r2", RoleID: "r2", Name: "plain", CapturedAt: at.Add(time.Second)}); err != nil {
		t.Fatalf("put 2: %v", err)
	}

	got, err := store.ListEternalRoles(ctx, guild)
	if err != nil || len(got) != 2 {
		t.Fatalf("list: %v %d", err, len(got))
	}
	g := got[0]
	if g.UserID != "u1" || g.Name != "neumale" || g.Color != 0xABCDEF || !g.Hoist || !g.Mentionable || g.Permissions != 1<<40 ||
		g.IconHash != "h" || string(g.Icon) != "\x89PNG" || !g.CapturedAt.Equal(at) {
		t.Fatalf("row 1 did not round-trip: %+v", g)
	}
	if got[1].Icon != nil {
		t.Fatalf("no icon should read back as nil, got %v", got[1].Icon)
	}

	// Retarget is an upsert on the same key.
	rec.RoleID, rec.IconHash = "r1-new", "h2"
	if err := store.PutEternalRole(ctx, rec); err != nil {
		t.Fatalf("retarget: %v", err)
	}
	got, _ = store.ListEternalRoles(ctx, guild)
	if len(got) != 2 || got[0].RoleID != "r1-new" || got[0].IconHash != "h2" {
		t.Fatalf("retarget did not upsert: %+v", got)
	}

	if err := store.DeleteEternalRole(ctx, guild, "u1", "r1"); err != nil {
		t.Fatalf("delete: %v", err)
	}
	if got, _ = store.ListEternalRoles(ctx, guild); len(got) != 1 || got[0].UserID != "u2" {
		t.Fatalf("delete should drop exactly one row: %+v", got)
	}
	if got, err := store.ListEternalRoles(ctx, "nobody"); err != nil || len(got) != 0 {
		t.Fatalf("unknown guild: %v %v", got, err)
	}
}

// MarkJailApplied moves jailed_at and nothing else, and says so when there
// is no row to move.
func TestMarkJailAppliedThroughPostgres(t *testing.T) {
	store := NewPostgresStore(dbtest.Pool(t))
	ctx := context.Background()
	guild := t.Name()
	at := time.Now().UTC().Truncate(time.Second)
	if err := store.InsertJail(ctx, JailRecord{GuildID: guild, UserID: "u1", SnapshotRoleIDs: []string{"r1"}, JailRoleID: "j", JailedAt: at}); err != nil {
		t.Fatalf("insert: %v", err)
	}
	later := at.Add(time.Hour)
	if err := store.MarkJailApplied(ctx, guild, "u1", later); err != nil {
		t.Fatalf("mark: %v", err)
	}
	got, _, err := store.GetJail(ctx, guild, "u1")
	if err != nil || !got.JailedAt.Equal(later) || len(got.SnapshotRoleIDs) != 1 || got.JailRoleID != "j" {
		t.Fatalf("after mark: %+v %v", got, err)
	}
	if err := store.MarkJailApplied(ctx, guild, "nobody", later); !errors.Is(err, ErrNotJailed) {
		t.Fatalf("missing row: %v, want ErrNotJailed", err)
	}
}

func TestSupporterReminderIsClaimedOnceThroughPostgres(t *testing.T) {
	store := NewPostgresStore(dbtest.Pool(t))
	ctx := context.Background()
	until := time.Date(2026, 11, 25, 14, 0, 0, 0, time.UTC)
	user := strconv.FormatInt(time.Now().UnixNano(), 10) // a rerun against the same database starts clean
	for i, want := range []bool{true, false} {
		if got, err := store.ClaimSupporterReminder(ctx, user, until); err != nil || got != want {
			t.Fatalf("claim %d: %v %v, want %v", i, got, err, want)
		}
	}
	if got, err := store.ClaimSupporterReminder(ctx, user, until.AddDate(0, 1, 0)); err != nil || !got {
		t.Fatalf("a later period: %v %v", got, err)
	}
}

// TestZipStoreThroughPostgres: defaults before anything is saved, each
// setter touching only its column, a run recorded, and unzips read back by
// time and pruned.
func TestZipStoreThroughPostgres(t *testing.T) {
	pool := dbtest.Pool(t)
	zs := NewPostgresZipStore(pool)
	ctx, guild := context.Background(), t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM roles_zip_config WHERE guild_id=$1`, guild)
		_, _ = pool.Exec(ctx, `DELETE FROM roles_zip_unzipped WHERE guild_id=$1`, guild)
	})
	if c, err := zs.ZipConfig(ctx, guild); err != nil || c.InactiveDays != defaultInactiveDays || c.LastRunAt != nil {
		t.Fatalf("defaults: %+v %v", c, err)
	}
	now := time.Now().UTC().Truncate(time.Second)
	for _, err := range []error{
		zs.SetZipSource(ctx, guild, "src"), zs.SetZipCopy(ctx, guild, "cp", "old"), zs.SetZipDays(ctx, guild, 14), zs.SetZipFirstRun(ctx, guild, now),
		zs.FinishRezip(ctx, guild, now, 3),
	} {
		if err != nil {
			t.Fatal(err)
		}
	}
	c, err := zs.ZipConfig(ctx, guild)
	if err != nil || c.SourceRoleID != "src" || c.CopyRoleID != "cp" || c.PrevCopyRoleID != "old" || c.InactiveDays != 14 || c.FirstRunAt == nil || !c.FirstRunAt.Equal(now) || c.LastZipped != 3 || c.LastRunAt == nil || !c.LastRunAt.Equal(now) {
		t.Fatalf("round trip: %+v %v", c, err)
	}
	if err := zs.SetZipDays(ctx, guild, 0); err == nil {
		t.Fatal("the CHECK should refuse a zero-day window")
	}
	_ = zs.MarkUnzipped(ctx, guild, "old", now.AddDate(0, 0, -10))
	_ = zs.MarkUnzipped(ctx, guild, "new", now.Add(-time.Hour))
	got, err := zs.UnzippedSince(ctx, guild, now.AddDate(0, 0, -7))
	if err != nil || !got["new"] || got["old"] {
		t.Fatalf("unzipped since: %v %v", got, err)
	}
	if err := zs.PruneUnzipped(ctx, now.AddDate(0, 0, -7)); err != nil {
		t.Fatal(err)
	}
	if got, _ := zs.UnzippedSince(ctx, guild, now.AddDate(-1, 0, 0)); got["old"] || !got["new"] {
		t.Fatalf("prune: %v", got)
	}
}

// TestZipRowsThroughPostgres: the sweep's list leaves the bag out, and a
// remade bag takes every row with it, past any bound.
func TestZipRowsThroughPostgres(t *testing.T) {
	pool := dbtest.Pool(t)
	store := NewPostgresStore(pool)
	ctx, guild := context.Background(), t.Name()
	t.Cleanup(func() { _, _ = pool.Exec(ctx, `DELETE FROM role_jails WHERE guild_id=$1`, guild) })
	now := time.Now()
	for i := range maxActiveJailChecks + 5 {
		if err := store.InsertJail(ctx, JailRecord{GuildID: guild, UserID: "z" + strconv.Itoa(i), JailRoleID: "bag", JailedAt: now}); err != nil {
			t.Fatal(err)
		}
	}
	if err := store.InsertJail(ctx, JailRecord{GuildID: guild, UserID: "j", JailRoleID: "nest", JailedAt: now.Add(-time.Hour)}); err != nil {
		t.Fatal(err)
	}
	got, err := store.ActiveJails(ctx, guild, now, "bag")
	if err != nil || len(got) != 1 || got[0].UserID != "j" {
		t.Fatalf("sweep list: %+v %v", got, err)
	}
	if users, err := store.JailUsers(ctx, guild, "bag"); err != nil || len(users) != maxActiveJailChecks+5 {
		t.Fatalf("jail users %d %v", len(users), err)
	}
	moved, err := store.RetargetJails(ctx, guild, "bag", "bag2")
	if err != nil || len(moved) != maxActiveJailChecks+5 {
		t.Fatalf("moved %d %v", len(moved), err)
	}
	if rec, _, _ := store.GetJail(ctx, guild, "j"); rec.JailRoleID != "nest" {
		t.Fatal("retarget touched another marker")
	}
	zs := NewPostgresZipStore(pool)
	if held, err := zs.Zipped(ctx, guild, "bag2"); err != nil || !held {
		t.Fatalf("zipped: %v %v", held, err)
	}
	if held, _ := zs.Zipped(ctx, guild, "bag"); held {
		t.Fatal("nothing should be left on the old bag")
	}
	at := now.Add(time.Minute).UTC().Truncate(time.Microsecond)
	if err := store.RestampJail(ctx, guild, "z0", "mod", "raid", at); err != nil {
		t.Fatal(err)
	}
	if rec, _, _ := store.GetJail(ctx, guild, "z0"); rec.JailedBy != "mod" || rec.Reason != "raid" || !rec.JailedAt.Equal(at) {
		t.Fatalf("restamp: %+v", rec)
	}
	if err := store.RestampJail(ctx, guild, "nobody", "m", "r", at); !errors.Is(err, ErrNotJailed) {
		t.Fatalf("restamp of nobody: %v", err)
	}
}
