package rolemenus

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/ui"
)

// Form field IDs.
const (
	fName, fTitle, fBody, fColor = "name", "title", "body", "color"
	fMax, fCooldown              = "max", "cooldown"
	fFile                        = "file"
	fLabel, fEmoji, fAbout       = "label", "emoji", "about"
	fRoles, fRequires            = "roles", "requires"
)

// openForm answers a click with the form it asks for, prefilled with what
// is stored now.
func (p *Plugin) openForm(ctx context.Context, ix *core.Ix, verb string, id int64, key string) {
	var m Menu
	if verb != "new" {
		var err error
		if m, err = p.stored(ctx, ix.GuildID, id); err != nil {
			ix.Tell("✗ " + capitalize(err.Error()) + ".")
			return
		}
	}
	target := strconv.FormatInt(id, 10)
	switch verb {
	case "new":
		_ = ix.OpenModal(formPrefix+"new:0", "New role menu",
			ui.Field(fName, "Name (lowercase, for the panel)", "", "factions", false, true),
			ui.Field(fTitle, "Title on the card", "", "Pick your faction", false, true),
			ui.Field(fBody, "Text on the card (optional)", "", "Markdown works here.", true, false),
		)
	case "text":
		_ = ix.OpenModal(formPrefix+"text:"+target, "Edit "+m.Name,
			ui.Field(fName, "Name (lowercase, for the panel)", m.Name, "", false, true),
			ui.Field(fTitle, "Title on the card", m.Title, "", false, true),
			ui.Field(fBody, "Text on the card (optional)", m.Body, "Markdown works here.", true, false),
			ui.Field(fColor, "Colour (optional)", formatColor(m.Color), "#3A7DBA", false, false),
		)
	case "limits":
		most, wait := "", ""
		if m.MaxPicks > 0 {
			most = strconv.Itoa(m.MaxPicks)
		}
		if m.CooldownSeconds > 0 {
			wait = core.FormatDuration(m.Cooldown())
		}
		_ = ix.OpenModal(formPrefix+"limits:"+target, "Limits on "+m.Name,
			ui.Field(fMax, "Most options one member holds (blank: no cap)", most, "3", false, false),
			ui.Field(fCooldown, "Pick one: wait before switching (blank: none)", wait, "3d, 12h or 90m", false, false),
		)
	case "banner":
		one := 1
		_ = ix.OpenModal(formPrefix+"banner:"+target, "Banner for "+m.Name, discord.LabelComponent{
			Label:       "PNG, JPEG or GIF, wide works best",
			Description: "Shown across the top of the card. Re-saved without its metadata.",
			Component:   discord.FileUploadComponent{CustomID: fFile, MinValues: &one, MaxValues: 1, Required: true},
		})
	case "addopt", "editopt":
		var o Option
		if verb == "editopt" {
			var ok bool
			if o, ok = m.Option(key); !ok {
				ix.Tell("✗ That option is gone.")
				return
			}
			target += ":" + key
		}
		one, zero := 1, 0
		_ = ix.OpenModal(formPrefix+"opt:"+target, "Option on "+m.Name,
			ui.Field(fLabel, "Label", o.Label, "Night owls", false, true),
			ui.Field(fEmoji, "Emoji (optional)", o.Emoji, "🦉 or <:name:id>", false, false),
			ui.Field(fAbout, "Description (dropdown and reactions only)", o.Description, "Up past midnight", false, false),
			discord.LabelComponent{Label: "Roles it gives (one to five)", Component: discord.RoleSelectMenuComponent{
				CustomID: fRoles, MinValues: &one, MaxValues: maxBundle, Required: true,
				DefaultValues: roleDefaults(o.RoleIDs)}},
			discord.LabelComponent{Label: "Needs this role first (optional)", Component: discord.RoleSelectMenuComponent{
				CustomID: fRequires, MinValues: &zero, MaxValues: 1, DefaultValues: roleDefaults(nonEmpty(o.Requires))}},
		)
	}
}

func nonEmpty(s string) []string {
	if s == "" {
		return nil
	}
	return []string{s}
}

func roleDefaults(ids []string) []discord.SelectMenuDefaultValue {
	var out []discord.SelectMenuDefaultValue
	for _, id := range ids {
		out = append(out, discord.SelectMenuDefaultValue{ID: core.ID(id), Type: discord.SelectMenuDefaultValueTypeRole})
	}
	return out
}

// handleForm applies a submitted form and redraws the panel it came from.
func (p *Plugin) handleForm(ctx context.Context, ix *core.Ix, customID string) {
	kind, arg, _ := strings.Cut(strings.TrimPrefix(customID, formPrefix), ":")
	id, key := parseTarget(arg)
	sub, ok := ix.I.(discord.ModalSubmitInteraction)
	if !ok {
		return
	}
	if err := ix.DeferPanelUpdate(); err != nil {
		p.log.Error("rolemenus: defer", "err", err)
		return
	}
	in := ix.ModalValues()
	v := view{menu: id}
	var note string
	switch kind {
	case "new":
		v.menu, note = p.create(ctx, ix, in)
	case "text":
		note = p.edit(ctx, ix, id, "text", func(m *Menu) error {
			color, err := parseColor(in[fColor])
			if err != nil {
				return err
			}
			m.Name, m.Title, m.Body, m.Color = strings.ToLower(strings.TrimSpace(in[fName])), strings.TrimSpace(in[fTitle]), strings.TrimSpace(in[fBody]), color
			return nil
		})
	case "limits":
		note = p.edit(ctx, ix, id, "limits", func(m *Menu) error {
			most, wait, err := parseLimits(in[fMax], in[fCooldown])
			if err != nil {
				return err
			}
			m.MaxPicks, m.CooldownSeconds = most, int64(wait/time.Second)
			return nil
		})
	case "banner":
		note = p.uploadBanner(ctx, ix, id, sub.Data.Attachments(fFile))
	case "opt":
		v.option = key
		roles, requires := selected(sub, fRoles), selected(sub, fRequires)
		note = p.edit(ctx, ix, id, "option", func(m *Menu) error {
			o := Option{Key: key, Label: strings.TrimSpace(in[fLabel]), Emoji: strings.TrimSpace(in[fEmoji]),
				Description: strings.TrimSpace(in[fAbout]), RoleIDs: roles}
			if len(requires) > 0 {
				o.Requires = requires[0]
			}
			if key == "" {
				o.Key = m.newKey()
				m.Options = append(m.Options, o)
				v.option = o.Key
				return nil
			}
			i := slices.IndexFunc(m.Options, func(x Option) bool { return x.Key == key })
			if i < 0 {
				return errors.New("that option is gone")
			}
			m.Options[i] = o
			return nil
		})
		if strings.HasPrefix(note, "✗") {
			v.option = key
		}
	default:
		note = "✗ That form is out of date."
	}
	if err := ix.FollowUpPanel(p.panel(ctx, ix, v, note)); err != nil {
		p.log.Error("rolemenus: panel follow-up", "err", err)
	}
}

func selected(sub discord.ModalSubmitInteraction, id string) []string {
	c, ok := sub.Data.RoleSelectMenu(id)
	if !ok {
		return nil
	}
	return core.IDStrings(c.Values)
}

func parseLimits(most, wait string) (int, time.Duration, error) {
	n := 0
	if s := strings.TrimSpace(most); s != "" {
		var err error
		if n, err = strconv.Atoi(s); err != nil || n < 0 {
			return 0, 0, errors.New("the most picks is a whole number")
		}
	}
	var d time.Duration
	if s := strings.TrimSpace(wait); s != "" && s != "0" {
		var err error
		if d, err = core.ParseFlexibleDuration(s); err != nil {
			return 0, 0, err
		}
	}
	return n, d, nil
}

// create stores a new menu from the new-menu form and returns its ID, 0
// when it was refused.
func (p *Plugin) create(ctx context.Context, ix *core.Ix, in map[string]string) (int64, string) {
	menus, err := p.store.Menus(ctx, ix.GuildID)
	if err != nil {
		return 0, "✗ Could not read the menus: " + err.Error()
	}
	if len(menus) >= maxMenus {
		return 0, "✗ A server can have " + strconv.Itoa(maxMenus) + " menus."
	}
	m := Menu{GuildID: ix.GuildID, Name: strings.ToLower(strings.TrimSpace(in[fName])),
		Spec: Spec{Title: strings.TrimSpace(in[fTitle]), Body: strings.TrimSpace(in[fBody]), Style: StyleButtons, Mode: ModeToggle}}
	if err := validateName(m.Name); err != nil {
		return 0, "✗ " + capitalize(err.Error()) + "."
	}
	if err := m.validate(); err != nil {
		return 0, "✗ " + capitalize(err.Error()) + "."
	}
	m, err = p.store.CreateMenu(ctx, m)
	if errors.Is(err, ErrNameTaken) {
		return 0, "✗ Another menu already has that name."
	}
	if err != nil {
		return 0, "✗ Could not create it: " + err.Error()
	}
	p.reloadLogged(ctx, ix.GuildID)
	p.auditConfig(ctx, ix, "rolemenus.created", "menu="+quote(m.Name))
	return m.ID, "✓ Created. Add options, pick a style, then post it."
}

// uploadBanner fetches, cleans and stores the one file the banner form
// took.
func (p *Plugin) uploadBanner(ctx context.Context, ix *core.Ix, id int64, files []discord.Attachment) string {
	if len(files) != 1 {
		return "✗ Upload one image."
	}
	if files[0].Size > maxBannerBytes {
		return "✗ The image is over " + strconv.Itoa(maxBannerBytes>>20) + " MB."
	}
	raw, err := p.fetch(ctx, files[0].URL)
	if err != nil {
		return "✗ Could not read the upload: " + err.Error()
	}
	data, name, err := cleanBanner(raw)
	if err != nil {
		return "✗ " + capitalize(err.Error()) + "."
	}
	return p.setBanner(ctx, ix, id, data, name)
}
