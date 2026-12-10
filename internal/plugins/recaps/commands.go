package recaps

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/ui"
	"github.com/6586x57890143/merlin/internal/voice"
)

const (
	panelSet  = "recaps:panel:set:"
	formFocus = "recaps:form:focus"
	// focusMax is the admins' steer, short because it rides on every call.
	focusMax = 300
	// maxDaily is the most paid recaps a guild gets a day.
	maxDaily = 24
	// clearPronouns is the choice that forgets a member's pronouns.
	clearPronouns = "clear"
)

var (
	// showSpec is public, with an action so a guild can raise it to mods.
	showSpec      = core.PermSpec{Tier: core.TierPublic, Action: "recaps.show"}
	viewSpec      = core.PermSpec{Tier: core.TierMod, Action: "recaps.read"}
	configureSpec = core.PermSpec{Tier: core.TierAdmin, Action: "recaps.configure"}
)

// freshChoices are what the panel offers for how long a recap is shown
// again before a new one is written, in minutes.
var freshChoices = []int{15, 30, 60, 180, 360, 720, 1440}

func (p *Plugin) registerCommands() {
	p.commands.RegisterCommand(p.Name(), discord.SlashCommandCreate{
		Name:        "recap",
		Description: "What happened in this server over the last day",
		Options: []discord.ApplicationCommandOption{
			discord.ApplicationCommandOptionSubCommand{
				Name:        "show",
				Description: "Post a recap of the last 12 to 24 hours here",
			},
			discord.ApplicationCommandOptionSubCommand{
				Name:        "settings",
				Description: "On or off, channels left out, focus and what recaps have cost",
			},
			discord.ApplicationCommandOptionSubCommand{
				Name:        "opt-out",
				Description: "Leave your messages out of recaps",
				Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionBool{
					Name: "enabled", Description: "True to be left out, false to be read again", Required: true,
				}},
			},
			discord.ApplicationCommandOptionSubCommand{
				Name:        "pronouns",
				Description: "Say how recaps should refer to you",
				Options: []discord.ApplicationCommandOption{discord.ApplicationCommandOptionString{
					Name: "use", Description: "What recaps in this server call you", Required: true,
					Choices: []discord.ApplicationCommandOptionChoiceString{
						{Name: "he/him", Value: setHe}, {Name: "she/her", Value: setShe}, {Name: "they/them", Value: setThey},
						{Name: "just my name", Value: nameOnly}, {Name: "clear what I set", Value: clearPronouns},
					},
				}},
			},
		},
	})
	p.commands.HandleIx("recap", "show", showSpec, p.handleShow)
	p.commands.HandleIx("recap", "settings", viewSpec, p.handleSettings)
	// Public: it only ever takes the caller's own words out.
	p.commands.HandleIx("recap", "opt-out", core.PermSpec{Tier: core.TierPublic}, p.handleOptOut)
	p.commands.HandleIx("recap", "pronouns", core.PermSpec{Tier: core.TierPublic}, p.handlePronouns)
	p.commands.HandleComponentIx(p.Name(), panelSet, configureSpec, p.handlePanelSet)
	p.commands.HandleModalIx(p.Name(), formFocus, configureSpec, p.handleFocusForm)
	p.commands.HandleComponentIx(p.Name(), "recaps:vote:", voteSpec, p.handleVote)
}

// handleShow posts a recap, or shows the last one where it is still fresh.
func (p *Plugin) handleShow(ctx context.Context, ix *core.Ix) {
	cfg, err := p.store.Config(ctx, ix.GuildID)
	if err != nil {
		ix.RespondErr("could not read the settings", err)
		return
	}
	if !cfg.Enabled {
		ix.RespondWarn("recaps are off here", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapOff, nil))
		return
	}
	if !p.scanning {
		ix.RespondWarn("recaps can't read", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapCantRead, nil))
		return
	}
	if last, ok, err := p.store.Latest(ctx, ix.GuildID, ix.ChannelID); err != nil {
		ix.RespondErr("could not look up the last recap", err)
		return
	} else if ok && p.now().Sub(last.CreatedAt) < time.Duration(cfg.FreshMinutes)*time.Minute {
		ix.RespondInfo("recap", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapFresh, nil)+
			fmt.Sprintf("\n\n[the last recap](%s), <t:%d:R>", core.MessageLink(ix.GuildID, last.ChannelID, last.MessageID), last.CreatedAt.Unix()))
		return
	}
	fresh := time.Duration(cfg.FreshMinutes) * time.Minute
	if p.limited(ctx, ix, fresh) {
		ix.RespondInfo("recap", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapLimit, nil))
		return
	}
	// No paging through the day for a call that can't be paid for.
	if spent, limit, ok := p.engine.Budget(ctx, ix.GuildID); !ok || spent >= limit*reserve {
		ix.RespondWarn("no recap", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapUnavailable, nil))
		return
	}
	if key := p.claim(ix.GuildID); key != "" {
		ix.RespondInfo("recap", p.speaker.Line(ctx, ix.GuildID, key, nil))
		return
	}
	if err := ix.DeferPublic(); err != nil {
		p.release(ix.GuildID)
		p.log.Error("recaps: defer", "err", err)
		return
	}
	// The router got there first, privately: a recap for everyone must not
	// be the asker's alone, so none is written.
	if ix.AutoDeferred() {
		p.release(ix.GuildID)
		_ = ix.FollowUpEmbed(core.Embed(core.ColorWarning, "no recap", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapFailed, nil)))
		return
	}
	go p.post(ix, cfg)
}

// handleOptOut sets the caller's own choice and nobody else's.
func (p *Plugin) handleOptOut(ctx context.Context, ix *core.Ix) {
	on := ix.Args()["enabled"].Bool()
	if err := p.store.SetOptOut(ctx, ix.GuildID, ix.UserID, on); err != nil {
		ix.RespondErr("could not save that", err)
		return
	}
	p.record(ctx, ix.GuildID, ix.UserID, "recaps.optout_changed", "", fmt.Sprintf("user=%s read=%s", core.MentionUser(ix.UserID), onOff(!on)))
	if on {
		ix.RespondOK("left out", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapOptedOut, nil))
		return
	}
	ix.RespondOK("back in", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapOptedIn, nil))
}

// handlePronouns sets how recaps refer to the caller, and nobody else. It is
// not audited, on purpose: the log is read by staff and can't forget, and
// even that somebody changed theirs can out them.
func (p *Plugin) handlePronouns(ctx context.Context, ix *core.Ix) {
	set := ix.Args()["use"].String()
	if set != clearPronouns && !slices.Contains(pronounSets, set) {
		ix.RespondWarn("not saved", "that isn't one of the choices")
		return
	}
	stored := set
	if set == clearPronouns {
		stored = ""
	}
	if err := p.store.SetPronouns(ctx, ix.GuildID, ix.UserID, stored); err != nil {
		ix.RespondErr("could not save that", err)
		return
	}
	// What happens to it is fact, not voice.
	if stored == "" {
		ix.RespondOK("cleared", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapPronounsCleared, nil)+
			"\n-# recaps use your name or they, unless your display name itself says otherwise, like (she/her)")
		return
	}
	ix.RespondOK("saved", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapPronounsSet, nil)+
		"\n-# "+set+", in this server's recaps, where everyone who reads them sees it. the ai model that writes them is told too")
}

func (p *Plugin) handleSettings(ctx context.Context, ix *core.Ix) {
	if err := ix.RespondPanel(p.panel(ctx, ix, "")); err != nil {
		p.log.Error("recaps: panel response failed", "err", err)
	}
}

func (p *Plugin) redraw(ctx context.Context, ix *core.Ix, note string) {
	if err := ix.UpdatePanel(p.panel(ctx, ix, note)); err != nil {
		p.log.Error("recaps: panel update failed", "err", err)
	}
}

func (p *Plugin) panel(ctx context.Context, ix *core.Ix, note string) core.Panel {
	canSet := p.commands.Perms().Allows(ix, configureSpec)
	pn := core.Panel{Color: core.ColorInfo, Title: "Recaps", Plugin: p.Name(), Note: note,
		Line:   "What happened here over the last 12 to 24 hours, on request",
		Footer: "Runs on AI moderation's key and budget (/aimod settings). Nothing members write is kept: only counts, votes, cost, and the choices they make for themselves."}
	cfg, err := p.store.Config(ctx, ix.GuildID)
	if err != nil {
		pn.Color = core.ColorError
		pn.Parts = []discord.ContainerSubComponent{ui.Text("✗ The settings could not be read: " + err.Error())}
		return pn
	}
	toggle, state := ui.Button("Turn on", panelSet+"on", discord.ButtonStyleSuccess, !canSet), "off"
	if cfg.Enabled {
		toggle, state = ui.Button("Turn off", panelSet+"off", discord.ButtonStyleDanger, !canSet), "**on**"
	}
	rows, warn := p.costRows(ctx, ix.GuildID)
	if cfg.Enabled && warn {
		pn.Color = core.ColorWarning
	}
	focus := "nothing said: substance over small talk, whatever it is about."
	if cfg.Focus != "" {
		focus = cfg.Focus
	}
	pn.Parts = []discord.ContainerSubComponent{
		ui.Text(core.Readout(rows)),
		ui.Switch("Recaps are "+state+"\n-# Anyone can post one with `/recap show`, in any channel. It reads only what everyone who can see that channel can read.", toggle),
		ui.Text("**Left out**: these channels, their threads and the channels in these categories are never read."),
		ui.Row(exemptPicker(cfg.ExemptChannelIDs, !canSet)),
		ui.Text("**Fresh for**: asking again sooner shows the last recap, at no cost."),
		ui.Row(freshPicker(cfg.FreshMinutes, !canSet)),
		ui.Switch("**Focus**\n-# "+focus, ui.Button("Edit", panelSet+"focus", discord.ButtonStyleSecondary, !canSet)),
		ui.Switch("**Learned from members**\n"+notesText(cfg),
			ui.Button("Reset", panelSet+"reset", discord.ButtonStyleDanger, !canSet || (cfg.Notes == "" && cfg.Candidate == ""))),
	}
	return pn
}

// costRows is the readout: the last recap and what recaps have cost. warn
// is anything an admin should look at.
func (p *Plugin) costRows(ctx context.Context, guildID string) ([][2]string, bool) {
	var rows [][2]string
	warn := false
	if last, ok, err := p.store.Latest(ctx, guildID, ""); err != nil {
		rows, warn = append(rows, [2]string{"last recap", "unreadable"}), true
	} else if ok {
		rows = append(rows, [2]string{"last recap", fmt.Sprintf("%s, %s, %s", windowName(time.Duration(last.WindowHours)*time.Hour), last.Tier, dollars(last.Cost))},
			[2]string{"posted", fmt.Sprintf("<t:%d:R>", last.CreatedAt.Unix())})
	} else {
		rows = append(rows, [2]string{"last recap", "none yet"})
	}
	now := p.now()
	for _, s := range []struct {
		label string
		since time.Time
	}{{"today", now.Truncate(24 * time.Hour)}, {"30 days", now.Add(-30 * 24 * time.Hour)}} {
		sp, err := p.store.SpentSince(ctx, guildID, s.since)
		if err != nil {
			rows, warn = append(rows, [2]string{s.label, "unreadable"}), true
			continue
		}
		rows = append(rows, [2]string{s.label, fmt.Sprintf("%s · %d posted · %d calls", dollars(sp.Cost-sp.Learning), sp.Recaps, sp.Calls)})
		if sp.Learning > 0 {
			rows = append(rows, [2]string{s.label + " learning", dollars(sp.Learning)})
		}
		if s.label == "30 days" && sp.Calls > 0 {
			rows = append(rows, [2]string{"per call", dollars((sp.Cost - sp.Learning) / float64(sp.Calls))})
		}
	}
	if w, err := p.store.WrongSince(ctx, guildID, now.Add(-30*24*time.Hour)); err != nil {
		rows, warn = append(rows, [2]string{"marked wrong", "unreadable"}), true
	} else if w.Posted > 0 {
		rows = append(rows, [2]string{"marked wrong", fmt.Sprintf("%d of %d highlights", w.Marked, w.Posted)})
		var links []string
		for _, r := range w.Worst {
			links = append(links, fmt.Sprintf("[%d](%s)", r.Marks, core.MessageLink(guildID, r.ChannelID, r.MessageID)))
		}
		if len(links) > 0 {
			rows = append(rows, [2]string{"most marks", strings.Join(links, " · ")})
		}
	}
	spent, limit, ok := p.engine.Budget(ctx, guildID)
	if !ok {
		rows, warn = append(rows, [2]string{"all ai today", "no key on /aimod settings"}), true
	} else {
		rows = append(rows, [2]string{"all ai today", fmt.Sprintf("$%.2f of $%.2f", spent, limit)},
			[2]string{"pauses at", fmt.Sprintf("$%.2f all ai", limit*reserve)})
	}
	if !p.scanning {
		rows, warn = append(rows, [2]string{"reading", "no: message content intent is off"}), true
	}
	return rows, warn
}

func freshPicker(current int, disabled bool) discord.StringSelectMenuComponent {
	var opts []discord.StringSelectMenuOption
	for _, m := range freshChoices {
		opts = append(opts, discord.StringSelectMenuOption{Label: freshName(m), Value: strconv.Itoa(m), Default: m == current})
	}
	if !slices.Contains(freshChoices, current) {
		opts = append(opts, discord.StringSelectMenuOption{Label: freshName(current), Value: strconv.Itoa(current), Default: true})
	}
	return ui.StringSelect(panelSet+"fresh", "Fresh for", opts, false, disabled)
}

func freshName(minutes int) string {
	if minutes < 60 {
		return fmt.Sprintf("%d minutes", minutes)
	}
	if minutes == 60 {
		return "1 hour"
	}
	return fmt.Sprintf("%d hours", minutes/60)
}

func (p *Plugin) handlePanelSet(ctx context.Context, ix *core.Ix, customID string) {
	var note string
	switch verb := strings.TrimPrefix(customID, panelSet); verb {
	case "on", "off":
		note = p.setEnabled(ctx, ix, verb == "on")
	case "exempt":
		note = p.setExempt(ctx, ix)
	case "fresh":
		note = p.setFresh(ctx, ix, ix.FirstValue())
	case "reset":
		note = p.resetNotes(ctx, ix)
	case "focus":
		cfg, err := p.store.Config(ctx, ix.GuildID)
		if err != nil {
			note = fmt.Sprintf("✗ The settings could not be read: %v", err)
			break
		}
		if err := ix.OpenModal(formFocus, "What this server cares about",
			ui.Field("focus", "Focus (empty for none)", cfg.Focus, "game patches, art drops, the weekly event", true, false)); err != nil {
			p.log.Error("recaps: open focus form", "err", err)
		}
		return
	default:
		note = "✗ That control is out of date; run `/recap settings` again."
	}
	p.redraw(ctx, ix, note)
}

func (p *Plugin) setEnabled(ctx context.Context, ix *core.Ix, on bool) string {
	if err := p.store.SetEnabled(ctx, ix.GuildID, on); err != nil {
		return fmt.Sprintf("✗ Not saved: %v", err)
	}
	p.record(ctx, ix.GuildID, ix.UserID, "recaps.enabled_set", onOff(!on), onOff(on))
	// What merlin asks servers for follows this (Perms).
	if p.bus != nil {
		p.bus.Publish(ctx, core.Event{Type: core.EventConfigChanged, GuildID: ix.GuildID})
	}
	if !on {
		return "✓ Recaps off. Ones already posted stay."
	}
	return "✓ Recaps on. Anyone can post one with `/recap show`."
}

// setExempt is the channel picker; each one added or removed is its own
// change and audit line.
func (p *Plugin) setExempt(ctx context.Context, ix *core.Ix) string {
	added, removed := ix.SelectDiff(panelSet + "exempt")
	for _, c := range []struct {
		ids []string
		on  bool
		act string
	}{{added, true, "recaps.channel_exempted"}, {removed, false, "recaps.channel_included"}} {
		for _, id := range c.ids {
			if err := p.store.SetExempt(ctx, ix.GuildID, id, c.on); err != nil {
				return fmt.Sprintf("✗ Not saved: %v", err)
			}
			p.record(ctx, ix.GuildID, ix.UserID, c.act, "", core.MentionChannel(id))
		}
	}
	if len(added)+len(removed) == 0 {
		return ""
	}
	return "✓ Channels updated."
}

func (p *Plugin) setFresh(ctx context.Context, ix *core.Ix, value string) string {
	m, err := strconv.Atoi(value)
	if err != nil || !slices.Contains(freshChoices, m) {
		return "✗ That isn't one of the choices."
	}
	cfg, err := p.store.Config(ctx, ix.GuildID)
	if err != nil {
		return fmt.Sprintf("✗ The settings could not be read: %v", err)
	}
	if err := p.store.SetFresh(ctx, ix.GuildID, m); err != nil {
		return fmt.Sprintf("✗ Not saved: %v", err)
	}
	p.record(ctx, ix.GuildID, ix.UserID, "recaps.fresh_set", freshName(cfg.FreshMinutes), freshName(m))
	return "✓ A recap is shown again for " + freshName(m) + "."
}

func (p *Plugin) handleFocusForm(ctx context.Context, ix *core.Ix, _ string) {
	focus := strings.Join(strings.Fields(ix.ModalValues()["focus"]), " ")
	if r := []rune(focus); len(r) > focusMax {
		p.redraw(ctx, ix, fmt.Sprintf("✗ Not saved: keep it under %d characters.", focusMax))
		return
	}
	cfg, err := p.store.Config(ctx, ix.GuildID)
	if err != nil {
		p.redraw(ctx, ix, fmt.Sprintf("✗ The settings could not be read: %v", err))
		return
	}
	if err := p.store.SetFocus(ctx, ix.GuildID, focus); err != nil {
		p.redraw(ctx, ix, fmt.Sprintf("✗ Not saved: %v", err))
		return
	}
	p.record(ctx, ix.GuildID, ix.UserID, "recaps.focus_set", fmt.Sprintf("%q", cfg.Focus), fmt.Sprintf("%q", focus))
	note := "✓ Focus saved."
	if focus == "" {
		note = "✓ Focus cleared."
	}
	p.redraw(ctx, ix, note)
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// exemptPicker offers only what can hold messages, or a category of them.
func exemptPicker(ids []string, disabled bool) discord.ChannelSelectMenuComponent {
	s := ui.ChannelSelectMany(panelSet+"exempt", "Channels left out", ids, ui.MaxSelectValues, disabled)
	s.ChannelTypes = []discord.ChannelType{discord.ChannelTypeGuildText, discord.ChannelTypeGuildNews,
		discord.ChannelTypeGuildForum, discord.ChannelTypeGuildMedia, discord.ChannelTypeGuildCategory}
	return s
}

// limited is whether a new recap would cost more than a public command
// should let one member spend: one each per fresh window, and maxDaily a
// guild a day. Fresh copies are per channel, so without this anyone could
// buy the same day again in every channel in turn.
func (p *Plugin) limited(ctx context.Context, ix *core.Ix, fresh time.Duration) bool {
	p.mu.Lock()
	last, ok := p.askers[ix.GuildID+":"+ix.UserID]
	p.mu.Unlock()
	if ok && p.now().Sub(last) < fresh {
		return true
	}
	sp, err := p.store.SpentSince(ctx, ix.GuildID, p.now().Truncate(24*time.Hour))
	// Unreadable spend fails closed, as aimod's budget does.
	return err != nil || sp.Calls >= maxDaily
}

// asked notes that userID has started a recap.
func (p *Plugin) asked(guildID, userID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	now := p.now()
	for k, at := range p.askers {
		if now.Sub(at) > 24*time.Hour {
			delete(p.askers, k)
		}
	}
	p.askers[guildID+":"+userID] = now
}

// notesText is what feedback has taught, and what waits to compete.
func notesText(cfg Config) string {
	s := "-# Nothing yet: members' useful and noise marks on recaps rewrite these, and a rewrite is kept only if it wins a blind comparison."
	if cfg.Notes != "" {
		s = cfg.Notes
		if !cfg.RevisedAt.IsZero() {
			s += fmt.Sprintf("\n-# since <t:%d:R>", cfg.RevisedAt.Unix())
		}
	}
	if cfg.Candidate != "" {
		s += "\n-# A rewrite waits to compete on the next recap."
	}
	return s
}

func (p *Plugin) resetNotes(ctx context.Context, ix *core.Ix) string {
	cfg, err := p.store.Config(ctx, ix.GuildID)
	if err != nil {
		return fmt.Sprintf("✗ The settings could not be read: %v", err)
	}
	if err := p.store.ResetNotes(ctx, ix.GuildID, p.now()); err != nil {
		return fmt.Sprintf("✗ Not saved: %v", err)
	}
	p.record(ctx, ix.GuildID, ix.UserID, "recaps.notes_reset", fmt.Sprintf("%q", cfg.Notes), "")
	return "✓ Notes cleared. Only feedback from now on teaches the next ones."
}
