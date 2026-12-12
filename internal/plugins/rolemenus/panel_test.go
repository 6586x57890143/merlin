package rolemenus

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

var ctx = context.Background()

func id(m Menu) string { return strconv.FormatInt(m.ID, 10) }

// submitOption is the option form submitted with roles picked in its
// selects, which paneltest.IxSubmit (text only) cannot say.
func submitOption(t *testing.T, customID string, text map[string]string, roles, requires []string) *core.Ix {
	t.Helper()
	label := func(c map[string]any) map[string]any { return map[string]any{"type": 18, "component": c} }
	var comps []any
	for k, v := range text {
		comps = append(comps, label(map[string]any{"type": 4, "custom_id": k, "value": v}))
	}
	resolved := map[string]any{}
	for _, id := range append(slices.Clone(roles), requires...) {
		resolved[id] = map[string]any{"id": id, "name": "r" + id, "permissions": "0"}
	}
	comps = append(comps,
		label(map[string]any{"type": 6, "custom_id": fRoles, "values": roles}),
		label(map[string]any{"type": 6, "custom_id": fRequires, "values": requires}))
	raw, _ := json.Marshal(map[string]any{
		"id": "1000", "application_id": "2", "type": 5, "token": "t", "version": 1, "guild_id": guild,
		"channel": map[string]any{"id": "101", "type": 0},
		"member":  map[string]any{"user": map[string]any{"id": op, "username": "op"}, "permissions": "0", "roles": []any{}, "joined_at": "2026-01-01T00:00:00Z"},
		"data":    map[string]any{"custom_id": customID, "components": comps, "resolved": map[string]any{"roles": resolved}},
	})
	r, _ := paneltest.Rest()
	ix, err := core.NewIx(raw, r)
	if err != nil {
		t.Fatal(err)
	}
	return ix
}

func TestBuildingAMenuFromThePanel(t *testing.T) {
	r := newRig(t)
	ix, wire := paneltest.IxCommand(t, op, "rolemenus", nil)
	r.p.handleSettings(ctx, ix)
	if !strings.Contains(wire.All(), "No menus yet") {
		t.Fatalf("empty panel: %s", wire.All())
	}

	ix, wire = paneltest.IxClick(t, op, setPrefix+"new:0", nil)
	r.p.handleSet(ctx, ix, setPrefix+"new:0")
	if !strings.Contains(wire.All(), `"custom_id":"rolemenus:form:new:0"`) {
		t.Fatalf("no form: %s", wire.All())
	}

	ix, wire = paneltest.IxSubmit(t, op, formPrefix+"new:0", map[string]string{fName: "Factions", fTitle: "Pick a side", fBody: "one only"})
	r.p.handleForm(ctx, ix, formPrefix+"new:0")
	menus, _ := r.store.Menus(ctx, guild)
	if len(menus) != 1 || menus[0].Name != "factions" || menus[0].Title != "Pick a side" || !strings.Contains(wire.All(), "Created") {
		t.Fatalf("menus %+v\n%s", menus, wire.All())
	}
	m := menus[0]

	ix = submitOption(t, formPrefix+"opt:"+id(m), map[string]string{fLabel: "Owls", fEmoji: "🦉"}, []string{"501", "590"}, []string{"900"})
	r.p.handleForm(ctx, ix, formPrefix+"opt:"+id(m))
	m, _ = r.p.stored(ctx, guild, m.ID)
	if len(m.Options) != 1 || !slices.Equal(m.Options[0].RoleIDs, []string{"501", "590"}) || m.Options[0].Requires != "900" || m.Options[0].Key != "o1" {
		t.Fatalf("option: %+v", m.Options)
	}

	// Editing keeps the key, so a posted card's buttons still answer.
	ix = submitOption(t, formPrefix+"opt:"+id(m)+":o1", map[string]string{fLabel: "Night owls", fEmoji: ""}, []string{"501"}, nil)
	r.p.handleForm(ctx, ix, formPrefix+"opt:"+id(m)+":o1")
	m, _ = r.p.stored(ctx, guild, m.ID)
	if m.Options[0].Key != "o1" || m.Options[0].Label != "Night owls" || m.Options[0].Requires != "" {
		t.Fatalf("edited: %+v", m.Options)
	}

	for _, set := range []struct{ id, value string }{{"style:" + id(m), "dropdown"}, {"mode:" + id(m), "one"}} {
		ix, _ = paneltest.IxPick(t, op, setPrefix+set.id, nil, set.value)
		r.p.handleSet(ctx, ix, setPrefix+set.id)
	}
	ix, _ = paneltest.IxSubmit(t, op, formPrefix+"limits:"+id(m), map[string]string{fMax: "", fCooldown: "3d"})
	r.p.handleForm(ctx, ix, formPrefix+"limits:"+id(m))
	m, _ = r.p.stored(ctx, guild, m.ID)
	if m.Style != StyleDropdown || m.Mode != ModeOne || m.Cooldown().Hours() != 72 {
		t.Fatalf("settings: %+v", m.Spec)
	}

	ix, wire = paneltest.IxComponent(t, op, setPrefix+"post:"+id(m), 8, nil, "300")
	r.p.handleSet(ctx, ix, setPrefix+"post:"+id(m))
	m, _ = r.p.stored(ctx, guild, m.ID)
	if !m.Posted() || m.ChannelID != "300" || len(r.ops.posted) != 1 || !strings.Contains(wire.All(), "Posted in") {
		t.Fatalf("post: %+v\n%s", m, wire.All())
	}
	for _, want := range []string{"rolemenus.created", "rolemenus.configured", "rolemenus.posted"} {
		if !strings.Contains(r.audit.all(), want) {
			t.Errorf("audit lacks %s:\n%s", want, r.audit.all())
		}
	}

	// A change to a posted menu redraws its card.
	ix, _ = paneltest.IxSubmit(t, op, formPrefix+"text:"+id(m), map[string]string{fName: "factions", fTitle: "Choose", fBody: "", fColor: "#3A7DBA"})
	r.p.handleForm(ctx, ix, formPrefix+"text:"+id(m))
	if len(r.ops.updated) != 1 {
		t.Fatalf("no redraw: %d", len(r.ops.updated))
	}
}

func TestAnEditDiscordRefusesIsUndone(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	r.ops.refuse = restErr(50035) // Invalid Form Body: the card itself
	ix, wire := paneltest.IxSubmit(t, op, formPrefix+"text:"+id(m), map[string]string{fName: "colours", fTitle: "New title"})
	r.p.handleForm(ctx, ix, formPrefix+"text:"+id(m))
	got, _ := r.p.stored(ctx, guild, m.ID)
	if got.Title != "colours" || !strings.Contains(wire.All(), "Discord refused the card") {
		t.Fatalf("title %q\n%s", got.Title, wire.All())
	}

	// Anything else (merlin lost the channel) keeps the edit.
	r.ops.refuse = errors.New("missing access")
	ix, wire = paneltest.IxSubmit(t, op, formPrefix+"text:"+id(m), map[string]string{fName: "colours", fTitle: "New title"})
	r.p.handleForm(ctx, ix, formPrefix+"text:"+id(m))
	got, _ = r.p.stored(ctx, guild, m.ID)
	if got.Title != "New title" || !strings.Contains(wire.All(), "could not be updated") {
		t.Fatalf("title %q\n%s", got.Title, wire.All())
	}
}

func TestARoleThatCannotBeHandedOutIsRefusedWhenBuilding(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", Spec{})
	r.refused["666"] = true
	ix := submitOption(t, formPrefix+"opt:"+id(m), map[string]string{fLabel: "Mods"}, []string{"666"}, nil)
	r.p.handleForm(ctx, ix, formPrefix+"opt:"+id(m))
	if got, _ := r.p.stored(ctx, guild, m.ID); len(got.Options) != 0 {
		t.Fatalf("saved: %+v", got.Options)
	}
}

func TestNamesAndConflicts(t *testing.T) {
	r := newRig(t)
	a := r.menu(t, "a", colours())
	r.menu(t, "b", colours())
	ix, wire := paneltest.IxSubmit(t, op, formPrefix+"text:"+id(a), map[string]string{fName: "b", fTitle: "t"})
	r.p.handleForm(ctx, ix, formPrefix+"text:"+id(a))
	if !strings.Contains(wire.All(), "already has that name") {
		t.Fatal(wire.All())
	}
	ix, wire = paneltest.IxSubmit(t, op, formPrefix+"new:0", map[string]string{fName: "has space", fTitle: "t"})
	r.p.handleForm(ctx, ix, formPrefix+"new:0")
	if !strings.Contains(wire.All(), "lowercase letters") {
		t.Fatal(wire.All())
	}
	// Two admins: the second save starts from a version that moved.
	stale := a
	if _, err := r.store.SaveMenu(ctx, a); err != nil {
		t.Fatal(err)
	}
	if _, err := r.store.SaveMenu(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
}

func TestOptionsReorderAndRemove(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	ix, _ := paneltest.IxClick(t, op, setPrefix+"down:"+id(m)+":o1", nil)
	r.p.handleSet(ctx, ix, setPrefix+"down:"+id(m)+":o1")
	ix, _ = paneltest.IxClick(t, op, setPrefix+"rmopt:"+id(m)+":o3", nil)
	r.p.handleSet(ctx, ix, setPrefix+"rmopt:"+id(m)+":o3")
	got, _ := r.p.stored(ctx, guild, m.ID)
	var keys []string
	for _, o := range got.Options {
		keys = append(keys, o.Key)
	}
	if !slices.Equal(keys, []string{"o2", "o1"}) {
		t.Fatalf("keys %v", keys)
	}
}

func TestDeletingAMenuTakesItsCardAndUnlinksChains(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	s := colours()
	s.Next = m.ID
	lead := r.menu(t, "intro", s)
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	ix, _ := paneltest.IxClick(t, op, setPrefix+"delete:"+id(m), nil)
	r.p.handleSet(ctx, ix, setPrefix+"delete:"+id(m))
	if _, err := r.p.stored(ctx, guild, m.ID); err == nil {
		t.Fatal("still stored")
	}
	if !slices.Equal(r.ops.deleted, []string{"700"}) {
		t.Fatalf("card: %v", r.ops.deleted)
	}
	if got, _ := r.p.stored(ctx, guild, lead.ID); got.Next != 0 {
		t.Fatal("a chain still leads to a deleted menu")
	}
}

func TestACardDeletedInDiscordIsForgotten(t *testing.T) {
	r := newRig(t)
	m := r.menu(t, "colours", colours())
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	r.ops.gone = true
	ix, wire := paneltest.IxClick(t, op, setPrefix+"refresh:"+id(m), nil)
	r.p.handleSet(ctx, ix, setPrefix+"refresh:"+id(m))
	if got, _ := r.p.stored(ctx, guild, m.ID); got.Posted() || !strings.Contains(wire.All(), "deleted in Discord") {
		t.Fatalf("%+v\n%s", got, wire.All())
	}
}

func TestPanelFitsDiscord(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Style, s.Options = StyleDropdown, manyOptions(100)
	m := r.menu(t, "big", s)
	r.menu(t, "other", colours())
	ix, _ := paneltest.IxCommand(t, op, "rolemenus", nil)
	for _, v := range []view{{}, {menu: m.ID}, {menu: m.ID, page: 3}, {menu: m.ID, option: "o40"}, {menu: m.ID, confirm: true}} {
		pn := r.p.panel(ctx, ix, v, "✓ note")
		n := 0
		for _, l := range pn.Layout() {
			n += countAll(l)
		}
		if n > maxComponents {
			t.Errorf("view %+v has %d components", v, n)
		}
		text := paneltest.IxTexts(pn)
		if len([]rune(text)) > 4000 {
			t.Errorf("view %+v has %d characters", v, len(text))
		}
	}
}

func countAll(c discord.Component) int {
	n := 1
	if parent, ok := c.(interface {
		SubComponents() func(func(discord.Component) bool)
	}); ok {
		for sub := range parent.SubComponents() {
			n += countAll(sub)
		}
	}
	return n
}

func TestPickingFromACard(t *testing.T) {
	r := newRig(t)
	next := r.menu(t, "pings", colours())
	s := colours()
	s.Next = next.ID
	m := r.menu(t, "colours", s)
	ix, wire := paneltest.IxPublicClick(t, user, pickID(m.ID, "o2"), nil)
	r.p.handlePick(ctx, ix, pickID(m.ID, "o2"))
	if !slices.Equal(r.ops.added, []string{"1001:502"}) {
		t.Fatalf("added %v", r.ops.added)
	}
	all := wire.All()
	if !strings.Contains(all, `\u003c@\u0026502\u003e`) || !strings.Contains(all, pickID(next.ID, "o1")) || !strings.Contains(all, `"flags":32832`) {
		t.Fatalf("answer: %s", all)
	}

	// A CustomID naming another guild's menu finds nothing.
	other, _ := r.store.CreateMenu(ctx, Menu{GuildID: "999", Name: "x", Spec: colours()})
	ix, wire = paneltest.IxPublicClick(t, user, pickID(other.ID, "o1"), nil)
	r.p.handlePick(ctx, ix, pickID(other.ID, "o1"))
	if !strings.Contains(wire.All(), "This menu is gone") || len(r.ops.added) != 1 {
		t.Fatalf("cross-guild: %s", wire.All())
	}
}

func TestPickingFromADropdown(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Style = StyleDropdown
	m := r.menu(t, "colours", s)
	ix, _ := paneltest.IxPublicClick(t, user, pickID(m.ID, "s0"), nil, "o1", "o3")
	r.p.handlePick(ctx, ix, pickID(m.ID, "s0"))
	if !slices.Equal(r.ops.added, []string{"1001:501", "1001:503"}) {
		t.Fatalf("added %v", r.ops.added)
	}
}

func reactionRig(t *testing.T, mode Mode) (*rig, Menu) {
	r := newRig(t)
	s := Spec{Style: StyleReactions, Mode: mode, Options: []Option{
		{Key: "o1", Label: "Owls", Emoji: "🦉", RoleIDs: []string{"501"}},
		{Key: "o2", Label: "Crows", Emoji: "<:crow:123456789012345678>", RoleIDs: []string{"502"}},
	}}
	m := r.menu(t, "factions", s)
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	_ = r.p.reload(ctx, guild)
	m, _ = r.p.stored(ctx, guild, m.ID)
	return r, m
}

func emoji(name string, id snowflake.ID) discord.PartialEmoji {
	e := discord.PartialEmoji{Name: &name}
	if id != 0 {
		e.ID = &id
	}
	return e
}

var (
	g, ch, msg, who = snowflake.MustParse(guild), snowflake.ID(300), snowflake.ID(700), snowflake.MustParse(user)
)

func TestReactions(t *testing.T) {
	r, _ := reactionRig(t, ModeOne)
	member := &discord.Member{User: discord.User{ID: who}, RoleIDs: []snowflake.ID{501}}
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("crow", 123456789012345678), member)
	if !slices.Equal(r.ops.added, []string{"1001:502"}) || !slices.Equal(r.ops.removed, []string{"1001:501"}) {
		t.Fatalf("swap: %v %v", r.ops.added, r.ops.removed)
	}
	if !slices.Equal(r.ops.unreacted, []string{"1001:🦉"}) {
		t.Fatalf("the swapped-out reaction stays: %v", r.ops.unreacted)
	}

	// Somebody else's message, an unknown emoji, merlin herself: nothing.
	r.p.HandleReactionAdd(ctx, g, ch, 701, who, emoji("🦉", 0), member)
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("🐸", 0), member)
	r.p.HandleReactionAdd(ctx, g, ch, msg, 2, emoji("🦉", 0), member)
	if len(r.ops.added) != 1 {
		t.Fatalf("acted on a reaction it should ignore: %v", r.ops.added)
	}

	// Taking the reaction back takes the role back, reading the member
	// from Discord since the event does not carry them.
	r.ops.members[user] = &discord.Member{User: discord.User{ID: who}, RoleIDs: []snowflake.ID{502}}
	r.p.HandleReactionRemove(ctx, g, ch, msg, who, emoji("crow", 123456789012345678))
	if !slices.Contains(r.ops.removed, "1001:502") {
		t.Fatalf("removed %v", r.ops.removed)
	}
}

func TestARefusedReactionIsTakenBack(t *testing.T) {
	r, _ := reactionRig(t, ModeToggle)
	r.held.held[user] = true
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("🦉", 0), &discord.Member{User: discord.User{ID: who}})
	if len(r.ops.added) != 0 || !slices.Equal(r.ops.unreacted, []string{"1001:🦉"}) {
		t.Fatalf("added %v unreacted %v", r.ops.added, r.ops.unreacted)
	}
}

func TestReactionsWhileThePluginIsOff(t *testing.T) {
	r, _ := reactionRig(t, ModeToggle)
	r.p.settings = settings{off: true}
	r.p.HandleReactionAdd(ctx, g, ch, msg, who, emoji("🦉", 0), &discord.Member{User: discord.User{ID: who}})
	if len(r.ops.added) != 0 {
		t.Fatal("acted while off")
	}
}

func TestPostingAReactionMenuSeedsItsEmoji(t *testing.T) {
	r, m := reactionRig(t, ModeToggle)
	if _, err := r.p.post(ctx, m, "301"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.ops.reacted, []string{"🦉", "crow:123456789012345678"}) {
		t.Fatalf("seeded %v", r.ops.reacted)
	}
	if r.p.Perms(guild)&discord.PermissionManageMessages == 0 {
		t.Fatal("a reaction menu needs Manage Messages to take reactions back")
	}
}

func TestADeletedRoleLeavesEveryMenu(t *testing.T) {
	r := newRig(t)
	s := colours()
	s.Requires = []string{"502", "900"}
	s.Options = append(s.Options, Option{Key: "o4", Label: "Teal", RoleIDs: []string{"504"}, Requires: "502"})
	m := r.menu(t, "colours", s)
	_ = r.store.SetPosted(ctx, guild, m.ID, "300", "700")
	r.p.HandleRoleDeleted(ctx, guild, "502")
	got, _ := r.p.stored(ctx, guild, m.ID)
	if len(got.Options) != 3 || got.Options[2].Requires != "" || !slices.Equal(got.Requires, []string{"900"}) {
		t.Fatalf("%+v", got.Spec)
	}
	if len(r.ops.updated) != 1 || !strings.Contains(r.audit.all(), "rolemenus.role_pruned") {
		t.Fatal("card not redrawn or prune not audited")
	}
}

func TestPermsFollowWhatIsInUse(t *testing.T) {
	r := newRig(t)
	if r.p.Perms(guild) != 0 {
		t.Fatal("no menus, no asks")
	}
	r.menu(t, "colours", colours())
	if p := r.p.Perms(guild); p&discord.PermissionManageRoles == 0 || p&discord.PermissionManageMessages != 0 {
		t.Fatalf("%v", p)
	}
}
