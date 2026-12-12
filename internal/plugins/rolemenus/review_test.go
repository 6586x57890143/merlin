package rolemenus

import (
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
	"github.com/6586x57890143/merlin/internal/voice"
)

// A swap that failed half way leaves two factions; picking the new one
// again finishes it (inside the cooldown too) instead of leaving it.
func TestRetryingAHalfFailedSwapFinishesIt(t *testing.T) {
	r := newRig(t)
	s := Spec{Mode: ModeOne, CooldownSeconds: 3600, Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502")}}
	m := r.menu(t, "factions", s)
	_ = r.store.SetPick(ctx, guild, Pick{MenuID: m.ID, UserID: user, OptionKey: "o1", PickedAt: r.p.now()})
	o := r.pick(m, []string{"501", "502"}, howToggle, "o2")
	if o.refused() || len(r.ops.added) != 0 || !slices.Equal(r.ops.removed, []string{"1001:501"}) {
		t.Fatalf("%+v added %v removed %v", o, r.ops.added, r.ops.removed)
	}
	if p, _, _ := r.store.Pick(ctx, m.ID, user); p.OptionKey != "o2" {
		t.Fatalf("not recorded: %+v", p)
	}
}

// Losing the menu's requirement does not trap its roles on a member.
func TestARequirementGatesAddingOnly(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Requires = []string{"900"}
	m := r.menu(t, "colours", s)
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuNeeds {
		t.Fatalf("added without the requirement: %+v", o)
	}
	if o := r.pick(m, []string{"501"}, howToggle, "o1"); o.refused() || !slices.Equal(r.ops.removed, []string{"1001:501"}) {
		t.Fatalf("could not take it off: %+v", o)
	}
}

// A dropdown card has a button to take one's roles back off, since a
// select cannot be picked twice in a row; a one-of card calls it Leave.
func TestTheDropdownRemoveButton(t *testing.T) {
	r := newRig(t)
	s := Spec{Style: StyleDropdown, Mode: ModeOne, Options: []Option{opt("o1", "Owls", "501"), opt("o2", "Crows", "502")}}
	m := r.menu(t, "factions", s)
	b, _ := json.Marshal(card(m, ""))
	if !strings.Contains(string(b), `"label":"Leave"`) || !strings.Contains(string(b), pickID(m.ID, clearKey)) {
		t.Fatalf("no leave button: %s", b)
	}
	ix, _ := paneltest.IxPublicClick(t, user, pickID(m.ID, clearKey), nil)
	ix.Member().RoleIDs = []snowflake.ID{502}
	r.p.handlePick(ctx, ix, pickID(m.ID, clearKey))
	if !slices.Equal(r.ops.removed, []string{"1001:502"}) {
		t.Fatalf("removed %v", r.ops.removed)
	}

	s.Mode = ModeAddOnly
	if b, _ := json.Marshal(card(Menu{Spec: s}, "")); strings.Contains(string(b), `"label":"Remove mine"`) {
		t.Fatal("an add-only card offers removal")
	}
	s.Mode, s.MaxPicks = ModeToggle, 1
	if b, _ := json.Marshal(card(Menu{Spec: s}, "")); !strings.Contains(string(b), `"max_values":1`) {
		t.Fatalf("the select lets members pick past the cap: %s", b)
	}
}

// A guild's deny list for picking holds for reactions too, which the
// router never sees.
func TestADeniedMemberCannotPickByReaction(t *testing.T) {
	r, _ := reactionRig(t, ModeToggle)
	r.p.authorize = func(string, discord.Member, core.PermSpec) error { return errors.New("denied") }
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("🦉", 0), &discord.Member{User: discord.User{ID: who}})
	if len(r.ops.added) != 0 || !slices.Equal(r.ops.unreacted, []string{"1001:🦉"}) {
		t.Fatalf("added %v unreacted %v", r.ops.added, r.ops.unreacted)
	}
}

// A custom emoji matches by ID (renaming it breaks nothing); a unicode one
// with or without its variation selector.
func TestReactionMatching(t *testing.T) {
	s := Spec{Options: []Option{{Key: "o1", Emoji: "❤️"}, {Key: "o2", Emoji: "<:crow:123456789012345678>"}}}
	for _, e := range []discord.PartialEmoji{emoji("❤", 0), emoji("❤️", 0)} {
		if o, ok := s.optionByReaction(eventReactionKey(e)); !ok || o.Key != "o1" {
			t.Errorf("%q matched %+v %v", *e.Name, o, ok)
		}
	}
	if o, ok := s.optionByReaction(eventReactionKey(emoji("renamed", 123456789012345678))); !ok || o.Key != "o2" {
		t.Errorf("renamed emoji: %+v %v", o, ok)
	}
	for _, bad := range []string{"1", "!!", "*"} {
		if _, err := parseEmoji(bad); err == nil {
			t.Errorf("%q passed as an emoji", bad)
		}
	}
}

// Redrawing a reaction card for a text edit adds no reactions; a changed
// emoji set seeds again.
func TestRedrawsSeedOnlyWhatChanged(t *testing.T) {
	r, m := reactionRig(t, ModeToggle)
	_ = r.p.redraw(ctx, m)
	n := len(r.ops.reacted)
	m.Title = "new"
	_ = r.p.redraw(ctx, m)
	if len(r.ops.reacted) != n {
		t.Fatalf("a text edit re-seeded: %v", r.ops.reacted)
	}
	m.Options = append(slices.Clone(m.Options), Option{Key: "o3", Label: "Gulls", Emoji: "🐦", RoleIDs: []string{"503"}})
	_ = r.p.redraw(ctx, m)
	if len(r.ops.reacted) == n {
		t.Fatal("a new emoji was not seeded")
	}
}

// A chain never leads to a reaction menu: its private copy has nothing to
// react on.
func TestAChainNeverShowsAReactionMenu(t *testing.T) {
	r, reacts := reactionRig(t, ModeToggle)
	m := r.menu(t, "colours", colours())
	m.Next = reacts.ID
	m, _ = r.store.SaveMenu(ctx, m)
	_ = r.p.reload(ctx, guild)
	ix, wire := paneltest.IxPublicClick(t, user, pickID(m.ID, "o1"), nil)
	r.p.handlePick(ctx, ix, pickID(m.ID, "o1"))
	if strings.Contains(wire.All(), "Owls") {
		t.Fatalf("chained into a reaction menu: %s", wire.All())
	}
}

// A one-of pick whose record cannot be written changes nothing: it would
// let the next switch skip the cooldown.
func TestAPickThatCannotBeRecordedIsRefused(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "factions", Spec{Mode: ModeOne, Options: []Option{opt("o1", "Owls", "501")}})
	r.store.failSet = true
	if o := r.pick(m, nil, howToggle, "o1"); o.key != voice.KeyRoleMenuRefused || len(r.ops.added) > 0 {
		t.Fatalf("%+v added %v", o, r.ops.added)
	}
}

// A reaction swap that half landed keeps the reaction: taking it back
// would come back as the member un-picking the new faction.
func TestAHalfLandedReactionIsKept(t *testing.T) {
	r, _ := reactionRig(t, ModeOne)
	r.ops.failRemove = true
	member := &discord.Member{User: discord.User{ID: who}, RoleIDs: []snowflake.ID{501}}
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("crow", 123456789012345678), member)
	if !slices.Equal(r.ops.added, []string{"1001:502"}) || len(r.ops.unreacted) != 0 {
		t.Fatalf("added %v unreacted %v", r.ops.added, r.ops.unreacted)
	}
}

// Moving a card whose new place cannot be saved takes the new card down
// and leaves the old one where it was.
func TestAMoveThatCannotBeSavedMovesNothing(t *testing.T) {
	r, m := reactionRig(t, ModeToggle)
	r.store.failSet = true
	ix, _ := paneltest.IxClick(t, op, setPrefix+"post:"+id(m), nil)
	note := r.p.postTo(ctx, ix, m.ID, "301")
	if !strings.Contains(note, "nothing moved") || slices.Contains(r.ops.deleted, "700") || len(r.ops.deleted) != 1 {
		t.Fatalf("%s deleted %v", note, r.ops.deleted)
	}
}
