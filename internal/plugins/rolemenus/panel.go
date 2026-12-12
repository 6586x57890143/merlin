package rolemenus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/rest"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/ui"
)

// /rolemenus settings is one panel: the guild's menus, one page per menu,
// one per option. Mods may look; changing anything is TierAdmin, since a
// menu decides which roles every member can give themselves.
const (
	actionView      = "rolemenus.view"
	actionConfigure = "rolemenus.configure"

	viewPrefix = "rolemenus:view:"
	setPrefix  = "rolemenus:set:"
	formPrefix = "rolemenus:form:"

	// maxMenus keeps a guild's menus inside one select.
	maxMenus = 25
	// maxListed is how many options a menu page lists before "and N more".
	maxListed = 25
	// maxListChars is the option list's share of the panel's text.
	maxListChars = 2000
)

var (
	viewSpec = core.PermSpec{Tier: core.TierMod, Action: actionView}
	setSpec  = core.PermSpec{Tier: core.TierAdmin, Action: actionConfigure}
)

func (p *Plugin) registerCommands() {
	p.commands.RegisterCommand(p.Name(), discord.SlashCommandCreate{
		Name:        "rolemenus",
		Description: "Cards members pick their own roles from",
		Options: append([]discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{Name: "settings", Description: "Build, post and edit role menus on one panel"},
		}, modOptions()...),
	})
	p.commands.HandleIx("rolemenus", "settings", viewSpec, p.handleSettings)
	p.commands.HandleComponentIx(p.Name(), pickPrefix, pickSpec, p.handlePick)
	p.commands.HandleComponentIx(p.Name(), viewPrefix, viewSpec, p.handleView)
	p.commands.HandleComponentIx(p.Name(), setPrefix, setSpec, p.handleSet)
	p.commands.HandleModalIx(p.Name(), formPrefix, setSpec, p.handleForm)
	p.commands.HandleComponentIx(p.Name(), openPrefix, pickSpec, p.handleOpen)
	p.registerMod()
}

func (p *Plugin) handleSettings(ctx context.Context, ix *core.Ix) {
	if err := ix.RespondPanel(p.panel(ctx, ix, view{}, "")); err != nil {
		p.log.Error("rolemenus: panel", "err", err)
	}
}

// view is where the panel is: no menu is the list, a menu its page, an
// option that option's page. page turns a long option list.
type view struct {
	menu    int64
	option  string
	page    int
	confirm bool
}

func (v view) id() string {
	s := strconv.FormatInt(v.menu, 10)
	if v.option != "" {
		s += ":" + v.option
	}
	return s
}

// handleView is navigation: opening a menu, an option, a page of options,
// the delete confirmation. Read tier.
func (p *Plugin) handleView(ctx context.Context, ix *core.Ix, customID string) {
	verb, arg, _ := strings.Cut(strings.TrimPrefix(customID, viewPrefix), ":")
	var v view
	switch verb {
	case "open":
		v.menu, _ = strconv.ParseInt(ix.FirstValue(), 10, 64)
	case "menu":
		id, page, _ := strings.Cut(arg, ":")
		v.menu, _ = strconv.ParseInt(id, 10, 64)
		v.page, _ = strconv.Atoi(page)
	case "opt":
		v.menu, _ = strconv.ParseInt(arg, 10, 64)
		v.option = ix.FirstValue()
	case "confirm":
		v.menu, _ = strconv.ParseInt(arg, 10, 64)
		v.confirm = true
	case "preview":
		id, _ := strconv.ParseInt(arg, 10, 64)
		p.preview(ctx, ix, id)
		return
	}
	if err := ix.UpdatePanel(p.panel(ctx, ix, v, "")); err != nil {
		p.log.Error("rolemenus: panel", "err", err)
	}
}

// preview shows a menu's card privately, as members will see it, minus
// the banner. Its controls work: picking from a preview is a real pick.
func (p *Plugin) preview(ctx context.Context, ix *core.Ix, id int64) {
	m, ok := p.menu(ctx, ix.GuildID, id)
	if !ok {
		ix.Tell("✗ That menu is gone.")
		return
	}
	if err := ix.RespondComponents([]discord.LayoutComponent{card(m, "")}); err != nil {
		ix.Tell("✗ Discord would not draw that card: " + err.Error())
	}
}

// panel draws v. Everything is read fresh; nothing is remembered between
// clicks.
func (p *Plugin) panel(ctx context.Context, ix *core.Ix, v view, note string) core.Panel {
	pn := core.Panel{Color: core.ColorInfo, Title: "Role menus", Plugin: p.Name(), Note: note,
		Line:   "Cards members pick their own roles from",
		Footer: "Every change here is audited. A role that can moderate or manage anything is never handed out."}
	canSet := p.commands.Perms().Allows(ix, setSpec)
	menus, err := p.store.Menus(ctx, ix.GuildID)
	if err != nil {
		pn.Color, pn.Note = core.ColorError, "✗ Could not read the menus: "+err.Error()
		return pn
	}
	i := slices.IndexFunc(menus, func(m Menu) bool { return m.ID == v.menu })
	switch {
	case v.menu == 0 || i < 0:
		pn.Parts = p.homeParts(menus, canSet)
		pn.Parts = append(pn.Parts, p.welcomeParts(ctx, ix.GuildID, menus, canSet)...)
	case v.confirm:
		m := menus[i]
		pn.Color = core.ColorWarning
		pn.Parts = []discord.ContainerSubComponent{
			ui.Text(fmt.Sprintf("Delete **%s**? Its card goes too, and every faction record on it. Roles members already hold stay theirs.", m.Name)),
			ui.Row(
				ui.Button("Delete it", setPrefix+"delete:"+v.id(), discord.ButtonStyleDanger, !canSet),
				ui.Button("Keep it", viewPrefix+"menu:"+v.id(), discord.ButtonStyleSecondary, false),
			),
		}
	case v.option != "":
		pn.Parts = p.optionParts(menus[i], v, canSet)
	default:
		pn.Parts = p.menuParts(menus, i, v, canSet)
	}
	return pn
}

func (p *Plugin) homeParts(menus []Menu, canSet bool) []discord.ContainerSubComponent {
	var lines []string
	var opts []discord.StringSelectMenuOption
	for _, m := range menus {
		where := "not posted"
		if m.Posted() {
			where = core.MentionChannel(m.ChannelID)
		}
		lines = append(lines, fmt.Sprintf("**%s**: %d %s, %s, %s", m.Name, len(m.Options), plural(len(m.Options), "option"), describeMode(m.Spec), where))
		opts = append(opts, discord.StringSelectMenuOption{Label: m.Name, Value: strconv.FormatInt(m.ID, 10),
			Description: clip(m.Title, maxDescriptionLen)})
	}
	text := "No menus yet. A menu is a card in a channel: a title, some text, an optional banner, and options that each hand out one to five roles."
	if len(lines) > 0 {
		text = strings.Join(lines, "\n")
	}
	parts := []discord.ContainerSubComponent{ui.Text(text)}
	if len(opts) > 0 {
		parts = append(parts, ui.Row(ui.StringSelect(viewPrefix+"open", "Open a menu", opts, false, false)))
	}
	parts = append(parts, ui.Row(ui.Button("New menu", setPrefix+"new:0", discord.ButtonStylePrimary, !canSet || len(menus) >= maxMenus)))
	return parts
}

// welcomeParts is the newcomer picker's controls: which menu a new member
// is pointed at, and where when their DMs are shut.
func (p *Plugin) welcomeParts(ctx context.Context, guildID string, menus []Menu, canSet bool) []discord.ContainerSubComponent {
	if len(menus) == 0 {
		return nil
	}
	w, on, err := p.store.Welcome(ctx, guildID)
	if err != nil {
		return []discord.ContainerSubComponent{ui.Text("-# Could not read the newcomer setting: " + err.Error())}
	}
	text := "**Newcomers** aren't pointed at a menu."
	var opts []discord.StringSelectMenuOption
	for _, m := range menus {
		opts = append(opts, discord.StringSelectMenuOption{Label: m.Name, Value: strconv.FormatInt(m.ID, 10), Default: on && m.ID == w.MenuID})
		if on && m.ID == w.MenuID {
			where := "the menu's own channel"
			if w.ChannelID != "" {
				where = core.MentionChannel(w.ChannelID)
			}
			text = "**Newcomers** get a DM pointing at **" + m.Name + "**, or a nudge in " + where + " when their DMs are shut. Needs the Server Members intent."
		}
	}
	return []discord.ContainerSubComponent{
		ui.Text(text),
		ui.Row(ui.StringSelect(setPrefix+"welcome:0", "Point newcomers at...", opts, false, !canSet)),
		ui.Row(ui.ChannelSelect(setPrefix+"welcomech:0", "Nudge in this channel when DMs are shut", w.ChannelID, !canSet || !on, discord.ChannelTypeGuildText)),
		ui.Row(ui.Button("Stop pointing newcomers", setPrefix+"unwelcome:0", discord.ButtonStyleSecondary, !canSet || !on)),
	}
}

func strictLabel(m Menu) string {
	if m.Strict {
		return "Lost requirement: take back"
	}
	return "Lost requirement: keep"
}

func hasRequirements(s Spec) bool {
	return len(s.Requires) > 0 || slices.ContainsFunc(s.Options, func(o Option) bool { return o.Requires != "" })
}

func describeMode(s Spec) string {
	switch s.Mode {
	case ModeOne:
		return "pick one, " + string(s.Style)
	case ModeAddOnly:
		return "add only, " + string(s.Style)
	}
	return string(s.Style)
}

func plural(n int, word string) string {
	if n == 1 {
		return word
	}
	return word + "s"
}

func (p *Plugin) menuParts(menus []Menu, i int, v view, canSet bool) []discord.ContainerSubComponent {
	m := menus[i]
	id := strconv.FormatInt(m.ID, 10)
	rows := [][2]string{{"name", m.Name}, {"style", string(m.Style)}, {"mode", string(m.Mode)}}
	if m.Mode == ModeOne {
		wait := "none"
		if cd := m.Cooldown(); cd > 0 {
			wait = core.FormatDuration(cd)
		}
		rows = append(rows, [2]string{"switch wait", wait})
	} else {
		most := "no cap"
		if m.MaxPicks > 0 {
			most = strconv.Itoa(m.MaxPicks)
		}
		rows = append(rows, [2]string{"most picks", most})
	}
	banner := "none"
	if m.BannerName != "" {
		banner = "yes"
	}
	rows = append(rows, [2]string{"banner", banner}, [2]string{"colour", or(formatColor(m.Color), "none")})
	if len(m.Requires) > 0 {
		rows = append(rows, [2]string{"needs", mentionsOr(m.Requires)})
	}
	next := "nothing"
	for _, o := range menus {
		if o.ID == m.Next && m.Next != 0 {
			next = o.Name
		}
	}
	rows = append(rows, [2]string{"leads to", next})
	if m.Posted() {
		rows = append(rows, [2]string{"card", fmt.Sprintf("https://discord.com/channels/%s/%s/%s", m.GuildID, m.ChannelID, m.MessageID)})
	} else {
		rows = append(rows, [2]string{"card", "not posted"})
	}
	parts := []discord.ContainerSubComponent{ui.Text("### " + m.Title + "\n" + core.Readout(rows)), ui.Text(optionList(m))}

	styleOpts := make([]discord.StringSelectMenuOption, len(styles))
	for n, s := range styles {
		styleOpts[n] = discord.StringSelectMenuOption{Label: "Style: " + string(s), Value: string(s), Default: s == m.Style, Description: styleAbout[s]}
	}
	modeOpts := make([]discord.StringSelectMenuOption, len(modes))
	for n, md := range modes {
		modeOpts[n] = discord.StringSelectMenuOption{Label: "Mode: " + string(md), Value: string(md), Default: md == m.Mode, Description: modeAbout[md]}
	}
	nextOpts := []discord.StringSelectMenuOption{{Label: "Leads to nothing", Value: "0", Default: m.Next == 0}}
	for _, o := range menus {
		if o.ID != m.ID && len(nextOpts) < ui.MaxSelectValues {
			nextOpts = append(nextOpts, discord.StringSelectMenuOption{Label: "Leads to " + o.Name, Value: strconv.FormatInt(o.ID, 10), Default: o.ID == m.Next})
		}
	}
	parts = append(parts,
		ui.Row(ui.StringSelect(setPrefix+"style:"+id, "Style", styleOpts, false, !canSet)),
		ui.Row(ui.StringSelect(setPrefix+"mode:"+id, "Mode", modeOpts, false, !canSet)),
		ui.Row(
			ui.Button("Edit text", setPrefix+"text:"+id, discord.ButtonStyleSecondary, !canSet),
			ui.Button("Limits", setPrefix+"limits:"+id, discord.ButtonStyleSecondary, !canSet),
			ui.Button("Banner", setPrefix+"banner:"+id, discord.ButtonStyleSecondary, !canSet),
			ui.Button("Clear banner", setPrefix+"unbanner:"+id, discord.ButtonStyleSecondary, !canSet || m.BannerName == ""),
			ui.Button("Preview", viewPrefix+"preview:"+id, discord.ButtonStyleSecondary, len(m.Options) == 0),
		),
		ui.Row(ui.RoleSelect(setPrefix+"requires:"+id, "Only members with one of these roles (optional)", m.Requires, maxRequires, !canSet)),
		ui.Row(ui.StringSelect(setPrefix+"next:"+id, "After a pick, offer...", nextOpts, false, !canSet)),
	)
	if len(m.Options) > 0 {
		pages := (len(m.Options) + ui.MaxSelectValues - 1) / ui.MaxSelectValues
		page := min(max(v.page, 0), pages-1)
		var opts []discord.StringSelectMenuOption
		for _, o := range m.Options[page*ui.MaxSelectValues : min(len(m.Options), (page+1)*ui.MaxSelectValues)] {
			opts = append(opts, discord.StringSelectMenuOption{Label: clip(o.Label, 100), Value: o.Key, Emoji: emojiOf(o)})
		}
		parts = append(parts, ui.Row(ui.StringSelect(viewPrefix+"opt:"+id, "Edit an option...", opts, false, false)))
		if pages > 1 {
			parts = append(parts, ui.Row(
				ui.Button("◀ Options", fmt.Sprintf("%smenu:%s:%d", viewPrefix, id, page-1), discord.ButtonStyleSecondary, page == 0),
				ui.Button(fmt.Sprintf("%d/%d", page+1, pages), viewPrefix+"noop", discord.ButtonStyleSecondary, true),
				ui.Button("Options ▶", fmt.Sprintf("%smenu:%s:%d", viewPrefix, id, page+1), discord.ButtonStyleSecondary, page >= pages-1),
			))
		}
	}
	postLabel := "Post the card in..."
	if m.Posted() {
		postLabel = "Move the card to..."
	}
	parts = append(parts,
		ui.Row(ui.ChannelSelect(setPrefix+"post:"+id, postLabel, m.ChannelID, !canSet || len(m.Options) == 0, discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews)),
		ui.Row(
			ui.Button("Add option", setPrefix+"addopt:"+id, discord.ButtonStylePrimary, !canSet || len(m.Options) >= m.optionLimit()),
			ui.Button("Redraw card", setPrefix+"refresh:"+id, discord.ButtonStyleSecondary, !canSet || !m.Posted()),
			ui.Button(strictLabel(m), setPrefix+"strict:"+id, discord.ButtonStyleSecondary, !canSet || !hasRequirements(m.Spec)),
			ui.Button("Delete", viewPrefix+"confirm:"+id, discord.ButtonStyleDanger, !canSet),
			ui.Button("All menus", viewPrefix+"home", discord.ButtonStyleSecondary, false),
		),
	)
	if m.Mode == ModeOne {
		parts = append(parts, ui.Row(
			ui.Button("Adopt current holders", setPrefix+"adopt:"+id, discord.ButtonStyleSecondary, !canSet || len(m.Options) == 0),
			ui.Button("Give recorded roles back", setPrefix+"restore:"+id, discord.ButtonStyleSecondary, !canSet || len(m.Options) == 0),
		))
	}
	return parts
}

var styleAbout = map[Style]string{
	StyleButtons:   "One button per option, up to 25",
	StyleDropdown:  "A dropdown, up to 100 options in four",
	StyleReactions: "React with an emoji, up to 20",
}

var modeAbout = map[Mode]string{
	ModeToggle:  "Pick to add, pick again to take off",
	ModeOne:     "One at a time, like a faction",
	ModeAddOnly: "Hands roles out, never takes them back",
}

func or(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}

// optionList is a menu's options as lines, cut short before they crowd
// the panel past Discord's text limit.
func optionList(m Menu) string {
	if len(m.Options) == 0 {
		return "No options yet: add one, then post the card."
	}
	var lines []string
	size := 0
	for n, o := range m.Options {
		// Bounded by length as well as count: 25 long labels with five
		// roles each would take the panel past Discord's 4000 characters.
		if n == maxListed || size > maxListChars {
			lines = append(lines, fmt.Sprintf("-# and %d more", len(m.Options)-n))
			break
		}
		line := fmt.Sprintf("%d. %s**%s** gives %s", n+1, or(o.Emoji+" ", ""), o.Label, core.MentionRoles(o.RoleIDs))
		if o.Requires != "" {
			line += ", needs " + core.MentionRole(o.Requires)
		}
		lines = append(lines, line)
		size += len(line) + 1
	}
	return strings.Join(lines, "\n")
}

func (p *Plugin) optionParts(m Menu, v view, canSet bool) []discord.ContainerSubComponent {
	o, ok := m.Option(v.option)
	if !ok {
		return []discord.ContainerSubComponent{ui.Text("That option is gone."),
			ui.Row(ui.Button("Back", viewPrefix+"menu:"+strconv.FormatInt(m.ID, 10), discord.ButtonStyleSecondary, false))}
	}
	rows := [][2]string{{"label", o.Label}, {"emoji", or(o.Emoji, "none")}, {"about", or(o.Description, "none")},
		{"gives", core.MentionRoles(o.RoleIDs)}}
	if o.Requires != "" {
		rows = append(rows, [2]string{"needs", core.MentionRole(o.Requires)})
	}
	idx := slices.IndexFunc(m.Options, func(x Option) bool { return x.Key == o.Key })
	arg := v.id()
	return []discord.ContainerSubComponent{
		ui.Text("### " + m.Name + ": option " + strconv.Itoa(idx+1) + "\n" + core.Readout(rows)),
		ui.Row(
			ui.Button("Edit", setPrefix+"editopt:"+arg, discord.ButtonStylePrimary, !canSet),
			ui.Button("Move up", setPrefix+"up:"+arg, discord.ButtonStyleSecondary, !canSet || idx == 0),
			ui.Button("Move down", setPrefix+"down:"+arg, discord.ButtonStyleSecondary, !canSet || idx == len(m.Options)-1),
			ui.Button("Remove", setPrefix+"rmopt:"+arg, discord.ButtonStyleDanger, !canSet),
			ui.Button("Back", viewPrefix+"menu:"+strconv.FormatInt(m.ID, 10), discord.ButtonStyleSecondary, false),
		),
	}
}

// parseTarget reads "menuID[:optionKey]".
func parseTarget(s string) (int64, string) {
	id, key, _ := strings.Cut(s, ":")
	n, _ := strconv.ParseInt(id, 10, 64)
	return n, key
}

// handleSet applies one control. The ones that open a form answer with it
// at once; the rest are deferred and redraw the panel when done, since
// posting a card or redrawing one with its banner can be slow.
func (p *Plugin) handleSet(ctx context.Context, ix *core.Ix, customID string) {
	verb, arg, _ := strings.Cut(strings.TrimPrefix(customID, setPrefix), ":")
	id, key := parseTarget(arg)
	switch verb {
	case "new", "text", "limits", "banner", "addopt", "editopt":
		p.openForm(ctx, ix, verb, id, key)
		return
	}
	if err := ix.DeferPanelUpdate(); err != nil {
		p.log.Error("rolemenus: defer", "err", err)
		return
	}
	v := view{menu: id}
	var note string
	switch verb {
	case "welcome":
		menu, _ := strconv.ParseInt(ix.FirstValue(), 10, 64)
		w, _, _ := p.store.Welcome(ctx, ix.GuildID)
		note, v = p.setWelcome(ctx, ix, menu, w.ChannelID), view{}
	case "unwelcome":
		note, v = p.setWelcome(ctx, ix, 0, ""), view{}
	case "strict":
		note = p.edit(ctx, ix, id, "take back on lost requirement", func(m *Menu) error {
			m.Strict = !m.Strict
			return nil
		})
	case "welcomech":
		w, _, _ := p.store.Welcome(ctx, ix.GuildID)
		note, v = p.setWelcome(ctx, ix, w.MenuID, ix.FirstValue()), view{}
	case "adopt":
		note = p.adopt(ctx, ix, id)
	case "restore":
		note = p.restore(ctx, ix, id)
	case "style":
		note = p.edit(ctx, ix, id, "style", func(m *Menu) error { m.Style = Style(ix.FirstValue()); return nil })
	case "mode":
		note = p.edit(ctx, ix, id, "mode", func(m *Menu) error { m.Mode = Mode(ix.FirstValue()); return nil })
	case "requires":
		added, removed := ix.SelectDiff(customID)
		note = p.edit(ctx, ix, id, "requires", func(m *Menu) error {
			m.Requires = applyDiff(m.Requires, added, removed)
			return nil
		})
	case "next":
		next, _ := strconv.ParseInt(ix.FirstValue(), 10, 64)
		note = p.edit(ctx, ix, id, "next", func(m *Menu) error {
			if next != 0 {
				n, ok := p.menu(ctx, ix.GuildID, next)
				if !ok || next == m.ID {
					return errors.New("that menu is gone")
				}
				if n.Style == StyleReactions {
					return errors.New("a reaction menu can't come next: its private copy has nothing to react on")
				}
			}
			m.Next = next
			return nil
		})
	case "up", "down":
		v.option = key
		note = p.edit(ctx, ix, id, "order", func(m *Menu) error {
			i := slices.IndexFunc(m.Options, func(o Option) bool { return o.Key == key })
			j := i - 1
			if verb == "down" {
				j = i + 1
			}
			if i < 0 || j < 0 || j >= len(m.Options) {
				return errors.New("that option can't move further")
			}
			m.Options = slices.Clone(m.Options)
			m.Options[i], m.Options[j] = m.Options[j], m.Options[i]
			return nil
		})
	case "rmopt":
		note = p.edit(ctx, ix, id, "option removed", func(m *Menu) error {
			m.Options = slices.DeleteFunc(slices.Clone(m.Options), func(o Option) bool { return o.Key == key })
			return nil
		})
	case "unbanner":
		note = p.setBanner(ctx, ix, id, nil, "")
	case "post":
		note = p.postTo(ctx, ix, id, ix.FirstValue())
	case "refresh":
		note = p.refresh(ctx, ix, id)
	case "delete":
		note = p.deleteMenu(ctx, ix, id)
		v = view{}
	default:
		note = "✗ That control is out of date. Run `/rolemenus settings` again."
	}
	if err := ix.FollowUpPanel(p.panel(ctx, ix, v, note)); err != nil {
		p.log.Error("rolemenus: panel follow-up", "err", err)
	}
}

func applyDiff(cur, added, removed []string) []string {
	out := slices.DeleteFunc(slices.Clone(cur), func(id string) bool { return slices.Contains(removed, id) })
	for _, id := range added {
		if !slices.Contains(out, id) {
			out = append(out, id)
		}
	}
	return out
}

// stored is menu id as Postgres has it now, not as the cache last saw it:
// every edit starts from the stored version, which SaveMenu checks.
func (p *Plugin) stored(ctx context.Context, guildID string, id int64) (Menu, error) {
	menus, err := p.store.Menus(ctx, guildID)
	if err != nil {
		return Menu{}, err
	}
	for _, m := range menus {
		if m.ID == id {
			return m, nil
		}
	}
	return Menu{}, errors.New("that menu is gone")
}

// edit changes menu id by change, checks the result against every limit,
// saves it, and redraws its card. If Discord refuses the redrawn card the
// change is undone, so a menu's stored definition and its card never
// disagree.
func (p *Plugin) edit(ctx context.Context, ix *core.Ix, id int64, what string, change func(*Menu) error) string {
	before, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	after := before
	after.Options = slices.Clone(before.Options)
	if err := change(&after); err != nil {
		return "✗ " + capitalize(err.Error()) + "."
	}
	if err := p.check(ix.GuildID, after); err != nil {
		return "✗ " + capitalize(err.Error()) + ". Nothing changed."
	}
	saved, err := p.store.SaveMenu(ctx, after)
	switch {
	case errors.Is(err, ErrConflict):
		return "✗ Somebody else changed this menu just now. Here it is as it stands; try again."
	case errors.Is(err, ErrNameTaken):
		return "✗ Another menu already has that name."
	case err != nil:
		return "✗ Could not save: " + err.Error()
	}
	p.reloadLogged(ctx, ix.GuildID)
	if err := p.redraw(ctx, saved); err != nil && rest.IsJSONErrorCode(err, rest.JSONErrorCodeInvalidFormBody) {
		before.Version = saved.Version
		if _, rerr := p.store.SaveMenu(ctx, before); rerr != nil {
			p.log.Error("rolemenus: undo refused edit", "menu", id, "err", rerr)
		}
		p.reloadLogged(ctx, ix.GuildID)
		return "✗ Discord refused the card (" + err.Error() + "), so nothing changed."
	} else if err != nil {
		// Anything but a refusal of the card itself (lost access to the
		// channel, an outage) keeps the edit: the next redraw catches up.
		p.auditConfig(ctx, ix, "rolemenus.configured", "menu="+quote(saved.Name)+" changed="+quote(what))
		return "✓ Saved, but the card could not be updated (" + err.Error() + "). Redraw it once that is fixed."
	}
	p.auditConfig(ctx, ix, "rolemenus.configured", "menu="+quote(saved.Name)+" changed="+quote(what))
	if !saved.Posted() {
		return "✓ Saved. Post the card when it's ready."
	}
	return "✓ Saved, and the card is updated."
}

// check is every limit on m, plus the one only the gateway knows: each
// role an option hands out must be one a member may pick.
func (p *Plugin) check(guildID string, m Menu) error {
	if err := validateName(m.Name); err != nil {
		return err
	}
	if err := m.validate(); err != nil {
		return err
	}
	if err := fits(m); err != nil {
		return err
	}
	for _, id := range m.allRoles() {
		if err := p.pickable(guildID, id); err != nil {
			return fmt.Errorf("%s can't be handed out: %v", core.MentionRole(id), err)
		}
	}
	return nil
}

func (p *Plugin) reloadLogged(ctx context.Context, guildID string) {
	if err := p.reload(ctx, guildID); err != nil {
		p.log.Error("rolemenus: reload", "guild", guildID, "err", err)
	}
}

func (p *Plugin) auditConfig(ctx context.Context, ix *core.Ix, action, fields string) {
	if err := p.audit.Record(ctx, ix.GuildID, ix.UserID, action, "", fields); err != nil {
		p.log.Error("rolemenus: audit", "guild", ix.GuildID, "err", err)
	}
}

func capitalize(s string) string {
	if s == "" {
		return s
	}
	return strings.ToUpper(s[:1]) + s[1:]
}

// postTo posts menu id's card in channelID, or moves it there: the new
// card first, then the old one deleted.
func (p *Plugin) postTo(ctx context.Context, ix *core.Ix, id int64, channelID string) string {
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if channelID == "" {
		return "✗ Pick a channel."
	}
	if err := p.check(ix.GuildID, m); err != nil {
		return "✗ " + capitalize(err.Error()) + "."
	}
	msgID, err := p.post(ctx, m, channelID)
	if err != nil {
		return "✗ Could not post in " + core.MentionChannel(channelID) + ": " + err.Error() + ". Check merlin can see the channel and send there."
	}
	// Remembered before the old card goes: a failed save takes the new
	// card back down and leaves the old one working.
	ops := p.ops(ix.GuildID)
	if err := p.store.SetPosted(ctx, ix.GuildID, id, channelID, msgID); err != nil {
		if derr := ops.DeleteMessage(core.ID(channelID), core.ID(msgID)); derr != nil {
			p.log.Info("rolemenus: take back unsaved card", "menu", id, "err", derr)
		}
		return "✗ Could not save where the card is (" + err.Error() + "), so nothing moved."
	}
	if m.Posted() {
		if err := ops.DeleteMessage(core.ID(m.ChannelID), core.ID(m.MessageID)); err != nil && !core.IsUnknownResource(err) {
			p.log.Info("rolemenus: delete moved card", "menu", id, "err", err)
		}
	}
	p.reloadLogged(ctx, ix.GuildID)
	p.auditConfig(ctx, ix, "rolemenus.posted", "menu="+quote(m.Name)+" channel="+core.MentionChannel(channelID))
	return "✓ Posted in " + core.MentionChannel(channelID) + "."
}

func (p *Plugin) refresh(ctx context.Context, ix *core.Ix, id int64) string {
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if err := p.redraw(ctx, m); err != nil {
		return "✗ Discord refused the card: " + err.Error()
	}
	if after, _ := p.stored(ctx, ix.GuildID, id); !after.Posted() {
		return "✗ The card was deleted in Discord. Post it again."
	}
	return "✓ Redrawn."
}

func (p *Plugin) deleteMenu(ctx context.Context, ix *core.Ix, id int64) string {
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if m.Posted() {
		if err := p.ops(ix.GuildID).DeleteMessage(core.ID(m.ChannelID), core.ID(m.MessageID)); err != nil && !core.IsUnknownResource(err) {
			p.log.Info("rolemenus: delete card", "menu", id, "err", err)
		}
	}
	if err := p.store.DeleteMenu(ctx, ix.GuildID, id); err != nil {
		return "✗ Could not delete: " + err.Error()
	}
	// Any menu that led here leads nowhere now.
	if menus, err := p.store.Menus(ctx, ix.GuildID); err == nil {
		for _, o := range menus {
			if o.Next == id {
				o.Next = 0
				if _, err := p.store.SaveMenu(ctx, o); err != nil {
					p.log.Error("rolemenus: unlink deleted menu", "menu", o.ID, "err", err)
				}
			}
		}
	}
	p.reloadLogged(ctx, ix.GuildID)
	p.auditConfig(ctx, ix, "rolemenus.deleted", "menu="+quote(m.Name))
	return "✓ Deleted " + m.Name + "."
}

// setBanner stores data (already cleaned) as menu id's banner, or clears
// it for nil, and redraws the card.
func (p *Plugin) setBanner(ctx context.Context, ix *core.Ix, id int64, data []byte, name string) string {
	m, err := p.stored(ctx, ix.GuildID, id)
	if err != nil {
		return "✗ " + err.Error()
	}
	if err := p.store.SetBanner(ctx, ix.GuildID, id, data, name); err != nil {
		return "✗ Could not save the banner: " + err.Error()
	}
	p.reloadLogged(ctx, ix.GuildID)
	if data == nil {
		m.BannerName = ""
	} else {
		m.BannerName = name
	}
	if err := p.redraw(ctx, m); err != nil {
		return "✗ Saved, but Discord refused the redrawn card: " + err.Error()
	}
	what := "set"
	if data == nil {
		what = "cleared"
	}
	p.auditConfig(ctx, ix, "rolemenus.configured", "menu="+quote(m.Name)+" changed="+quote("banner "+what))
	return "✓ Banner " + what + "."
}
