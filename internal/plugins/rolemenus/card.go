package rolemenus

import (
	"bytes"
	"context"
	"fmt"
	"strconv"
	"strings"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
)

// pickPrefix starts every control on a posted card. What follows is the
// menu ID and an option key (a button) or a select's index (a dropdown),
// never the message: an ephemeral copy of the card answers the same.
const pickPrefix = "rolemenus:pick:"

func pickID(menuID int64, rest string) string {
	return pickPrefix + strconv.FormatInt(menuID, 10) + ":" + rest
}

// parsePick reads a card control's CustomID back.
func parsePick(customID string) (int64, string, bool) {
	id, rest, ok := strings.Cut(strings.TrimPrefix(customID, pickPrefix), ":")
	if !ok || !strings.HasPrefix(customID, pickPrefix) {
		return 0, "", false
	}
	n, err := strconv.ParseInt(id, 10, 64)
	return n, rest, err == nil && n > 0
}

// bannerFile is the banner as an upload and the URL the card points at.
func bannerFile(name string, data []byte) (*discord.File, string) {
	if name == "" {
		name = "banner.png"
	}
	return discord.NewFile(name, "", bytes.NewReader(data)), "attachment://" + name
}

// card is m as the container members pick from. bannerURL is "" for no
// banner (and on an ephemeral copy, which leaves it out to stay light).
func card(m Menu, bannerURL string) discord.ContainerComponent {
	var parts []discord.ContainerSubComponent
	if bannerURL != "" {
		parts = append(parts, discord.MediaGalleryComponent{Items: []discord.MediaGalleryItem{{Media: discord.UnfurledMediaItem{URL: bannerURL}}}})
	}
	head := "## " + m.Title
	if m.Body != "" {
		head += "\n" + m.Body
	}
	parts = append(parts, discord.TextDisplayComponent{Content: head})

	switch m.Style {
	case StyleReactions:
		var lines []string
		for _, o := range m.Options {
			line := o.Emoji + " **" + o.Label + "**"
			if o.Description != "" {
				line += ": " + o.Description
			}
			lines = append(lines, line)
		}
		if len(lines) > 0 {
			parts = append(parts, discord.TextDisplayComponent{Content: strings.Join(lines, "\n")})
		}
	case StyleDropdown:
		for i := 0; i*selectSize < len(m.Options); i++ {
			chunk := m.Options[i*selectSize : min(len(m.Options), (i+1)*selectSize)]
			opts := make([]discord.StringSelectMenuOption, len(chunk))
			for n, o := range chunk {
				opts[n] = discord.StringSelectMenuOption{Label: o.Label, Value: o.Key, Description: o.Description, Emoji: emojiOf(o)}
			}
			sel := discord.StringSelectMenuComponent{CustomID: pickID(m.ID, "s"+strconv.Itoa(i)), Placeholder: placeholder(m, i), Options: opts}
			if m.Mode != ModeOne {
				one, most := 1, len(opts)
				if m.MaxPicks > 0 {
					most = min(most, m.MaxPicks)
				}
				sel.MinValues, sel.MaxValues = &one, most
			}
			parts = append(parts, discord.ActionRowComponent{Components: []discord.ActionRowSubComponent{sel}})
		}
		if m.Mode != ModeAddOnly && len(m.Options) > 0 {
			parts = append(parts, discord.ActionRowComponent{Components: []discord.ActionRowSubComponent{
				discord.ButtonComponent{Label: clearLabel(m), Style: discord.ButtonStyleSecondary, CustomID: pickID(m.ID, clearKey)},
			}})
		}
	default:
		for i := 0; i*5 < len(m.Options); i++ {
			var row []discord.ActionRowSubComponent
			for _, o := range m.Options[i*5 : min(len(m.Options), (i+1)*5)] {
				row = append(row, discord.ButtonComponent{Label: o.Label, Style: discord.ButtonStyleSecondary, CustomID: pickID(m.ID, o.Key), Emoji: emojiOf(o)})
			}
			parts = append(parts, discord.ActionRowComponent{Components: row})
		}
	}
	if hint := hint(m); hint != "" {
		parts = append(parts, discord.TextDisplayComponent{Content: "-# " + hint})
	}
	return discord.ContainerComponent{AccentColor: m.Color, Components: parts}
}

// clearKey is the dropdown card's "remove mine" button: never an option
// key ("o"+n) nor a select's ("s"+n).
const clearKey = "x"

func clearLabel(m Menu) string {
	if m.Mode == ModeOne {
		return "Leave"
	}
	return "Remove mine"
}

func emojiOf(o Option) *discord.ComponentEmoji {
	if o.Emoji == "" {
		return nil
	}
	e, err := parseEmoji(o.Emoji)
	if err != nil {
		return nil
	}
	return &e
}

func placeholder(m Menu, i int) string {
	n := (len(m.Options) + selectSize - 1) / selectSize
	label := "Pick a role"
	if m.Mode == ModeOne {
		label = "Pick one"
	}
	if n > 1 {
		first, last := m.Options[i*selectSize].Label, m.Options[min(len(m.Options), (i+1)*selectSize)-1].Label
		label += fmt.Sprintf(" (%s to %s)", clip(first, 30), clip(last, 30))
	}
	return clip(label, 150)
}

// hint is the card's closing line: how this menu behaves, so nobody has to
// find out by clicking. Code-authored like a panel's footer, since it
// describes the controls rather than speaking.
func hint(m Menu) string {
	var parts []string
	switch m.Mode {
	case ModeOne:
		s := "You can hold one of these; picking another swaps it."
		if cd := m.Cooldown(); cd > 0 {
			s += " After a pick, switching waits " + core.FormatDuration(cd) + "."
		}
		parts = append(parts, s)
	case ModeAddOnly:
		parts = append(parts, "Roles picked here are yours to keep.")
	default:
		switch m.Style {
		case StyleReactions:
			parts = append(parts, "React to get a role; remove your reaction to give it back.")
		case StyleDropdown:
			parts = append(parts, "Pick again to take a role back off, or remove them all below.")
		default:
			parts = append(parts, "Pick again to take a role back off.")
		}
		if m.MaxPicks > 0 {
			parts = append(parts, fmt.Sprintf("Up to %d at a time.", m.MaxPicks))
		}
	}
	if len(m.Requires) > 0 {
		parts = append(parts, "Needs "+mentionsOr(m.Requires)+".")
	}
	return strings.Join(parts, " ")
}

func clip(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}

// countComponents is how many components Discord counts in c, nested ones
// included, against its 40 per message.
func countComponents(c discord.ContainerComponent) int {
	n := 1
	for _, sub := range c.Components {
		n++
		if row, ok := sub.(discord.ActionRowComponent); ok {
			n += len(row.Components)
		}
	}
	return n
}

// maxComponents is Discord's cap on a Components V2 message.
const maxComponents = 40

// fits is whether m's card is one Discord will take.
func fits(m Menu) error {
	c := card(m, "attachment://banner.png")
	if n := countComponents(c); n > maxComponents {
		return fmt.Errorf("the card would have %d parts; Discord allows %d. Use a dropdown for this many options", n, maxComponents)
	}
	text := 0
	for _, sub := range c.Components {
		if t, ok := sub.(discord.TextDisplayComponent); ok {
			text += len([]rune(t.Content))
		}
	}
	if text > 4000 {
		return fmt.Errorf("the card's text is %d characters; Discord allows 4000", text)
	}
	return nil
}

// post sends m's card to channelID and seeds a reaction menu's emoji.
func (p *Plugin) post(ctx context.Context, m Menu, channelID string) (string, error) {
	msg := discord.MessageCreate{Flags: discord.MessageFlagIsComponentsV2}
	c, files, err := p.render(ctx, m)
	if err != nil {
		return "", err
	}
	msg.Components, msg.Files = []discord.LayoutComponent{c}, files
	ops := p.ops(m.GuildID)
	sent, err := ops.CreateMessage(core.ID(channelID), msg)
	if err != nil {
		return "", err
	}
	if m.Style == StyleReactions {
		p.seedReactions(m, channelID, sent.ID.String())
	}
	return sent.ID.String(), nil
}

// render is m's card with its banner, read from the store.
func (p *Plugin) render(ctx context.Context, m Menu) (discord.ContainerComponent, []*discord.File, error) {
	if m.BannerName == "" {
		return card(m, ""), nil, nil
	}
	data, name, err := p.store.Banner(ctx, m.GuildID, m.ID)
	if err != nil {
		return discord.ContainerComponent{}, nil, err
	}
	if data == nil {
		return card(m, ""), nil, nil
	}
	f, url := bannerFile(name, data)
	return card(m, url), []*discord.File{f}, nil
}

// redraw edits m's posted card to match m. A card deleted in Discord is
// forgotten, not an error: the menu simply has no card any more.
func (p *Plugin) redraw(ctx context.Context, m Menu) error {
	if !m.Posted() {
		return nil
	}
	c, files, err := p.render(ctx, m)
	if err != nil {
		return err
	}
	comps := []discord.LayoutComponent{c}
	flags := discord.MessageFlagIsComponentsV2
	// An empty attachment list replaces the banner rather than piling a
	// new copy beside the old on every edit.
	_, err = p.ops(m.GuildID).UpdateMessage(core.ID(m.ChannelID), core.ID(m.MessageID), discord.MessageUpdate{
		Components: &comps, Files: files, Attachments: &[]discord.AttachmentUpdate{}, Flags: &flags,
	})
	if core.IsUnknownResource(err) {
		p.forgetCard(ctx, m)
		return nil
	}
	if err != nil {
		return err
	}
	if m.Style == StyleReactions {
		p.seedReactions(m, m.ChannelID, m.MessageID)
	}
	return nil
}

// seedReactions adds a reaction menu's emoji to its card, best effort: a
// member can still add the reaction themselves. One emoji Discord refuses
// does not stop the rest. A card whose emoji were all seeded already is
// left alone, so redraws for text edits cost no reactions; after a restart
// the first redraw seeds again (Discord ignores repeats).
func (p *Plugin) seedReactions(m Menu, channelID, messageID string) {
	keys := []string{messageID}
	for _, o := range m.Options {
		keys = append(keys, reactionKey(o.Emoji))
	}
	sig := strings.Join(keys, "|")
	p.mu.Lock()
	done := p.seeded[m.ID] == sig
	p.mu.Unlock()
	if done {
		return
	}
	ops := p.ops(m.GuildID)
	failed := false
	for _, o := range m.Options {
		if err := ops.AddReaction(core.ID(channelID), core.ID(messageID), reactionKey(o.Emoji)); err != nil {
			p.log.Info("rolemenus: seed reaction", "menu", m.ID, "emoji", o.Emoji, "err", err)
			failed = true
		}
	}
	if !failed {
		p.mu.Lock()
		p.seeded[m.ID] = sig
		p.mu.Unlock()
	}
}

// forgetCard records that m's card is gone.
func (p *Plugin) forgetCard(ctx context.Context, m Menu) {
	if err := p.store.SetPosted(ctx, m.GuildID, m.ID, "", ""); err != nil {
		p.log.Error("rolemenus: forget card", "menu", m.ID, "err", err)
	}
	if err := p.reload(ctx, m.GuildID); err != nil {
		p.log.Error("rolemenus: reload", "guild", m.GuildID, "err", err)
	}
}
