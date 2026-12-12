package rolemenus

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/6586x57890143/merlin/internal/voice"
)

func opt(key, label string, roles ...string) Option {
	return Option{Key: key, Label: label, RoleIDs: roles}
}

func colours() Spec {
	return Spec{Options: []Option{opt("o1", "Red", "501"), opt("o2", "Blue", "502"), opt("o3", "Green", "503")}}
}

func TestToggleAddsWhatIsMissingAndTakesBackWhatIsHeld(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	o := r.pick(m, nil, howToggle, "o1")
	if o.key != voice.KeyRoleMenuChanged || !slices.Equal(r.ops.added, []string{"1001:501"}) {
		t.Fatalf("add: %+v, added %v", o, r.ops.added)
	}
	o = r.pick(m, []string{"501"}, howToggle, "o1")
	if !slices.Equal(r.ops.removed, []string{"1001:501"}) || !slices.Equal(o.removed, []string{"501"}) {
		t.Fatalf("toggle off: %+v, removed %v", o, r.ops.removed)
	}
}

func TestAddOnlyNeverTakesBack(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Mode = ModeAddOnly
	m := r.menu(t, "rules", s)
	if o := r.pick(m, []string{"501"}, howToggle, "o1"); o.key != voice.KeyRoleMenuUnchanged || len(r.ops.removed) > 0 {
		t.Fatalf("add_only took a role back: %+v", o)
	}
	if o := r.pick(m, []string{"501"}, howRemove, "o1"); o.key != voice.KeyRoleMenuUnchanged || len(r.ops.removed) > 0 {
		t.Fatalf("a removed reaction took an add_only role back: %+v", o)
	}
}

// A one-of menu swaps: the new faction lands before the old one goes, and a
// role both hand out stays.
func TestOneOfSwapsNewFirstAndKeepsSharedRoles(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, Options: []Option{
		opt("o1", "Owls", "501", "590"), opt("o2", "Crows", "502", "590"),
	}})
	o := r.pick(m, []string{"501", "590"}, howToggle, "o2")
	if !slices.Equal(r.ops.added, []string{"1001:502"}) || !slices.Equal(r.ops.removed, []string{"1001:501"}) {
		t.Fatalf("swap: added %v removed %v (%+v)", r.ops.added, r.ops.removed, o)
	}
	if p, ok, _ := r.store.Pick(context.Background(), m.ID, user); !ok || p.OptionKey != "o2" {
		t.Fatalf("pick not recorded: %+v", p)
	}
	if !strings.Contains(r.audit.all(), `rolemenus.switched user=<@1001> menu="factions" to="Crows" from="Owls"`) {
		t.Fatalf("audit: %s", r.audit.all())
	}
}

// A member holding two factions from before the menu existed (a hand-given
// role) loses both on the next pick: one is one.
func TestOneOfClearsEveryOtherOption(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502"), opt("o3", "Gulls", "503")}})
	r.pick(m, []string{"501", "502"}, howToggle, "o3")
	slices.Sort(r.ops.removed)
	if !slices.Equal(r.ops.removed, []string{"1001:501", "1001:502"}) {
		t.Fatalf("removed %v", r.ops.removed)
	}
}

func TestSwitchCooldownCountsFromTheLastPickAndSurvivesLeaving(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, CooldownSeconds: int64((3 * 24 * time.Hour) / time.Second),
		Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502")}})
	if o := r.pick(m, nil, howToggle, "o1"); o.refused() {
		t.Fatalf("a first pick is free: %+v", o)
	}
	r.now = r.now.Add(time.Hour)
	// Leaving is free, but it does not reset the clock.
	if o := r.pick(m, []string{"501"}, howToggle, "o1"); o.refused() || len(o.removed) != 1 {
		t.Fatalf("leaving: %+v", o)
	}
	o := r.pick(m, nil, howToggle, "o2")
	if o.key != voice.KeyRoleMenuCooldown || !strings.HasPrefix(o.vars["when"], "<t:") {
		t.Fatalf("switching inside the cooldown: %+v", o)
	}
	// Nor is coming back: having left, the member holds no faction, and
	// any pick inside the window is a switch.
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuCooldown {
		t.Fatalf("rejoining inside the cooldown: %+v", o)
	}
	r.now = r.now.Add(3 * 24 * time.Hour)
	if o := r.pick(m, nil, howToggle, "o2"); o.refused() {
		t.Fatalf("after the cooldown: %+v", o)
	}
}

func TestAdoptedRecordsSwitchFreely(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, CooldownSeconds: 3600, Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502")}})
	_ = r.store.SetPick(context.Background(), guild, Pick{MenuID: m.ID, UserID: user, OptionKey: "o1", PickedAt: r.now, Adopted: true})
	if o := r.pick(m, []string{"501"}, howToggle, "o2"); o.refused() {
		t.Fatalf("an adopted faction is switched without waiting: %+v", o)
	}
}

func TestPrerequisites(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Requires = []string{"900", "901"}
	s.Options[1].Requires = "800"
	m := r.menu(t, "colours", s)
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuNeeds || o.vars["roles"] != "<@&900> or <@&901>" {
		t.Fatalf("menu requirement: %+v", o)
	}
	if o := r.pick(m, []string{"901"}, howToggle, "o2"); o.key != voice.KeyRoleMenuNeeds || o.vars["roles"] != "<@&800>" {
		t.Fatalf("option requirement: %+v", o)
	}
	if o := r.pick(m, []string{"901", "800"}, howToggle, "o2"); o.refused() {
		t.Fatalf("met: %+v", o)
	}
	// Taking a role off never needs the prerequisite.
	if o := r.pick(m, []string{"901", "502"}, howToggle, "o2"); o.refused() || len(o.removed) != 1 {
		t.Fatalf("removing without the prerequisite: %+v", o)
	}
}

func TestMaxPicks(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.MaxPicks = 1
	m := r.menu(t, "colours", s)
	if o := r.pick(m, []string{"501"}, howToggle, "o2"); o.key != voice.KeyRoleMenuFull || o.vars["max"] != "1" {
		t.Fatalf("over the cap: %+v", o)
	}
	if o := r.pick(m, []string{"501"}, howToggle, "o1"); o.refused() {
		t.Fatalf("taking one off is always allowed: %+v", o)
	}
}

// Jail, vacation and zip all hold a member's roles; a menu changes none of
// them, and an unreadable answer is a no.
func TestRestrictedMembersChangeNothing(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	r.held.held[user] = true
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuRestricted || len(r.ops.added) > 0 {
		t.Fatalf("jailed: %+v", o)
	}
	r.held.held[user] = false
	r.held.err = errors.New("postgres is down")
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuRestricted || len(r.ops.added) > 0 {
		t.Fatalf("unknown: %+v", o)
	}
}

// A role edited after the menu was built into one that can moderate is
// never handed out, and the pick refuses whole, not half.
func TestARoleThatBecameALeverIsRefusedAtPickTime(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "bundle", Spec{Options: []Option{opt("o1", "Kit", "501", "502")}})
	r.refused["502"] = true
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuRefused || len(r.ops.added) > 0 {
		t.Fatalf("%+v added %v", o, r.ops.added)
	}
}

func TestBundlesGiveEveryRoleAndToggleOffKeepsRolesAnotherHeldOptionGives(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "games", Spec{Options: []Option{opt("o1", "Shooters", "501", "590"), opt("o2", "Racers", "502", "590")}})
	r.pick(m, nil, howToggle, "o1")
	if !slices.Equal(r.ops.added, []string{"1001:501", "1001:590"}) {
		t.Fatalf("bundle: %v", r.ops.added)
	}
	r.pick(m, []string{"501", "502", "590"}, howToggle, "o1")
	if !slices.Equal(r.ops.removed, []string{"1001:501"}) {
		t.Fatalf("the shared role went with the option: %v", r.ops.removed)
	}
}

func TestAFailedAddStopsBeforeRemovingAnything(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502")}})
	r.ops.failAdd = "502"
	o := r.pick(m, []string{"501"}, howToggle, "o2")
	if o.err == nil || len(r.ops.removed) > 0 {
		t.Fatalf("%+v removed %v", o, r.ops.removed)
	}
	// What stays on record is the faction they already held, adopted on
	// sight, not the one that failed.
	if p, _, _ := r.store.Pick(context.Background(), m.ID, user); p.OptionKey != "o1" || !p.Adopted {
		t.Fatalf("a failed swap was recorded: %+v", p)
	}
	if text := r.p.answer(context.Background(), guild, o); !strings.Contains(text, "Discord refused") {
		t.Fatalf("answer: %q", text)
	}
}

func TestAnUnreadablePickRecordRefuses(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, Options: []Option{opt("o1", "Owls", "501")}})
	r.store.failPick = true
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuRefused || len(r.ops.added) > 0 {
		t.Fatalf("%+v", o)
	}
}

func TestThrottle(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	for i := range pickBurst {
		if o := r.pick(m, nil, howAdd, "o1"); o.key == voice.KeyRoleMenuSlow {
			t.Fatalf("throttled at %d", i)
		}
	}
	if o := r.pick(m, nil, howAdd, "o1"); o.key != voice.KeyRoleMenuSlow {
		t.Fatalf("not throttled: %+v", o)
	}
	r.now = r.now.Add(pickWindow + time.Second)
	if o := r.pick(m, nil, howAdd, "o1"); o.key == voice.KeyRoleMenuSlow {
		t.Fatal("still throttled after the window")
	}
}

func TestStaleOptionKeysAreIgnored(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	if o := r.pick(m, nil, howToggle, "o99"); o.key != voice.KeyRoleMenuUnchanged {
		t.Fatalf("%+v", o)
	}
}
