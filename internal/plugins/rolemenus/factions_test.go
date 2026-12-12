package rolemenus

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

func factions() Spec {
	return Spec{Style: StyleDropdown, Mode: ModeOne, CooldownSeconds: 86400, Title: "Pick a side",
		Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502"), opt("o3", "Gulls", "503")}}
}

// timers runs afterFunc callbacks when the test says so.
type timers struct{ fns []func() }

func (tm *timers) after(_ time.Duration, f func()) *time.Timer {
	tm.fns = append(tm.fns, f)
	return nil
}

func (tm *timers) fire() {
	fns := tm.fns
	tm.fns = nil
	for _, f := range fns {
		f()
	}
}

func welcomeRig(t *testing.T) (*rig, Menu, *timers) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	_ = r.store.SetWelcome(ctx, guild, Welcome{MenuID: m.ID, ChannelID: "350"})
	_ = r.p.reload(ctx, guild)
	m, _ = r.p.stored(ctx, guild, m.ID)
	tm := &timers{}
	r.p.afterFunc = tm.after
	return r, m, tm
}

// A newcomer is DMed a link to the card.
func TestANewcomerIsPointedAtTheMenuByDM(t *testing.T) {
	r, _, _ := welcomeRig(t)
	r.p.HandleMemberJoin(ctx, guild, user, nil, false, false)
	if len(r.ops.dms) != 1 || !strings.Contains(r.ops.dms[0].Content, "Pick a side") {
		t.Fatalf("dms %+v", r.ops.dms)
	}
	r.p.HandleMemberJoin(ctx, guild, "1002", nil, true, false)
	if len(r.ops.dms) != 1 {
		t.Fatal("a bot was welcomed")
	}
}

// With DMs shut, newcomers are batched into one channel post that pings
// only them, and the post tidies itself away.
func TestShutDMsFallBackToOneBatchedNudge(t *testing.T) {
	r, m, tm := welcomeRig(t)
	r.ops.dmShut = true
	r.p.HandleMemberJoin(ctx, guild, "1001", nil, false, false)
	r.p.HandleMemberJoin(ctx, guild, "1002", nil, false, false)
	if len(r.ops.posted) != 0 {
		t.Fatal("posted before the batch closed")
	}
	tm.fire()
	if len(r.ops.posted) != 1 || !slices.Equal(r.ops.pinged[0], []snowflake.ID{1001, 1002}) {
		t.Fatalf("posted %d pinged %v", len(r.ops.posted), r.ops.pinged)
	}
	if c := r.ops.posted[0].Content; !strings.Contains(c, "<@1001> <@1002>") {
		t.Fatalf("content %q", c)
	}
	tm.fire()
	if len(r.ops.deleted) != 1 {
		t.Fatal("the nudge stayed")
	}

	// Its button opens the menu privately.
	ix, wire := paneltest.IxPublicClick(t, "1001", openPrefix+id(m), nil)
	r.p.handleOpen(ctx, ix, openPrefix+id(m))
	if !strings.Contains(wire.All(), pickID(m.ID, "s0")) {
		t.Fatalf("no menu: %s", wire.All())
	}
}

// A raid is not a DM run: past welcomeBurst in a window nobody is nudged.
func TestARaidIsNotWelcomed(t *testing.T) {
	r, _, _ := welcomeRig(t)
	for i := range welcomeBurst + 5 {
		r.p.HandleMemberJoin(ctx, guild, snowflake.ID(5000+i).String(), nil, false, false)
	}
	if len(r.ops.dms) != welcomeBurst {
		t.Fatalf("%d DMs", len(r.ops.dms))
	}
	r.now = r.now.Add(welcomeWindow)
	r.p.HandleMemberJoin(ctx, guild, "6000", nil, false, false)
	if len(r.ops.dms) != welcomeBurst+1 {
		t.Fatal("the window never reopened")
	}
}

// Nothing is set, or the menu is not posted: nobody is nudged.
func TestNoWelcomeWithoutAPostedMenu(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	r.p.HandleMemberJoin(ctx, guild, user, nil, false, false)
	_ = r.store.SetWelcome(ctx, guild, Welcome{MenuID: m.ID})
	r.p.HandleMemberJoin(ctx, guild, user, nil, false, false)
	if len(r.ops.dms)+len(r.ops.posted) != 0 {
		t.Fatal("nudged towards nothing")
	}
}

// Bulk adoption records those holding exactly one faction, names those
// holding more, and leaves both their roles alone.
func TestAdoptingCurrentHolders(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	member := func(id snowflake.ID, roles ...snowflake.ID) discord.Member {
		return discord.Member{User: discord.User{ID: id}, RoleIDs: roles}
	}
	r.ops.listed = []discord.Member{member(1001, 501), member(1002, 501, 502), member(1003), member(1004, 503),
		{User: discord.User{ID: 1005, Bot: true}, RoleIDs: []snowflake.ID{501}}}
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1004", OptionKey: "o2", PickedAt: r.now})
	ix, _ := paneltest.IxClick(t, op, setPrefix+"adopt:"+id(m), nil)
	note := r.p.adopt(ctx, ix, m.ID)
	if !strings.Contains(note, "Recorded 1 member") || !strings.Contains(note, "1 hold more than one") {
		t.Fatalf("note %q", note)
	}
	if p, _, _ := r.store.Pick(ctx, m.ID, "1001"); p.OptionKey != "o1" || !p.Adopted {
		t.Fatalf("%+v", p)
	}
	if p, _, _ := r.store.Pick(ctx, m.ID, "1004"); p.OptionKey != "o2" {
		t.Fatal("an existing record was overwritten")
	}
	if len(r.ops.removed) != 0 || !strings.Contains(r.audit.all(), "rolemenus.adopted") || !strings.Contains(r.audit.all(), "<@1002>") {
		t.Fatalf("removed %v audit %s", r.ops.removed, r.audit.all())
	}
	if note := r.p.adopt(ctx, ix, r.menu(t, "colours", colours()).ID); !strings.Contains(note, "Only a pick-one") {
		t.Fatalf("note %q", note)
	}
}

// Lazy adoption: somebody holding a faction from before the menu switches
// freely the first time, then the cooldown holds.
func TestHoldersAreAdoptedOnSight(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	if o := r.pick(m, []string{"501"}, howToggle, "o2"); o.refused() {
		t.Fatalf("an adopted holder waited: %+v", o)
	}
	if o := r.pick(m, []string{"502"}, howToggle, "o3"); !o.refused() {
		t.Fatal("the cooldown did not start")
	}
}

// On a strict, posted menu, losing a requirement takes the menu roles that
// hung on it after a grace, re-read from Discord, unless another menu
// still justifies them; a member on hold, a deleted requirement, a lenient
// or unposted menu strip nobody.
func TestLosingARequirementTakesWhatHungOnIt(t *testing.T) {
	r := newRig(t)
	tm := &timers{}
	r.p.afterFunc = tm.after
	f := r.menu(t, "factions", factions())
	owls := Spec{Requires: []string{"501"}, Strict: true, Options: []Option{opt("o1", "Owl ranks", "601"), opt("o2", "Night owls", "602")}}
	o := r.menu(t, "owl-ranks", owls)
	r.menu(t, "shared", Spec{Options: []Option{opt("o1", "Shared", "602")}})
	update := func(roles ...snowflake.ID) {
		r.ops.members[user] = &discord.Member{User: discord.User{ID: 1001}, RoleIDs: roles}
		r.p.HandleMemberUpdate(ctx, guild, user, core.IDStrings(roles), false)
		tm.fire()
	}

	update(601) // not posted yet: a draft strips nobody
	if len(r.ops.removed) != 0 {
		t.Fatal("an unposted menu stripped a member")
	}
	_ = r.store.SetPosted(ctx, guild, o.ID, "300", "701")
	_ = r.p.reload(ctx, guild)

	update(501, 601)
	if len(r.ops.removed) != 0 {
		t.Fatal("took roles from a member who meets the requirement")
	}
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: f.ID, UserID: user, OptionKey: "o1", PickedAt: r.now})
	update(601, 602)
	if !slices.Equal(r.ops.removed, []string{"1001:601"}) || !strings.Contains(r.audit.all(), "rolemenus.requirement_lost") {
		t.Fatalf("removed %v\n%s", r.ops.removed, r.audit.all())
	}

	// The requirement came back within the grace: nothing goes.
	r.ops.removed = nil
	r.ops.members[user] = &discord.Member{User: discord.User{ID: 1001}, RoleIDs: []snowflake.ID{501, 601}}
	r.p.HandleMemberUpdate(ctx, guild, user, []string{"601"}, false)
	tm.fire()
	if len(r.ops.removed) != 0 {
		t.Fatal("acted on the event instead of the member as they are now")
	}

	r.held.held[user] = true
	update(601)
	if len(r.ops.removed) != 0 {
		t.Fatal("touched a jailed member")
	}

	// A requirement naming a deleted role strips nobody.
	r.held.held[user] = false
	r.p.roleExists = func(_, id string) bool { return id != "501" }
	update(601)
	if len(r.ops.removed) != 0 {
		t.Fatal("a deleted requirement stripped a member")
	}

	// A lenient menu keeps roles whatever happens to its requirement.
	r.p.roleExists = nil
	o, _ = r.p.stored(ctx, guild, o.ID)
	o.Strict = false
	_, _ = r.store.SaveMenu(ctx, o)
	_ = r.p.reload(ctx, guild)
	update(601)
	if len(r.ops.removed) != 0 {
		t.Fatal("a lenient menu took a role back")
	}
}

// A burst of lost requirements is enforced on at most stripBurst members a
// window.
func TestRequirementEnforcementHasABrake(t *testing.T) {
	r := newRig(t)
	tm := &timers{}
	r.p.afterFunc = tm.after
	o := r.menu(t, "ranks", Spec{Requires: []string{"501"}, Strict: true, Options: []Option{opt("o1", "Rank", "601")}})
	_ = r.store.SetPosted(ctx, guild, o.ID, "300", "701")
	_ = r.p.reload(ctx, guild)
	for i := range stripBurst + 5 {
		u := snowflake.ID(5000 + i)
		r.ops.members[u.String()] = &discord.Member{User: discord.User{ID: u}, RoleIDs: []snowflake.ID{601}}
		r.p.HandleMemberUpdate(ctx, guild, u.String(), []string{"601"}, false)
	}
	tm.fire()
	if len(r.ops.removed) != stripBurst {
		t.Fatalf("stripped %d", len(r.ops.removed))
	}
}

// A moderator's move skips the cooldown and keeps the member's clock;
// clear takes everything a menu gave. Both are audited as the moderator,
// and neither reaches somebody the moderator may not moderate.
func TestModeratorsMoveAndClear(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: user, OptionKey: "o1", PickedAt: r.now})
	r.ops.members[user] = &discord.Member{User: discord.User{ID: 1001}, RoleIDs: []snowflake.ID{501}}
	ix, wire := paneltest.IxCommand(t, op, "rolemenus", func(p map[string]any) {
		p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "move", "type": 1, "options": []any{
			map[string]any{"name": "user", "type": 6, "value": user},
			map[string]any{"name": "menu", "type": 3, "value": "factions"},
			map[string]any{"name": "option", "type": 3, "value": "crows"},
		}}}
	})
	r.p.handleMove(ctx, ix)
	if !slices.Equal(r.ops.added, []string{"1001:502"}) || !strings.Contains(r.audit.all(), "rolemenus.switched") {
		t.Fatalf("added %v\n%s\n%s", r.ops.added, wire.All(), r.audit.all())
	}

	r.ops.members[user] = &discord.Member{User: discord.User{ID: 1001}, RoleIDs: []snowflake.ID{502}}
	ix, _ = paneltest.IxCommand(t, op, "rolemenus", func(p map[string]any) {
		p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "clear", "type": 1, "options": []any{
			map[string]any{"name": "user", "type": 6, "value": user},
			map[string]any{"name": "menu", "type": 3, "value": id(m)},
		}}}
	})
	r.p.handleClear(ctx, ix)
	if !slices.Contains(r.ops.removed, "1001:502") {
		t.Fatalf("removed %v", r.ops.removed)
	}

	if p, _, _ := r.store.Pick(ctx, m.ID, user); !p.PickedAt.Equal(r.now) {
		t.Fatalf("a move reset the cooldown clock: %+v", p)
	}

	// Somebody the moderator may not moderate.
	r.p.canModerate = func(string, *core.Actor, string, []string) error { return errors.New("they outrank you") }
	added := len(r.ops.added)
	ix, wire = paneltest.IxCommand(t, op, "rolemenus", func(p map[string]any) {
		p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "move", "type": 1, "options": []any{
			map[string]any{"name": "user", "type": 6, "value": user},
			map[string]any{"name": "menu", "type": 3, "value": "factions"},
			map[string]any{"name": "option", "type": 3, "value": "gulls"},
		}}}
	})
	r.p.handleMove(ctx, ix)
	if len(r.ops.added) != added || !strings.Contains(wire.All(), "outrank") {
		t.Fatalf("moved a protected member: %s", wire.All())
	}
	r.p.canModerate = nil

	// Unknown menu, unknown option, somebody not in the server.
	for _, args := range [][]any{
		{map[string]any{"name": "user", "type": 6, "value": user}, map[string]any{"name": "menu", "type": 3, "value": "nope"}, map[string]any{"name": "option", "type": 3, "value": "x"}},
		{map[string]any{"name": "user", "type": 6, "value": user}, map[string]any{"name": "menu", "type": 3, "value": "factions"}, map[string]any{"name": "option", "type": 3, "value": "x"}},
		{map[string]any{"name": "user", "type": 6, "value": "1999"}, map[string]any{"name": "menu", "type": 3, "value": "factions"}, map[string]any{"name": "option", "type": 3, "value": "owls"}},
	} {
		ix, wire := paneltest.IxCommand(t, op, "rolemenus", func(p map[string]any) {
			p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "move", "type": 1, "options": args}}
		})
		r.p.handleMove(ctx, ix)
		if !strings.Contains(wire.All(), "✗") {
			t.Errorf("no refusal: %s", wire.All())
		}
	}
}

// Restore gives recorded factions back to members missing them.
func TestRestoringRecordedPicks(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1001", OptionKey: "o1", PickedAt: r.now})
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1002", OptionKey: "o2", PickedAt: r.now})
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1003", OptionKey: "", PickedAt: r.now})
	r.ops.members["1001"] = &discord.Member{User: discord.User{ID: 1001}}
	r.ops.members["1002"] = &discord.Member{User: discord.User{ID: 1002}, RoleIDs: []snowflake.ID{502}}
	r.ops.listed = []discord.Member{*r.ops.members["1001"], *r.ops.members["1002"]}
	ix, _ := paneltest.IxClick(t, op, setPrefix+"restore:"+id(m), nil)
	note := r.p.restore(ctx, ix, m.ID)
	if !slices.Equal(r.ops.added, []string{"1001:501"}) || !strings.Contains(note, "Gave 1 role back to 1 member") {
		t.Fatalf("added %v note %q", r.ops.added, note)
	}
}

// The newcomer setting lives on the panel's home page.
func TestSettingTheWelcomeMenuFromThePanel(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	ix, _ := paneltest.IxPick(t, op, setPrefix+"welcome:0", nil, id(m))
	r.p.handleSet(ctx, ix, setPrefix+"welcome:0")
	ix, _ = paneltest.IxComponent(t, op, setPrefix+"welcomech:0", 8, nil, "350")
	r.p.handleSet(ctx, ix, setPrefix+"welcomech:0")
	if w, ok, _ := r.store.Welcome(ctx, guild); !ok || w.MenuID != m.ID || w.ChannelID != "350" {
		t.Fatalf("%+v", w)
	}
	cmd, _ := paneltest.IxCommand(t, op, "rolemenus", nil)
	if text := paneltest.IxTexts(r.p.panel(ctx, cmd, view{}, "")); !strings.Contains(text, "get a DM pointing at **factions**") {
		t.Fatalf("panel: %s", text)
	}
	ix, _ = paneltest.IxPick(t, op, setPrefix+"welcome:0", nil, "0")
	r.p.handleSet(ctx, ix, setPrefix+"welcome:0")
	if _, ok, _ := r.store.Welcome(ctx, guild); ok {
		t.Fatal("not turned off")
	}
}

// A pick-one menu's page, with its extra row, still fits Discord.
func TestAFactionMenuPageFits(t *testing.T) {
	r := newRig(t)
	s := factions()
	s.Options = manyOptions(100)
	for i := range s.Options {
		s.Options[i].Label = strings.Repeat("x", maxLabelLen)
		s.Options[i].RoleIDs = []string{"1000000000000000001", "1000000000000000002", "1000000000000000003", "1000000000000000004", "1000000000000000005"}
	}
	m := r.menu(t, "big", s)
	ix, _ := paneltest.IxCommand(t, op, "rolemenus", nil)
	pn := r.p.panel(ctx, ix, view{menu: m.ID}, "✓ note")
	n := 0
	for _, l := range pn.Layout() {
		n += countAll(l)
	}
	if n > maxComponents || len([]rune(paneltest.IxTexts(pn))) > 4000 {
		t.Fatalf("%d components, %d characters", n, len([]rune(paneltest.IxTexts(pn))))
	}
}

// A member in membership screening is nudged once an update shows them
// through, not at join; somebody who already belongs is never nudged.
func TestScreeningAndMembersWhoAlreadyBelong(t *testing.T) {
	r, m, _ := welcomeRig(t)
	r.p.HandleMemberJoin(ctx, guild, "1001", nil, false, true)
	if len(r.ops.dms) != 0 {
		t.Fatal("nudged inside screening")
	}
	r.p.HandleMemberUpdate(ctx, guild, "1001", nil, true)
	r.p.HandleMemberUpdate(ctx, guild, "1001", nil, false)
	r.p.HandleMemberUpdate(ctx, guild, "1001", nil, false)
	if len(r.ops.dms) != 1 {
		t.Fatalf("%d DMs after screening", len(r.ops.dms))
	}
	r.p.HandleMemberJoin(ctx, guild, "1002", []string{"502"}, false, false)
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1003", OptionKey: "o1", PickedAt: r.now})
	r.p.HandleMemberJoin(ctx, guild, "1003", nil, false, false)
	if len(r.ops.dms) != 1 {
		t.Fatal("nudged somebody who already belongs")
	}
}

// A reaction menu's nudge links to the card; a deleted nudge channel falls
// back to the card's own and is forgotten.
func TestNudgeForReactionMenusAndAGoneChannel(t *testing.T) {
	r, m, tm := welcomeRig(t)
	m.Style = StyleReactions
	for i := range m.Options {
		m.Options[i].Emoji = []string{"🦉", "🐦", "🕊️"}[i]
	}
	if _, err := r.store.SaveMenu(ctx, m); err != nil {
		t.Fatal(err)
	}
	_ = r.p.reload(ctx, guild)
	r.ops.dmShut, r.ops.goneCh = true, 350
	r.p.HandleMemberJoin(ctx, guild, "1001", nil, false, false)
	tm.fire()
	if len(r.ops.posted) != 1 {
		t.Fatalf("posted %d", len(r.ops.posted))
	}
	b, _ := json.Marshal(r.ops.posted[0].Components)
	if !strings.Contains(string(b), "discord.com/channels/100/300/700") {
		t.Fatalf("no link: %s", b)
	}
	if w, _, _ := r.store.Welcome(ctx, guild); w.ChannelID != "" {
		t.Fatalf("the gone channel was kept: %+v", w)
	}
}

// A member who switched since a restore began keeps what they switched to.
func TestRestoreRereadsEachMember(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", factions())
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1001", OptionKey: "o1", PickedAt: r.now})
	r.ops.listed = []discord.Member{{User: discord.User{ID: 1001}}}
	// Switched to Crows between the listing and the restore reaching them.
	r.ops.members["1001"] = &discord.Member{User: discord.User{ID: 1001}, RoleIDs: []snowflake.ID{502}}
	r.store.afterPicks = func() {
		_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: "1001", OptionKey: "o2", PickedAt: r.now})
	}
	ix, _ := paneltest.IxClick(t, op, setPrefix+"restore:"+id(m), nil)
	r.p.restore(ctx, ix, m.ID)
	if len(r.ops.added) != 0 {
		t.Fatalf("gave the old faction back: %v", r.ops.added)
	}
}
