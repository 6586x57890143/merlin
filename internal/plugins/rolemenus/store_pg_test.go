package rolemenus

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/6586x57890143/merlin/internal/dbtest"
)

func TestPostgresStore(t *testing.T) {
	pool := dbtest.Pool(t)
	s := NewPostgresStore(pool)
	ctx, g := context.Background(), t.Name()
	t.Cleanup(func() {
		_, _ = pool.Exec(ctx, `DELETE FROM rolemenus WHERE guild_id = $1`, g)
		_, _ = pool.Exec(ctx, `DELETE FROM rolemenu_welcome WHERE guild_id = $1`, g)
	})

	m, err := s.CreateMenu(ctx, Menu{GuildID: g, Name: "factions", Spec: Spec{Title: "t", Style: StyleDropdown, Mode: ModeOne,
		Options: []Option{{Key: "o1", Label: "Owls", RoleIDs: []string{"501"}}}}})
	if err != nil || m.ID == 0 || m.Version != 1 {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := s.CreateMenu(ctx, Menu{GuildID: g, Name: "factions", Spec: m.Spec}); !errors.Is(err, ErrNameTaken) {
		t.Fatalf("duplicate name: %v", err)
	}
	stale := m
	m.Title = "Pick"
	if m, err = s.SaveMenu(ctx, m); err != nil || m.Version != 2 {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := s.SaveMenu(ctx, stale); !errors.Is(err, ErrConflict) {
		t.Fatalf("stale save: %v", err)
	}
	if err := s.SetPosted(ctx, g, m.ID, "300", "700"); err != nil {
		t.Fatal(err)
	}
	if err := s.SetBanner(ctx, g, m.ID, []byte("png"), "banner.png"); err != nil {
		t.Fatal(err)
	}
	list, err := s.Menus(ctx, g)
	if err != nil || len(list) != 1 || list[0].Title != "Pick" || list[0].MessageID != "700" || list[0].BannerName != "banner.png" || list[0].Options[0].Label != "Owls" {
		t.Fatalf("%+v %v", list, err)
	}
	if data, name, err := s.Banner(ctx, g, m.ID); err != nil || string(data) != "png" || name != "banner.png" {
		t.Fatalf("%q %q %v", data, name, err)
	}
	if err := s.SetBanner(ctx, g, m.ID, nil, "ignored"); err != nil {
		t.Fatal(err)
	}
	if data, name, _ := s.Banner(ctx, g, m.ID); data != nil || name != "" {
		t.Fatal("banner not cleared")
	}

	at := time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC)
	if _, ok, err := s.Pick(ctx, m.ID, "u1"); ok || err != nil {
		t.Fatalf("no pick yet: %v %v", ok, err)
	}
	if err := s.SetPick(ctx, g, Pick{MenuID: m.ID, UserID: "u1", OptionKey: "o1", PickedAt: at, Adopted: true}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetPick(ctx, g, Pick{MenuID: m.ID, UserID: "u1", OptionKey: "", PickedAt: at}); err != nil {
		t.Fatal(err)
	}
	if p, ok, err := s.Pick(ctx, m.ID, "u1"); !ok || err != nil || p.OptionKey != "" || p.Adopted || !p.PickedAt.Equal(at) {
		t.Fatalf("%+v %v", p, err)
	}
	if picks, err := s.Picks(ctx, m.ID); err != nil || len(picks) != 1 {
		t.Fatalf("%+v %v", picks, err)
	}
	if err := s.DeletePick(ctx, m.ID, "u1"); err != nil {
		t.Fatal(err)
	}

	if n, err := s.AdoptPicks(ctx, g, m.ID, map[string]string{"u3": "o1", "u4": "o1"}, at); err != nil || n != 2 {
		t.Fatalf("adopt: %d %v", n, err)
	}
	if n, err := s.AdoptPicks(ctx, g, m.ID, map[string]string{"u3": "o1", "u5": "o1"}, at); err != nil || n != 1 {
		t.Fatalf("adopt again keeps existing rows: %d %v", n, err)
	}
	if p, _, _ := s.Pick(ctx, m.ID, "u5"); !p.Adopted || p.OptionKey != "o1" {
		t.Fatalf("%+v", p)
	}
	if n, err := s.AdoptPicks(ctx, g, m.ID, nil, at); err != nil || n != 0 {
		t.Fatal(n, err)
	}

	if err := s.SetWelcome(ctx, g, Welcome{MenuID: m.ID, ChannelID: "300"}); err != nil {
		t.Fatal(err)
	}
	if w, ok, err := s.Welcome(ctx, g); !ok || err != nil || w.ChannelID != "300" {
		t.Fatalf("%+v %v", w, err)
	}
	// Deleting the menu takes its picks and its welcome with it.
	_ = s.SetPick(ctx, g, Pick{MenuID: m.ID, UserID: "u2", OptionKey: "o1", PickedAt: at})
	if err := s.DeleteMenu(ctx, g, m.ID); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Welcome(ctx, g); ok {
		t.Fatal("welcome outlived its menu")
	}
	if picks, _ := s.Picks(ctx, m.ID); len(picks) != 0 {
		t.Fatal("picks outlived their menu")
	}
	if err := s.SetWelcome(ctx, g, Welcome{}); err != nil {
		t.Fatal(err)
	}
}
