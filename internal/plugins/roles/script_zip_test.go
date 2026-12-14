package roles

import (
	"bytes"
	"context"
	"errors"
	"image/gif"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/scheduler"
)

// --- fakes ---

type fakeZipStore struct {
	jails    *fakeStore
	mu       sync.Mutex
	cfg      map[string]ZipConfig
	unzipped map[string]time.Time // guild:user
	err      error
}

func newFakeZipStore() *fakeZipStore {
	return &fakeZipStore{cfg: map[string]ZipConfig{}, unzipped: map[string]time.Time{}}
}

func (f *fakeZipStore) ZipConfig(_ context.Context, g string) (ZipConfig, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.err != nil {
		return ZipConfig{}, f.err
	}
	c, ok := f.cfg[g]
	if !ok {
		c.InactiveDays = defaultInactiveDays
	}
	return c, nil
}

func (f *fakeZipStore) update(g string, fn func(*ZipConfig)) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c, ok := f.cfg[g]
	if !ok {
		c.InactiveDays = defaultInactiveDays
	}
	fn(&c)
	f.cfg[g] = c
	return nil
}

func (f *fakeZipStore) SetZipSource(_ context.Context, g, id string) error {
	return f.update(g, func(c *ZipConfig) { c.SourceRoleID = id })
}
func (f *fakeZipStore) SetZipCopy(_ context.Context, g, id string) error {
	return f.update(g, func(c *ZipConfig) { c.CopyRoleID = id })
}
func (f *fakeZipStore) SetZipFirstRun(_ context.Context, g string, at time.Time) error {
	return f.update(g, func(c *ZipConfig) { c.FirstRunAt = &at })
}
func (f *fakeZipStore) SetZipDays(_ context.Context, g string, d int) error {
	return f.update(g, func(c *ZipConfig) { c.InactiveDays = d })
}
func (f *fakeZipStore) FinishRezip(_ context.Context, g string, at time.Time, n int) error {
	return f.update(g, func(c *ZipConfig) { c.LastRunAt, c.LastZipped = &at, n })
}
func (f *fakeZipStore) MarkUnzipped(_ context.Context, g, u string, at time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.unzipped[g+":"+u] = at
	return nil
}
func (f *fakeZipStore) UnzippedSince(_ context.Context, g string, since time.Time) (map[string]bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := map[string]bool{}
	for k, at := range f.unzipped {
		if gg, u, _ := strings.Cut(k, ":"); gg == g && !at.Before(since) {
			out[u] = true
		}
	}
	return out, nil
}
func (f *fakeZipStore) PruneUnzipped(context.Context, time.Time) error { return nil }

type fakeActivity struct {
	active   map[string]bool
	counting time.Time
	err      error
}

func (f *fakeActivity) Active(context.Context, string, time.Time) (map[string]bool, time.Time, error) {
	return f.active, f.counting, f.err
}

func (f *fakeActivity) Coverage(context.Context, string) (time.Time, error) { return f.counting, f.err }

// --- fixture ---

const (
	zg      = "7000001"
	human   = "7000350"
	ziploc  = "7000360"
	zipRoom = "7000611"
	general = "7000612"
)

// rezipNow is a Monday a minute after the rezippening.
var rezipNow = time.Date(2026, 1, 5, 5, 31, 0, 0, time.UTC)

func zipFixture(t *testing.T) (*Plugin, *fakeOps, *fakeStore, *fakeAudit, *fakePerms, *fakeZipStore, *fakeActivity, *fakeScripts) {
	t.Helper()
	ops, store, settings, audit, perms, sched := newFakeOps(), newFakeStore(), newFakeSettings(), newFakeAudit(), newFakePerms(), newFakeScheduler()
	settings.memberRole[zg] = human
	ops.roles[zg] = []*frole{{ID: human, Name: "Human"}, {ID: ziploc, Name: "A Ziploc Bag", Color: 0x9fd3e6}, {ID: "7000302", Name: "artist"}}
	// The bag sees one room; Human sees general, which the bag is denied.
	ops.channel[zipRoom] = &fch{ID: zipRoom, GuildID: zg, Type: discord.ChannelTypeGuildText, PermissionOverwrites: []*fow{
		{ID: ziploc, Type: discord.PermissionOverwriteTypeRole, Allow: discord.PermissionViewChannel | discord.PermissionSendMessages},
	}}
	ops.channel[general] = &fch{ID: general, GuildID: zg, Type: discord.ChannelTypeGuildText, PermissionOverwrites: []*fow{
		{ID: ziploc, Type: discord.PermissionOverwriteTypeRole, Deny: discord.PermissionViewChannel},
		{ID: human, Type: discord.PermissionOverwriteTypeRole, Allow: discord.PermissionViewChannel},
	}}
	p := newTestPlugin(ops, store, settings, audit, perms, sched)
	p.now = func() time.Time { return rezipNow }
	// merlin herself, able to see everything.
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000901", Name: "merlin", Permissions: discord.PermissionAdministrator})
	ops.setMember(zg, "7000900", []string{"7000901"})
	p.botID = core.ID("7000900")
	scripts := newFakeScripts()
	scripts.on[zg+":"+scriptZip] = true
	p.scripts = scripts
	zs := newFakeZipStore()
	zs.jails = store
	_ = zs.SetZipFirstRun(context.Background(), zg, rezipNow.AddDate(0, 0, -14))
	act := &fakeActivity{active: map[string]bool{"7000150": true}, counting: rezipNow.AddDate(0, -1, 0)}
	p.WithZip(zs, act, nil)
	return p, ops, store, audit, perms, zs, act, scripts
}

func longAgo() time.Time { return rezipNow.AddDate(0, -2, 0) }

func holds(t *testing.T, ops *fakeOps, user string) []string {
	t.Helper()
	m, err := ops.GuildMember(zg, user)
	if err != nil {
		t.Fatal(err)
	}
	return m.Roles
}

// TestRezipBagsOnlyQuietMembers: the rezippening bags exactly the members
// with the access role who joined before the window and were neither
// active nor unzipped in it, never a bot, staff, or anyone already serving
// something; and the bag is merlin's copy, with the original's access.
func TestRezipBagsOnlyQuietMembers(t *testing.T) {
	p, ops, store, audit, perms, zs, _, _ := zipFixture(t)
	rec := &busRecorder{}
	bus := core.NewEventBus(testLogger())
	rec.record(bus)
	p.bus = bus

	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo()) // quiet: bagged
	ops.setMemberJoined(zg, "7000150", []string{human}, longAgo())            // active
	ops.setMemberJoined(zg, "7000160", []string{human}, rezipNow.Add(-time.Hour))
	ops.setMemberJoined(zg, "7000170", []string{"7000302"}, longAgo()) // no access role
	ops.setMemberJoined(zg, "7000180", []string{human}, longAgo())     // staff
	perms.protected["7000180"] = true
	ops.setMemberJoined(zg, "7000190", []string{human}, longAgo()) // unzipped this week
	_ = zs.MarkUnzipped(context.Background(), zg, "7000190", rezipNow.AddDate(0, 0, -1))
	ops.setMemberJoined(zg, "7000195", []string{human}, longAgo()) // a bot
	ops.members[memberKey(zg, "7000195")].User.Bot = true
	ops.setMemberJoined(zg, "7000199", []string{"7000999"}, longAgo()) // jailed already
	_ = store.InsertJail(context.Background(), JailRecord{GuildID: zg, UserID: "7000199", JailRoleID: "7000999", SnapshotRoleIDs: []string{human}})

	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}

	cfg, _ := zs.ZipConfig(context.Background(), zg)
	if cfg.SourceRoleID != ziploc || cfg.CopyRoleID == "" || cfg.CopyRoleID == ziploc {
		t.Fatalf("expected the bag found by name and a separate copy made, got %+v", cfg)
	}
	bag := cfg.CopyRoleID
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{bag}) {
		t.Fatalf("quiet member should hold only the copy, holds %v", got)
	}
	row, ok, _ := store.GetJail(context.Background(), zg, "7000140")
	if !ok || row.JailRoleID != bag || row.ReleaseAt != nil || !slices.Equal(row.SnapshotRoleIDs, []string{human, "7000302"}) {
		t.Fatalf("expected an indefinite zip row with the snapshot, got %+v", row)
	}
	for _, u := range []string{"7000150", "7000160", "7000170", "7000180", "7000190", "7000195"} {
		if _, ok, _ := store.GetJail(context.Background(), zg, u); ok {
			t.Fatalf("%s should not have been bagged", u)
		}
	}
	if row, _, _ := store.GetJail(context.Background(), zg, "7000199"); row.JailRoleID != "7000999" {
		t.Fatalf("an existing sentence must be left alone, got %+v", row)
	}
	// The copy is restricted exactly like the original.
	if ow := ops.overwrites[overwriteKey{zipRoom, bag}]; ow.allow != discord.PermissionViewChannel|discord.PermissionSendMessages {
		t.Fatalf("copy should see the bag's room like the original, got %+v", ow)
	}
	if ow := ops.overwrites[overwriteKey{general, bag}]; ow.deny != discord.PermissionViewChannel {
		t.Fatalf("copy should be denied general like the original, got %+v", ow)
	}
	if n := len(rec.payloads()); n != 0 {
		t.Fatalf("a zip is not a sanction: nothing for the rapsheet, got %d events", n)
	}
	if len(ops.dmSends) != 0 {
		t.Fatalf("nobody is DMed for being zipped, got %v", ops.dmSends)
	}
	if got := auditActions(audit); !slices.Contains(got, "roles.rezippened") {
		t.Fatalf("audit: %v", got)
	}
	if cfg.LastZipped != 1 || cfg.LastRunAt == nil {
		t.Fatalf("run not recorded: %+v", cfg)
	}
	if p.sentenceFor(zg, bag) != zipSentence {
		t.Fatal("the copy's rows should read as zips")
	}
}

// TestRezipRefusesWhatItCannotKnow: no counting over the whole window, a
// window where nobody at all was seen, an unreadable member list and a late
// run all bag nobody.
func TestRezipRefusesWhatItCannotKnow(t *testing.T) {
	cases := map[string]func(*Plugin, *fakeOps, *fakeActivity){
		"statistics off":      func(_ *Plugin, _ *fakeOps, a *fakeActivity) { a.counting = time.Time{} },
		"counting too recent": func(_ *Plugin, _ *fakeOps, a *fakeActivity) { a.counting = rezipNow.AddDate(0, 0, -2) },
		"nobody seen":         func(_ *Plugin, _ *fakeOps, a *fakeActivity) { a.active = map[string]bool{} },
		"member list fails":   func(_ *Plugin, o *fakeOps, _ *fakeActivity) { o.memberListErr = errors.New("no intent") },
		"too late in the week": func(p *Plugin, _ *fakeOps, _ *fakeActivity) {
			p.now = func() time.Time { return rezipNow.Add(7 * time.Hour) }
		},
		"no access role": func(p *Plugin, _ *fakeOps, _ *fakeActivity) {
			p.jailChannelConfig.(*fakeSettings).memberRole[zg] = ""
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			p, ops, store, _, _, _, act, _ := zipFixture(t)
			ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
			setup(p, ops, act)
			_ = p.rezip(context.Background(), zg)
			if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
				t.Fatal("nobody should be bagged")
			}
		})
	}
}

// TestRezipOffDoesNothing: the switch gates the run.
func TestRezipOffDoesNothing(t *testing.T) {
	p, ops, store, _, _, _, _, scripts := zipFixture(t)
	scripts.on[zg+":"+scriptZip] = false
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	_ = p.rezip(context.Background(), zg)
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("script off: nobody bagged")
	}
}

func topInteraction(name string, args ...map[string]any) *core.Ix {
	opts := []any{}
	for _, a := range args {
		opts = append(opts, a)
	}
	return decodeIx(2, zg, "7000140", map[string]any{"id": "6", "name": name, "type": 1, "options": opts}, nil)
}

// TestUnzipGivesEverythingBack: /unzip restores the snapshot, tells nobody
// but the member, records the unzip so next week's run skips them, and
// leaves a bag merlin didn't close alone.
func TestUnzipGivesEverythingBack(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	rec := &busRecorder{}
	bus := core.NewEventBus(testLogger())
	rec.record(bus)
	p.bus = bus
	rt := handlerSession(t)

	p.handleUnzip(context.Background(), topInteraction("unzip"))

	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{human, "7000302"}) {
		t.Fatalf("roles not restored: %v", got)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("row should be gone")
	}
	if got, _ := zs.UnzippedSince(context.Background(), zg, rezipNow.Add(-time.Minute)); !got["7000140"] {
		t.Fatal("unzip not recorded")
	}
	if len(rec.payloads()) != 0 || len(ops.dmSends) != 0 {
		t.Fatalf("unzip is quiet: events %v dms %v", rec.payloads(), ops.dmSends)
	}
	if !rt.said("Unzipped") {
		t.Fatal("expected the unzipped reply")
	}

	// Somebody in the original bag, which staff closed by hand, stays in it.
	ops.setMemberJoined(zg, "7000140", []string{ziploc}, longAgo())
	_ = store.InsertJail(context.Background(), JailRecord{GuildID: zg, UserID: "7000140", JailRoleID: ziploc, SnapshotRoleIDs: []string{human}})
	rt = handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{ziploc}) || !rt.said("Not zipped") {
		t.Fatalf("the original bag is not /unzip's to open: holds %v", got)
	}
}

// TestZipByHand: /zip bags onto the copy, refuses staff, and does not
// double-bag.
func TestZipByHand(t *testing.T) {
	p, ops, store, audit, perms, zs, _, _ := zipFixture(t)
	ops.setMember(zg, "7000140", []string{human})
	ops.setMember(zg, "7000180", []string{human})
	perms.protected["7000180"] = true
	handlerSession(t)

	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140"), userArg("user2", "7000180")))

	cfg, _ := zs.ZipConfig(context.Background(), zg)
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{cfg.CopyRoleID}) {
		t.Fatalf("expected bagged in the copy, holds %v", got)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000180"); ok {
		t.Fatal("staff must not be bagged")
	}
	if got := auditActions(audit); !slices.Contains(got, "roles.zip") {
		t.Fatalf("audit: %v", got)
	}
}

// TestJailFromTheBagIsAFreshJail: a zipped member who is then jailed, by a
// mod or by aimod, leaves the bag for jail, keeps their real snapshot, and
// the jail is recorded as a jail.
func TestJailFromTheBagIsAFreshJail(t *testing.T) {
	for _, auto := range []bool{false, true} {
		p, ops, store, _, _, _, _, _ := zipFixture(t)
		ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
		if err := p.rezip(context.Background(), zg); err != nil {
			t.Fatal(err)
		}
		rec := &busRecorder{}
		bus := core.NewEventBus(testLogger())
		rec.record(bus)
		p.bus = bus
		handlerSession(t)
		if auto {
			if err := p.JailAutomatic(context.Background(), zg, "7000140", 2*time.Hour, "spam", false); err != nil {
				t.Fatal(err)
			}
		} else {
			p.handleJail(context.Background(), rolesInteraction("", "jail", userArg("user", "7000140"), strArg("duration", "2h"), strArg("reason", "spam")))
		}
		row, ok, _ := store.GetJail(context.Background(), zg, "7000140")
		if !ok || p.sentenceFor(zg, row.JailRoleID) != jailSentence || row.ReleaseAt == nil || !slices.Equal(row.SnapshotRoleIDs, []string{human, "7000302"}) {
			t.Fatalf("auto=%v: expected a timed jail keeping the real snapshot, got %+v", auto, row)
		}
		if row.Reason != "spam" || row.Reason == rezipReason || !row.JailedAt.Equal(rezipNow) {
			t.Fatalf("auto=%v: a jail from the bag is restamped as its own, got %+v", auto, row)
		}
		got := rec.payloads()
		if len(got) != 1 || got[0].Kind != "jail" {
			t.Fatalf("auto=%v: expected one jail on the ledger, got %+v", auto, got)
		}
	}
}

// TestMirrorRemovesStaleAccess: an overwrite the original no longer has is
// taken off the copy, and an unchanged one is not rewritten.
func TestMirrorRemovesStaleAccess(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	copyID, err := p.syncZipCopy(context.Background(), zg, true)
	if err != nil {
		t.Fatal(err)
	}
	ops.channel[zipRoom].PermissionOverwrites = slices.DeleteFunc(ops.channel[zipRoom].PermissionOverwrites, func(ow *fow) bool { return ow.ID == ziploc })
	before := ops.permSetCalls
	if _, err := p.mirrorOverwrites(zg, ziploc, copyID); err != nil {
		t.Fatal(err)
	}
	if _, ok := ops.overwrites[overwriteKey{zipRoom, copyID}]; ok {
		t.Fatal("stale copy overwrite should be gone")
	}
	if ops.permSetCalls != before {
		t.Fatalf("unchanged overwrites rewritten: %d writes", ops.permSetCalls-before)
	}
}

// TestRezipJobFollowsTheSwitch: the job exists only while the script is on.
func TestRezipJobFollowsTheSwitch(t *testing.T) {
	p, _, _, _, _, _, _, _ := zipFixture(t)
	sched := p.sched.(*fakeScheduler)
	key := scheduler.JobKey(zg, rezipJob)
	p.reconcileRezip(zg, true)
	if !sched.registered[key] {
		t.Fatal("expected the job registered")
	}
	p.reconcileRezip(zg, false)
	if sched.registered[key] {
		t.Fatal("expected the job gone")
	}
}

func TestLastRezip(t *testing.T) {
	cases := map[time.Time]time.Time{
		time.Date(2026, 1, 5, 5, 30, 0, 0, time.UTC): time.Date(2026, 1, 5, 5, 30, 0, 0, time.UTC),
		time.Date(2026, 1, 5, 5, 29, 0, 0, time.UTC): time.Date(2025, 12, 29, 5, 30, 0, 0, time.UTC),
		time.Date(2026, 1, 8, 12, 0, 0, 0, time.UTC): time.Date(2026, 1, 5, 5, 30, 0, 0, time.UTC),
	}
	for now, want := range cases {
		if got := lastRezip(now); !got.Equal(want) {
			t.Errorf("lastRezip(%v) = %v, want %v", now, got, want)
		}
	}
}

func TestCountdownText(t *testing.T) {
	for d, want := range map[time.Duration]string{
		0:          "0d 00:00:00",
		-time.Hour: "0d 00:00:00",
		6*24*time.Hour + 23*time.Hour + 59*time.Minute + 59*time.Second: "6d 23:59:59",
		90 * time.Second: "0d 00:01:30",
	} {
		if got := countdownText(d); got != want {
			t.Errorf("countdownText(%v) = %q, want %q", d, got, want)
		}
	}
}

// TestCountdownGIF: one frame a second for ten minutes, each a second
// apart, played once, small enough to post; and near the end it stops at
// zero rather than counting past it. ZIP_SAMPLE_DIR keeps a copy to look at.
func TestCountdownGIF(t *testing.T) {
	now := time.Date(2026, 1, 2, 13, 4, 5, 0, time.UTC)
	raw, err := renderCountdown(now, rezipSchedule.Next(now))
	if err != nil {
		t.Fatal(err)
	}
	g, err := gif.DecodeAll(bytes.NewReader(raw))
	if err != nil {
		t.Fatal(err)
	}
	if len(g.Image) != countdownFrames || g.LoopCount != -1 {
		t.Fatalf("frames %d loop %d", len(g.Image), g.LoopCount)
	}
	for i, d := range g.Delay {
		if d != 100 {
			t.Fatalf("frame %d delay %d", i, d)
		}
	}
	if g.Image[0].Bounds().Dx() != cdW || g.Image[1].Bounds().Dx() >= cdW/2 {
		t.Fatalf("first frame should be whole and the next a small patch: %v %v", g.Image[0].Bounds(), g.Image[1].Bounds())
	}
	if len(raw) > 4<<20 {
		t.Fatalf("gif is %d bytes", len(raw))
	}
	if dir := os.Getenv("ZIP_SAMPLE_DIR"); dir != "" {
		_ = os.WriteFile(filepath.Join(dir, countdownFile), raw, 0o644)
	}

	near, err := renderCountdown(now, now.Add(5*time.Second))
	if err != nil {
		t.Fatal(err)
	}
	if g, _ := gif.DecodeAll(bytes.NewReader(near)); len(g.Image) != 6 {
		t.Fatalf("5s out should be 6 frames ending on zero, got %d", len(g.Image))
	}
}

// TestZipCopyCarriesNoModeration: whatever the source role holds, the copy
// /zip hands out carries only what an ordinary member could; a long name is
// cut by character, not byte.
func TestZipCopyCarriesNoModeration(t *testing.T) {
	p, ops, _, _, _, zs, _, _ := zipFixture(t)
	for _, r := range ops.roles[zg] {
		if r.ID == ziploc {
			r.Permissions = discord.PermissionAdministrator | discord.PermissionManageRoles | discord.PermissionBanMembers | discord.PermissionViewChannel
			r.Name = strings.Repeat("ö", 98)
		}
	}
	_ = zs.SetZipSource(context.Background(), zg, ziploc)
	copyID, err := p.syncZipCopy(context.Background(), zg, true)
	if err != nil {
		t.Fatal(err)
	}
	roles, _ := ops.GetRoles(core.ID(zg))
	cp := findRole(roles, copyID)
	if cp.Permissions != discord.PermissionViewChannel|discord.PermissionUseApplicationCommands {
		t.Fatalf("copy permissions %v", cp.Permissions)
	}
	if n := len([]rune(cp.Name)); n != 100 || !utf8.ValidString(cp.Name) {
		t.Fatalf("copy name %q (%d runes)", cp.Name, n)
	}
	if c, _ := zs.ZipConfig(context.Background(), zg); c.CopyRoleID != copyID {
		t.Fatal("copy not saved")
	}
}

// TestZipRefusesAManagedSource: a bot's role can't be the bag.
func TestZipRefusesAManagedSource(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	for _, r := range ops.roles[zg] {
		if r.ID == ziploc {
			r.Managed = true
		}
	}
	if id, err := p.syncZipCopy(context.Background(), zg, true); id != "" || err == nil {
		t.Fatalf("expected a refusal, got %q %v", id, err)
	}
}

// TestUnzipWithTheBagMissing: a zip row on the current bag whose bag
// didn't land is merlin's gap, so /unzip puts the bag back and restores
// everything; somebody staff moved into the server's own bag stays there.
func TestUnzipWithTheBagMissing(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	// The bag was deleted and not (yet) remade: Discord took it off them.
	ops.deleteRole(zg, p.zipCopy(zg))
	ops.setMemberJoined(zg, "7000140", nil, longAgo())
	handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{human, "7000302"}) {
		t.Fatalf("expected everything back, holds %v", got)
	}

	cfg, _ := zs.ZipConfig(context.Background(), zg)
	ops.setMemberJoined(zg, "7000140", []string{ziploc}, longAgo())
	_ = store.InsertJail(context.Background(), JailRecord{GuildID: zg, UserID: "7000140", JailRoleID: cfg.CopyRoleID, SnapshotRoleIDs: []string{human}, JailedBy: core.ActorSystem, Reason: rezipReason})
	rt := handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{ziploc}) || !rt.said("Staff's bag") {
		t.Fatalf("staff's bag must hold, holds %v", got)
	}
}

// TestZipCacheRetriesAFailedRead: one failed config read must not leave
// zips reading as jails for the life of the process.
func TestZipCacheRetriesAFailedRead(t *testing.T) {
	p, _, _, _, _, zs, _, _ := zipFixture(t)
	_ = zs.SetZipCopy(context.Background(), zg, "7000370")
	zs.err = errors.New("timeout")
	if p.sentenceFor(zg, "7000370") != jailSentence {
		t.Fatal("unreadable config reads as jail")
	}
	zs.err = nil
	if p.sentenceFor(zg, "7000370") != jailSentence {
		t.Fatal("a failed read is not retried at once (zipReadBackoff)")
	}
	p.now = func() time.Time { return rezipNow.Add(zipReadBackoff) }
	if p.sentenceFor(zg, "7000370") != zipSentence {
		t.Fatal("the next lookup after the backoff should read the config")
	}
}

// TestZipHasNoCounterpart: a hand-given island role on a zipped member is
// not a move out of the bag.
func TestZipHasNoCounterpart(t *testing.T) {
	p, _, _, _, _, zs, _, _ := zipFixture(t)
	_ = zs.SetZipCopy(context.Background(), zg, "7000370")
	if other, ok := p.counterpartMarker(zg, "7000370"); ok {
		t.Fatalf("zip counterpart %q", other)
	}
}

// TestCountdownCooldown: one public countdown per channel per cooldown.
func TestCountdownCooldown(t *testing.T) {
	var z zipState
	if !z.claimShow("c", rezipNow) || z.claimShow("c", rezipNow.Add(time.Minute)) || !z.claimShow("d", rezipNow) {
		t.Fatal("cooldown per channel")
	}
	if !z.claimShow("c", rezipNow.Add(countdownCooldown)) {
		t.Fatal("allowed again after the cooldown")
	}
}

// TestSweepLeavesZipsOut: the evasion sweep's bounded list skips the bag.
func TestSweepLeavesZipsOut(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	if got, _ := store.ActiveJails(context.Background(), zg, rezipNow, p.zipCopy(zg)); len(got) != 0 {
		t.Fatalf("zip rows in the sweep: %+v (bag %s)", got, cfg.CopyRoleID)
	}
}

// TestOnlyTheRezippeningOpensToUnzip: a mod's /zip, and a row on the bag
// that the rezippening did not write, stay shut to /unzip.
func TestOnlyTheRezippeningOpensToUnzip(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMember(zg, "7000140", []string{human, "7000302"})
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140")))
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	rt := handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{cfg.CopyRoleID}) || !rt.said("Not zipped") {
		t.Fatalf("a hand zip must not open to /unzip: holds %v", got)
	}
	for _, rec := range []JailRecord{
		{JailedBy: core.ActorSystem, Reason: "something else"},
		{JailedBy: "7000101", Reason: rezipReason},
		{JailedBy: core.ActorSystem, Reason: rezipReason, JailRoleID: "7000999"},
	} {
		if rec.JailRoleID == "" {
			rec.JailRoleID = cfg.CopyRoleID
		}
		if p.selfUnzippable(zg, rec) {
			t.Fatalf("%+v should not be self-unzippable", rec)
		}
	}
	_ = store.DeleteJail(context.Background(), zg, "7000140")
}

func zipMessage(user string, roles ...string) discord.Message {
	g := core.ID(zg)
	return discord.Message{ID: 9000001, ChannelID: core.ID(zipRoom), GuildID: &g,
		Author: discord.User{ID: core.ID(user)}, Member: &discord.Member{RoleIDs: core.IDs(roles)}}
}

func waitSends(ops *fakeOps, n int) int {
	for deadline := time.Now().Add(500 * time.Millisecond); time.Now().Before(deadline); {
		ops.mu.Lock()
		got := len(ops.dmSends)
		ops.mu.Unlock()
		if got >= n {
			return got
		}
		time.Sleep(5 * time.Millisecond)
	}
	ops.mu.Lock()
	defer ops.mu.Unlock()
	return len(ops.dmSends)
}

// TestNudgeOnPost: a member the rezippening bagged who posts gets one reply
// pointing at /unzip, as a reply to their message, then nothing for the
// next hour; a hand-zipped member and an ordinary one get nothing.
func TestNudgeOnPost(t *testing.T) {
	p, ops, _, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	ops.setMember(zg, "7000141", []string{human})
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000141")))
	cfg, _ := zs.ZipConfig(context.Background(), zg)

	p.HandleMessage(zipMessage("7000140", cfg.CopyRoleID))
	if waitSends(ops, 1) != 1 {
		t.Fatal("expected one reply")
	}
	ops.mu.Lock()
	sent := ops.dmSends[0]
	ops.mu.Unlock()
	if sent.channelID != zipRoom || !strings.Contains(sent.data.Content, "/unzip") || sent.data.MessageReference == nil {
		t.Fatalf("reply: %+v", sent)
	}
	p.HandleMessage(zipMessage("7000140", cfg.CopyRoleID))
	p.HandleMessage(zipMessage("7000141", cfg.CopyRoleID))
	p.HandleMessage(zipMessage("7000150", human))
	if waitSends(ops, 2) != 1 { // waits out the deadline: nothing more may arrive
		t.Fatal("no second reply within the hour, none for a hand zip or an ordinary member")
	}
}

// TestUnzipGuardHoldsUnderTheClaim: a row that became a jail after
// /unzip's first look is not released, nor is somebody in staff's bag.
func TestUnzipGuardHoldsUnderTheClaim(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	stale, _, _ := store.GetJail(context.Background(), zg, "7000140")
	// A jail lands between the look and the release.
	_ = store.TransferJail(context.Background(), zg, "7000140", "7000999", nil)
	ops.setMemberJoined(zg, "7000140", []string{"7000999"}, longAgo())
	err := p.releaseJailGuarded(context.Background(), zg, "7000140", stale, "7000140", false, p.unzipGuard(zg, ziploc))
	if !errors.Is(err, errNotUnzippable) {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{"7000999"}) {
		t.Fatalf("the jail must hold, holds %v", got)
	}

	cfg, _ := zs.ZipConfig(context.Background(), zg)
	_ = store.TransferJail(context.Background(), zg, "7000140", cfg.CopyRoleID, nil)
	ops.setMemberJoined(zg, "7000140", []string{ziploc}, longAgo())
	err = p.releaseJailGuarded(context.Background(), zg, "7000140", stale, "7000140", false, p.unzipGuard(zg, ziploc))
	if !errors.Is(err, errStaffBag) {
		t.Fatalf("expected staff's bag to hold, got %v", err)
	}
}

// TestMirrorMasksModerationAllows: a channel allow the source carries that
// moderates is not copied onto the bag; its denies are, except one on slash
// commands, which would shut the way out.
func TestMirrorMasksModerationAllows(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.channel[zipRoom].PermissionOverwrites[0].Allow |= discord.PermissionManageMessages | discord.PermissionManageChannels
	ops.channel[zipRoom].PermissionOverwrites[0].Deny = discord.PermissionAttachFiles | discord.PermissionUseApplicationCommands
	copyID, err := p.syncZipCopy(context.Background(), zg, true)
	if err != nil {
		t.Fatal(err)
	}
	ow := ops.overwrites[overwriteKey{zipRoom, copyID}]
	if ow.allow != discord.PermissionViewChannel|discord.PermissionSendMessages || ow.deny != discord.PermissionAttachFiles {
		t.Fatalf("copy overwrite %+v", ow)
	}
}

// TestCopyFollowsTheSource: an edited or swapped source brings the copy's
// name, colour and (safe) permissions along.
func TestCopyFollowsTheSource(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	copyID, _ := p.syncZipCopy(context.Background(), zg, true)
	for _, r := range ops.roles[zg] {
		if r.ID == ziploc {
			r.Name, r.Color, r.Permissions = "The Freezer", 0x123456, discord.PermissionViewChannel|discord.PermissionBanMembers
		}
	}
	if _, err := p.syncZipCopy(context.Background(), zg, true); err != nil {
		t.Fatal(err)
	}
	roles, _ := ops.GetRoles(core.ID(zg))
	cp := findRole(roles, copyID)
	if cp.Name != "The Freezer (auto)" || cp.Color != 0x123456 || cp.Permissions != discord.PermissionViewChannel|discord.PermissionUseApplicationCommands {
		t.Fatalf("copy %+v", cp)
	}
}

// TestForgetGuildReregistersTheRezippening: a re-invite gets its job back.
func TestForgetGuildReregistersTheRezippening(t *testing.T) {
	p, _, _, _, _, _, _, _ := zipFixture(t)
	p.reconcileRezip(zg, true)
	p.ForgetGuild(zg)
	p.zip.mu.Lock()
	still := p.zip.registered[zg]
	p.zip.mu.Unlock()
	if still {
		t.Fatal("ForgetGuild must drop the registration")
	}
}

// TestUnzipLeavesAHandMoveAlone: bag gone and the jail marker on instead
// is a mod's hand; /unzip leaves it to /roles release.
func TestUnzipLeavesAHandMoveAlone(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	p.jailChannelConfig.(*fakeSettings).markerRole[zg] = "7000990"
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	ops.setMemberJoined(zg, "7000140", []string{"7000990"}, longAgo())
	rt := handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{"7000990"}) || !rt.said("Not zipped") {
		t.Fatalf("a hand jail must hold, holds %v", got)
	}
}

// TestAutoJailWaitsOutAnUnzip: aimod's jail landing while /unzip holds
// the member still jails them once the unzip is done.
func TestAutoJailWaitsOutAnUnzip(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000990", Name: "birdjailed"})
	p.jailChannelConfig.(*fakeSettings).markerRole[zg] = "7000990"
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	old := zipRetryWait
	zipRetryWait = 10 * time.Millisecond
	t.Cleanup(func() { zipRetryWait = old })
	key := jailKey(zg, "7000140")
	if !p.claim(key) {
		t.Fatal("claim")
	}
	done := make(chan error, 1)
	go func() { done <- p.JailAutomatic(context.Background(), zg, "7000140", time.Hour, "spam", false) }()
	time.Sleep(25 * time.Millisecond)
	p.unclaim(key)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if row, ok, _ := store.GetJail(context.Background(), zg, "7000140"); !ok || p.sentenceFor(zg, row.JailRoleID) != jailSentence {
		t.Fatalf("expected a jail, got %+v", row)
	}
}

// TestNoNudgeWherePluginOff: /unzip is refused where roles is off, so the
// reply pointing at it isn't sent.
func TestNoNudgeWherePluginOff(t *testing.T) {
	p, ops, _, _, _, zs, act, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	p.WithZip(zs, act, func(string) bool { return false })
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	p.HandleMessage(zipMessage("7000140", cfg.CopyRoleID))
	if waitSends(ops, 1) != 0 {
		t.Fatal("no reply where the plugin is off")
	}
}

// TestTurningItOnWaitsADay: a Monday-morning enable bags nobody that
// morning, and what members are told is the rezippening that will run.
func TestTurningItOnWaitsADay(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	p.now = func() time.Time { return rezipNow.Add(-10 * time.Minute) }
	if err := p.zipFirstRun(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	if want := lastRezip(rezipNow).AddDate(0, 0, 7); !cfg.FirstRunAt.Equal(want) {
		t.Fatalf("first run %v, want %v", cfg.FirstRunAt, want)
	}
	p.now = func() time.Time { return rezipNow }
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	_ = p.rezip(context.Background(), zg)
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("nobody bagged before the first run")
	}
	if got := p.nextRezip(context.Background(), zg); !got.Equal(lastRezip(rezipNow).AddDate(0, 0, 7)) {
		t.Fatalf("members are told %v", got)
	}
}

// TestRezipSparesQuietStaff: a mod role or a moderating permission keeps a
// quiet member out of the bag.
func TestRezipSparesQuietStaff(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000380", Name: "mod"}, &frole{ID: "7000381", Name: "helper", Permissions: discord.PermissionModerateMembers})
	p.jailChannelConfig.(*fakeSettings).modRoles = map[string][]string{zg: {"7000380"}}
	ops.setMemberJoined(zg, "7000140", []string{human, "7000380"}, longAgo())
	ops.setMemberJoined(zg, "7000141", []string{human, "7000381"}, longAgo())
	ops.setMemberJoined(zg, "7000142", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	for _, u := range []string{"7000140", "7000141"} {
		if _, ok, _ := store.GetJail(context.Background(), zg, u); ok {
			t.Fatalf("staff %s bagged", u)
		}
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000142"); !ok {
		t.Fatal("the ordinary quiet member should be bagged")
	}
}

// TestHandZipTakesOverARezip: a mod's /zip on somebody the rezippening
// bagged makes it the mod's, so /unzip no longer opens it.
func TestHandZipTakesOverARezip(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140")))
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if p.selfUnzippable(zg, rec) || rec.Reason != zipHandReason {
		t.Fatalf("expected the mod's zip, got %+v", rec)
	}
}

// TestUnzipRefusesABagTakenOffByHand: the bag exists and isn't on them, so
// a mod took it off; that's /roles release's.
func TestUnzipRefusesABagTakenOffByHand(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	ops.setMemberJoined(zg, "7000140", []string{"7000302"}, longAgo())
	rt := handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{"7000302"}) || !rt.said("Not zipped") {
		t.Fatalf("a hand removal must hold, holds %v", got)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); !ok {
		t.Fatal("the row stays for a mod")
	}
}

// TestJailFromTheBagRechecksUnderTheClaim: if a mod's longer jail lands
// after an automatic jail looked, the automatic one never shortens it.
func TestJailFromTheBagRechecksUnderTheClaim(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	week := rezipNow.AddDate(0, 0, 7)
	_ = store.TransferJail(context.Background(), zg, "7000140", "7000990", &week)
	_ = store.RestampJail(context.Background(), zg, "7000140", "7000101", "raid", rezipNow)
	hour := rezipNow.Add(time.Hour)
	if err := p.sentenceFromZip(context.Background(), zg, "7000140", "7000990", &hour, core.ActorSystem, "spam", true); !errors.Is(err, errNoLongerZipped) {
		t.Fatalf("expected a refusal, got %v", err)
	}
	if row, _, _ := store.GetJail(context.Background(), zg, "7000140"); !row.ReleaseAt.Equal(week) || row.JailedBy != "7000101" {
		t.Fatalf("the mod's jail changed: %+v", row)
	}
}

// TestRezipSparesWhatMerlinCantSee: a member who can see a channel merlin
// can't may be talking there, so their quiet can't be vouched for.
func TestRezipSparesWhatMerlinCantSee(t *testing.T) {
	p, ops, store, audit, _, _, _, _ := zipFixture(t)
	// merlin is an ordinary member here, not an admin.
	for _, r := range ops.roles[zg] {
		if r.ID == "7000901" {
			r.Permissions = discord.PermissionViewChannel
		}
	}
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000385", Name: "secret club"})
	ops.channel["7000613"] = &fch{ID: "7000613", GuildID: zg, Type: discord.ChannelTypeGuildText, PermissionOverwrites: []*fow{
		{ID: zg, Type: discord.PermissionOverwriteTypeRole, Deny: discord.PermissionViewChannel},
		{ID: "7000385", Type: discord.PermissionOverwriteTypeRole, Allow: discord.PermissionViewChannel},
	}}
	ops.setMemberJoined(zg, "7000140", []string{human, "7000385"}, longAgo())
	ops.setMemberJoined(zg, "7000141", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("a member who can see what merlin can't must be spared")
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000141"); !ok {
		t.Fatal("the ordinary quiet member should be bagged")
	}
	audit.mu.Lock()
	defer audit.mu.Unlock()
	found := false
	for _, r := range audit.records {
		found = found || (r.action == "roles.rezippened" && strings.Contains(r.newValue, "spared_unseen=1"))
	}
	if !found {
		t.Fatalf("expected spared_unseen in the audit: %+v", audit.records)
	}
}

func TestCanView(t *testing.T) {
	const r, admin, blocked, plain = "7000701", "7000702", "7000709", "7000708"
	roles := map[string]discord.Role{zg: {Permissions: discord.PermissionViewChannel}, r: {}, admin: {Permissions: discord.PermissionAdministrator}}
	ch := (&fch{ID: "7000700", GuildID: zg, Type: discord.ChannelTypeGuildText, PermissionOverwrites: []*fow{
		{ID: zg, Type: discord.PermissionOverwriteTypeRole, Deny: discord.PermissionViewChannel},
		{ID: r, Type: discord.PermissionOverwriteTypeRole, Allow: discord.PermissionViewChannel},
		{ID: blocked, Type: discord.PermissionOverwriteTypeMember, Deny: discord.PermissionViewChannel},
	}}).Disgo()
	for _, c := range []struct {
		held []string
		user string
		want bool
	}{{nil, plain, false}, {[]string{r}, plain, true}, {[]string{r}, blocked, false}, {[]string{admin}, blocked, true}} {
		if got := canView(ch, zg, roles, c.held, c.user); got != c.want {
			t.Errorf("canView(%v, %s) = %v", c.held, c.user, got)
		}
	}
}

// TestRezipWaitsWherePluginOff: no bag with no way out.
func TestRezipWaitsWherePluginOff(t *testing.T) {
	p, ops, store, _, _, zs, act, _ := zipFixture(t)
	p.WithZip(zs, act, func(string) bool { return false })
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	_ = p.rezip(context.Background(), zg)
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("nobody bagged where the plugin is off")
	}
}

// TestAutoJailLeavesAHandZipAlone: a mod's /zip is the mod's to end; an
// automatic jail must not turn it into a sentence that hands roles back.
func TestAutoJailLeavesAHandZipAlone(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000990", Name: "birdjailed"})
	p.jailChannelConfig.(*fakeSettings).markerRole[zg] = "7000990"
	ops.setMember(zg, "7000140", []string{human})
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140")))
	before, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if err := p.JailAutomatic(context.Background(), zg, "7000140", time.Hour, "spam", false); !errors.Is(err, errHandZipped) {
		t.Fatalf("expected the hand zip declined, got %v", err)
	}
	after, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if after.JailRoleID != before.JailRoleID || after.ReleaseAt != nil {
		t.Fatalf("hand zip changed: %+v", after)
	}
}

// TestJailingAnAbsentZippedMemberIsPending: they're not here, so it is
// recorded for their arrival, not announced as done.
func TestJailingAnAbsentZippedMemberIsPending(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000990", Name: "birdjailed"})
	p.jailChannelConfig.(*fakeSettings).markerRole[zg] = "7000990"
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	ops.mu.Lock()
	delete(ops.members, memberKey(zg, "7000140"))
	ops.mu.Unlock()
	res := p.jailMany(context.Background(), zg, "7000990", []jailTarget{{userID: "7000140", absent: true}}, time.Hour, "7000101", "raid")
	if len(res.pending) != 1 || len(res.jailed) != 0 {
		t.Fatalf("result %+v", res)
	}
	if row, _, _ := store.GetJail(context.Background(), zg, "7000140"); row.JailRoleID != "7000990" {
		t.Fatalf("row %+v", row)
	}
}

// TestReenablingKeepsTheFirstRun: clicking on while on moves nothing.
func TestReenablingKeepsTheFirstRun(t *testing.T) {
	p, _, _, _, _, zs, _, _ := zipFixture(t)
	before, _ := zs.ZipConfig(context.Background(), zg)
	handlerSession(t)
	p.setScript(context.Background(), topInteraction("roles"), scriptZip, true)
	after, _ := zs.ZipConfig(context.Background(), zg)
	if !after.FirstRunAt.Equal(*before.FirstRunAt) {
		t.Fatalf("first run moved from %v to %v", before.FirstRunAt, after.FirstRunAt)
	}
}

// TestUnzipRaceWithARelease: a mod's release landing first means /unzip
// opened nothing, and says so.
func TestUnzipRaceWithARelease(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	_ = store.DeleteJail(context.Background(), zg, "7000140")
	if err := p.releaseJailGuarded(context.Background(), zg, "7000140", rec, "7000140", false, p.unzipGuard(zg, ziploc)); !errors.Is(err, ErrNotJailed) {
		t.Fatalf("expected nothing opened, got %v", err)
	}
}

// TestUnzipAfterARejoin: Discord drops every role on leaving and nothing
// re-bags a zip, so a rezippened member who came back can let themselves
// out even though the bag exists and isn't on them.
func TestUnzipAfterARejoin(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	ops.setMemberJoined(zg, "7000140", nil, rezipNow.Add(time.Hour))
	handlerSession(t)
	p.handleUnzip(context.Background(), topInteraction("unzip"))
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{human, "7000302"}) {
		t.Fatalf("expected everything back after a rejoin, holds %v", got)
	}
}

// TestAutomaticReleaseLeavesZipsAlone: aimod undoing an incident never
// opens a bag; zips aren't its to end.
func TestAutomaticReleaseLeavesZipsAlone(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMember(zg, "7000140", []string{human})
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140")))
	if err := p.ReleaseAutomatic(context.Background(), zg, "7000140", "undo"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); !ok {
		t.Fatal("the mod's zip must hold")
	}
}

// TestZipSourceRefusesRolesWithAJob: the member, jail and vacation roles
// and either bag can't be the ziploc role.
func TestZipSourceRefusesRolesWithAJob(t *testing.T) {
	p, _, _, _, _, zs, _, _ := zipFixture(t)
	for _, id := range []string{human, zg} {
		handlerSession(t)
		ix := decodeIx(3, zg, "7000101", map[string]any{"custom_id": panelJail + "zipsrc", "component_type": 6, "values": []any{id}}, nil)
		if note := p.setZip(context.Background(), ix, "zipsrc"); !strings.HasPrefix(note, "✗") {
			t.Fatalf("%s accepted: %s", id, note)
		}
	}
	if c, _ := zs.ZipConfig(context.Background(), zg); c.SourceRoleID != "" {
		t.Fatalf("source saved: %+v", c)
	}
	handlerSession(t)
	ix := decodeIx(3, zg, "7000101", map[string]any{"custom_id": panelJail + "zipsrc", "component_type": 6, "values": []any{ziploc}}, nil)
	if note := p.setZip(context.Background(), ix, "zipsrc"); strings.HasPrefix(note, "✗") {
		t.Fatalf("the real ziploc role refused: %s", note)
	}
	if c, _ := zs.ZipConfig(context.Background(), zg); c.SourceRoleID != ziploc {
		t.Fatalf("source not saved: %+v", c)
	}
}

// TestDeletingTheBagLetsEveryoneOut: the bag is gone, so everyone in it
// goes free with their roles back (hand zips too), and no new bag is made
// until something needs one.
func TestDeletingTheBagLetsEveryoneOut(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	ops.setMember(zg, "7000141", []string{human})
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000141")))
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	ops.deleteRole(zg, cfg.CopyRoleID)
	ops.setMemberJoined(zg, "7000140", nil, longAgo())
	ops.setMember(zg, "7000141", nil)

	p.zipRoleDeleted(zg, cfg.CopyRoleID)
	waitFor(t, func() bool {
		c, _ := zs.ZipConfig(context.Background(), zg)
		return c.CopyRoleID == ""
	})
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{human, "7000302"}) {
		t.Fatalf("rezipped member not let out: %v", got)
	}
	if got := holds(t, ops, "7000141"); !slices.Equal(got, []string{human}) {
		t.Fatalf("hand-zipped member not let out: %v", got)
	}
	for _, u := range []string{"7000140", "7000141"} {
		if _, ok, _ := store.GetJail(context.Background(), zg, u); ok {
			t.Fatalf("%s still recorded", u)
		}
	}
}

// TestNoNewBagWhileTheOldOneHoldsAnyone: a sync after a deletion lets the
// old bag's members out before making a new one, and refuses to make one
// while anybody is still in it.
func TestNoNewBagWhileTheOldOneHoldsAnyone(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	old, _ := zs.ZipConfig(context.Background(), zg)
	ops.deleteRole(zg, old.CopyRoleID)
	ops.setMemberJoined(zg, "7000140", nil, longAgo())
	ops.memberEditErr = errors.New("discord 500")
	if id, err := p.syncZipCopy(context.Background(), zg, true); id != "" || err == nil {
		t.Fatalf("expected no new bag yet, got %q %v", id, err)
	}
	if p.sentenceFor(zg, old.CopyRoleID) != zipSentence {
		t.Fatal("the stuck row still reads as a zip")
	}
	ops.memberEditErr = nil
	id, err := p.syncZipCopy(context.Background(), zg, true)
	if err != nil || id == "" || id == old.CopyRoleID {
		t.Fatalf("expected a new bag once empty, got %q %v", id, err)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("the old bag's member should be out")
	}
}

// TestModReleaseOfAZipWithItsBagGone restores rather than drops the only
// snapshot: a deleted bag is merlin's gap, not a mod's hand.
func TestModReleaseOfAZipWithItsBagGone(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMember(zg, "7000141", []string{human, "7000302"})
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000141")))
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	ops.deleteRole(zg, cfg.CopyRoleID)
	ops.setMember(zg, "7000141", nil)
	rec, _, _ := store.GetJail(context.Background(), zg, "7000141")
	if err := p.releaseJail(context.Background(), zg, "7000141", rec, "7000101"); err != nil {
		t.Fatal(err)
	}
	if got := holds(t, ops, "7000141"); !slices.Equal(got, []string{human, "7000302"}) {
		t.Fatalf("expected the snapshot back, holds %v", got)
	}
}

// TestUnrecordedBagIsRemoved: a bag made but not saved doesn't linger.
func TestUnrecordedBagIsRemoved(t *testing.T) {
	p, ops, _, _, _, zs, _, _ := zipFixture(t)
	_ = zs.SetZipSource(context.Background(), zg, ziploc)
	zs.err = nil
	failing := &failingCopyStore{fakeZipStore: zs}
	p.zips = failing
	before := len(ops.roles[zg])
	if id, err := p.syncZipCopy(context.Background(), zg, true); id != "" || err == nil {
		t.Fatalf("expected a failure, got %q %v", id, err)
	}
	if len(ops.roles[zg]) != before {
		t.Fatalf("an unrecorded bag was left behind: %d roles, was %d", len(ops.roles[zg]), before)
	}
}

type failingCopyStore struct{ *fakeZipStore }

func (failingCopyStore) SetZipCopy(context.Context, string, string) error {
	return errors.New("db down")
}

// TestTakeOverWaitsForAnUnzip: /zip on somebody being let out right now
// reports it rather than claiming a zip that won't hold.
func TestTakeOverWaitsForAnUnzip(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	key := jailKey(zg, "7000140")
	p.claim(key)
	defer p.unclaim(key)
	if taken, err := p.takeOverZip(context.Background(), zg, "7000140", "7000101"); taken || err == nil {
		t.Fatalf("expected a refusal while claimed, got %v %v", taken, err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

// TestUnreadableSwitchKeepsTheJob: a failed read at connect leaves the
// rezippening registered rather than dropping the week.
func TestUnreadableSwitchKeepsTheJob(t *testing.T) {
	p, _, _, _, _, _, _, scripts := zipFixture(t)
	p.reconcileRezip(zg, true)
	scripts.err = errors.New("db blip")
	p.loadZip(zg)
	if !p.sched.(*fakeScheduler).registered[scheduler.JobKey(zg, rezipJob)] {
		t.Fatal("the job must survive an unreadable switch")
	}
}

// TestStaffBagIsNotRebagged: somebody in staff's own bag is bagged
// already, by a decision /unzip must never undo.
func TestStaffBagIsNotRebagged(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	_ = zs.SetZipSource(context.Background(), zg, ziploc)
	ops.setMemberJoined(zg, "7000140", []string{human, ziploc}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("a member in staff's bag must not be bagged again")
	}
}

// TestAnyReleaseIsAFreshStart: a mod letting a rezippened member out counts
// like /unzip, or next week would bag them for the quiet the bag imposed.
func TestAnyReleaseIsAFreshStart(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if err := p.releaseJail(context.Background(), zg, "7000140", rec, "7000101"); err != nil {
		t.Fatal(err)
	}
	if got, _ := zs.UnzippedSince(context.Background(), zg, rezipNow.Add(-time.Minute)); !got["7000140"] {
		t.Fatal("a mod's release should count as unzipping")
	}
}

// TestAutomaticPathsRefuseToGuess: while the zip config can't be read, an
// automatic jail or release says so instead of treating a zip as a jail.
func TestAutomaticPathsRefuseToGuess(t *testing.T) {
	p, ops, _, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	p.zip.forget(zg)
	zs.err = errors.New("timeout")
	if err := p.JailAutomatic(context.Background(), zg, "7000140", time.Hour, "spam", false); !errors.Is(err, errZipUnknown) {
		t.Fatalf("jail: %v", err)
	}
	if err := p.ReleaseAutomatic(context.Background(), zg, "7000140", "undo"); !errors.Is(err, errZipUnknown) {
		t.Fatalf("release: %v", err)
	}
}

// TestSkippedWeekTouchesNothing: no bag is made or mirrored for a run that
// bags nobody.
func TestSkippedWeekTouchesNothing(t *testing.T) {
	p, ops, _, _, _, zs, act, _ := zipFixture(t)
	act.counting = time.Time{}
	before, writes := len(ops.roles[zg]), ops.permSetCalls
	_ = p.rezip(context.Background(), zg)
	if len(ops.roles[zg]) != before || ops.permSetCalls != writes {
		t.Fatal("a skipped week made or mirrored a bag")
	}
	if c, _ := zs.ZipConfig(context.Background(), zg); c.CopyRoleID != "" {
		t.Fatalf("bag recorded: %+v", c)
	}
}

// TestTakeOverPutsTheBagBackOn: a mod's /zip on a rezippened member who
// left and came back bags them for real before the row says so.
func TestTakeOverPutsTheBagBackOn(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human, "7000302"}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	ops.setMemberJoined(zg, "7000140", nil, rezipNow.Add(time.Hour))
	if taken, err := p.takeOverZip(context.Background(), zg, "7000140", "7000101"); !taken || err != nil {
		t.Fatalf("take over: %v %v", taken, err)
	}
	if got := holds(t, ops, "7000140"); !slices.Equal(got, []string{cfg.CopyRoleID}) {
		t.Fatalf("expected the bag on, holds %v", got)
	}
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if !slices.Equal(rec.SnapshotRoleIDs, []string{human, "7000302"}) {
		t.Fatalf("snapshot must survive: %+v", rec)
	}
}

// TestBaggingSkipsTheVoiceKick: each kick is a member edit of its own
// against the guild's hourly budget, and a quiet member isn't in voice.
func TestBaggingSkipsTheVoiceKick(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	if len(ops.voiceKickCalls) != 0 {
		t.Fatalf("voice kicks: %v", ops.voiceKickCalls)
	}
}

// TestRezipCapsTheRun: never more member edits than the cap in one run.
func TestRezipCapsTheRun(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	for i := range maxZipPerRun + 5 {
		ops.setMemberJoined(zg, strconv.Itoa(7100000+i), []string{human}, longAgo())
	}
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range maxZipPerRun + 5 {
		if _, ok, _ := store.GetJail(context.Background(), zg, strconv.Itoa(7100000+i)); ok {
			n++
		}
	}
	if n != maxZipPerRun {
		t.Fatalf("bagged %d, cap %d", n, maxZipPerRun)
	}
}

// TestHandZipKicksVoice: only the weekly run skips the voice kick; a mod's
// /zip on somebody in a call takes them out of it.
func TestHandZipKicksVoice(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMember(zg, "7000140", []string{human})
	handlerSession(t)
	p.handleZip(context.Background(), topInteraction("zip", userArg("user", "7000140")))
	if !slices.Contains(ops.voiceKickCalls, "7000140") {
		t.Fatalf("expected a voice kick, got %v", ops.voiceKickCalls)
	}
}

// TestHandRemovedBagReleaseCountsAsUnzip: a mod who took the bag off by
// hand and then ran /roles release still gives the member a fresh start.
func TestHandRemovedBagReleaseCountsAsUnzip(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo()) // bag off by hand
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if err := p.releaseJail(context.Background(), zg, "7000140", rec, "7000101"); err != nil {
		t.Fatal(err)
	}
	if got, _ := zs.UnzippedSince(context.Background(), zg, rezipNow.Add(-time.Minute)); !got["7000140"] {
		t.Fatal("a hand removal plus release should count as unzipping")
	}
}

// refusingReplies refuses any message that replies to another, standing
// in for Discord refusing a reply to a message that was deleted.
type refusingReplies struct{ *fakeOps }

func (r refusingReplies) CreateMessage(channelID snowflake.ID, m discord.MessageCreate) (*discord.Message, error) {
	if m.MessageReference != nil {
		return nil, &rest.Error{Code: rest.JSONErrorCodeInvalidFormBody, Message: "message_reference: Unknown message"}
	}
	return r.fakeOps.CreateMessage(channelID, m)
}

// TestNudgeFallsBackToAPlainMessage: a reply that can't be made (theirs is
// gone) is said plainly in the channel instead.
func TestNudgeFallsBackToAPlainMessage(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	p.ops = func(string) DiscordMemberOps { return refusingReplies{ops} }
	p.nudge(zg, "7000140", core.ID(zipRoom), 9000001)
	ops.mu.Lock()
	defer ops.mu.Unlock()
	if len(ops.dmSends) != 1 || ops.dmSends[0].data.MessageReference != nil {
		t.Fatalf("expected one plain message, got %+v", ops.dmSends)
	}
}

// TestAnyReleaseIsAFreshStartForTheRezippening: a jail kept them quiet
// too, so leaving it counts.
func TestAnyReleaseIsAFreshStartForTheRezippening(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.roles[zg] = append(ops.roles[zg], &frole{ID: "7000990", Name: "birdjailed"})
	ops.setMemberJoined(zg, "7000140", []string{"7000990"}, longAgo())
	_ = store.InsertJail(context.Background(), JailRecord{GuildID: zg, UserID: "7000140", JailRoleID: "7000990", SnapshotRoleIDs: []string{human}})
	rec, _, _ := store.GetJail(context.Background(), zg, "7000140")
	if err := p.releaseJail(context.Background(), zg, "7000140", rec, "7000101"); err != nil {
		t.Fatal(err)
	}
	if got, _ := zs.UnzippedSince(context.Background(), zg, rezipNow.Add(-time.Minute)); !got["7000140"] {
		t.Fatal("leaving a jail should count for the rezippening")
	}
}

// TestRezipRechecksUnderTheClaim: somebody who stopped qualifying after
// the scan isn't bagged on its word.
func TestRezipRechecksUnderTheClaim(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	ctx := context.WithValue(context.Background(), stillQuietKey{}, func(string, []string) bool { return false })
	if _, err := p.applyJail(ctx, zg, ziploc, jailTarget{userID: "7000140", roles: []string{human}}, foreverSentence, core.ActorSystem, rezipReason); !errors.Is(err, errNoLongerQuiet) {
		t.Fatalf("expected a decline, got %v", err)
	}
	if _, ok, _ := store.GetJail(context.Background(), zg, "7000140"); ok {
		t.Fatal("nothing should be recorded")
	}
}

// TestCapCountsEditsNotLooks: members already serving something cost no
// edit and take no slot.
func TestCapCountsEditsNotLooks(t *testing.T) {
	p, ops, store, _, _, _, _, _ := zipFixture(t)
	for i := range 10 { // lowest IDs, so first in the scan
		id := strconv.Itoa(7050000 + i)
		ops.setMemberJoined(zg, id, []string{human}, longAgo())
		_ = store.InsertJail(context.Background(), JailRecord{GuildID: zg, UserID: id, JailRoleID: "7000999"})
	}
	for i := range maxZipPerRun {
		ops.setMemberJoined(zg, strconv.Itoa(7100000+i), []string{human}, longAgo())
	}
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	n := 0
	for i := range maxZipPerRun {
		if _, ok, _ := store.GetJail(context.Background(), zg, strconv.Itoa(7100000+i)); ok {
			n++
		}
	}
	if n != maxZipPerRun {
		t.Fatalf("bagged %d of %d", n, maxZipPerRun)
	}
}

// TestNudgeDoesNotRepeatOnOtherErrors: a failure that may have landed is
// not sent a second time.
func TestNudgeDoesNotRepeatOnOtherErrors(t *testing.T) {
	p, ops, _, _, _, _, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	calls := 0
	p.ops = func(string) DiscordMemberOps { return countingSends{ops, &calls} }
	p.nudge(zg, "7000140", core.ID(zipRoom), 9000001)
	if calls != 1 {
		t.Fatalf("sent %d times", calls)
	}
}

type countingSends struct {
	*fakeOps
	n *int
}

func (c countingSends) CreateMessage(snowflake.ID, discord.MessageCreate) (*discord.Message, error) {
	*c.n++
	return nil, &rest.Error{Message: "500"}
}

// TestSweepFinishesEmptyingADeletedBag: members a hiccup kept in a
// deleted bag are let out by the sweep once it passes.
func TestSweepFinishesEmptyingADeletedBag(t *testing.T) {
	p, ops, store, _, _, zs, _, _ := zipFixture(t)
	ops.setMemberJoined(zg, "7000140", []string{human}, longAgo())
	if err := p.rezip(context.Background(), zg); err != nil {
		t.Fatal(err)
	}
	cfg, _ := zs.ZipConfig(context.Background(), zg)
	ops.deleteRole(zg, cfg.CopyRoleID)
	ops.setMemberJoined(zg, "7000140", nil, longAgo())
	ops.memberEditErr = errors.New("discord 500")
	p.zipRoleDeleted(zg, cfg.CopyRoleID)
	waitFor(t, func() bool { return p.zip.isPending(zg) })
	ops.memberEditErr = nil
	p.retryEmptyBag(zg)
	waitFor(t, func() bool {
		_, ok, _ := store.GetJail(context.Background(), zg, "7000140")
		return !ok
	})
	if p.zip.isPending(zg) {
		waitFor(t, func() bool { return !p.zip.isPending(zg) })
	}
}
