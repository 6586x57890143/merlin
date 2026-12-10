package recaps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/ui"
	"github.com/6586x57890143/merlin/internal/voice"
)

// The prompt improves itself: members' feedback proposes, a blind
// tournament decides.
//
// Every recap carries "useful" and "not useful" and a pick of the
// highlights that were noise. Once enough has been said, one call rewrites
// the guild's notes (what makes a good recap here) from the current notes
// and what was liked and what was noise: the titles of past recaps posted
// where ordinary members read (openChannels), read back from Discord where
// they already stand. A recap in a staff room or the jail is taken for its
// own readers and never shapes the guild's notes. Nothing members wrote
// reaches the reviser, and nothing is stored but the notes.
// The rewrite is a candidate. On the next recap asked for, the same
// window, already in memory, is written twice, with the current notes and
// with the candidate, and a judge who knows neither picks the better
// without knowing which is which. The winner is posted; the candidate is
// kept only if it won.

const (
	// proposeAfter is how much has to be said, votes and noise marks
	// together, before the notes are rewritten, and proposeEvery the least
	// time between rewrites.
	proposeAfter = 5
	// minVoters is how many members, across those recaps, must have said
	// something.
	minVoters    = 3
	proposeEvery = 24 * time.Hour
	// playEvery is the least time between tournaments: one costs two calls
	// more than a recap.
	playEvery = 24 * time.Hour
	// lookBack is how far feedback is read back, and lookRecaps how many
	// recaps of it.
	lookBack   = 14 * 24 * time.Hour
	lookRecaps = 10
	// learnReserve keeps learning to the first half of aimod's day: it is
	// worth less than a recap, which is worth less than moderation.
	learnReserve = 0.5
	notesMax     = 900
	noteMax      = 140
	notesLines   = 6
	learnTokens  = 4000

	voteUp   = "recaps:vote:up"
	voteDown = "recaps:vote:down"
	voteMark = "recaps:vote:noise"
	// voteWrong says a highlight got something wrong, which is not that it
	// was unwanted: it never reaches the notes.
	voteWrong = "recaps:vote:wrong"
)

// voteSpec is anyone's: a recap is for everyone.
var voteSpec = core.PermSpec{Tier: core.TierPublic, Action: "recaps.vote"}

// feedback is the controls a posted recap carries.
func feedback(o outcome) []discord.LayoutComponent {
	if len(o.recap.highlights) == 0 {
		return []discord.LayoutComponent{}
	}
	rows := []discord.LayoutComponent{ui.Row(
		ui.Button("Useful", voteUp, discord.ButtonStyleSecondary, false),
		ui.Button("Not useful", voteDown, discord.ButtonStyleSecondary, false),
	)}
	var opts []discord.StringSelectMenuOption
	for i, h := range o.recap.highlights {
		opts = append(opts, discord.StringSelectMenuOption{Label: clipRunes(plain(h.title), 100), Value: strconv.Itoa(i)})
	}
	for _, c := range [][2]string{{voteMark, "Mark what was noise"}, {voteWrong, "Mark what was wrong"}} {
		s := ui.StringSelect(c[0], c[1], opts, true, false)
		s.MinValues = new(int)
		rows = append(rows, ui.Row(s))
	}
	return rows
}

// plain is a title as a select option shows it: markdown escapes and
// mentions mean nothing there.
func plain(s string) string {
	s = strings.NewReplacer(`\*`, "*", `\_`, "_", `\~`, "~", "\\`", "`", `\|`, "|", `\\`, `\`).Replace(s)
	return strings.TrimSpace(spaceRe.ReplaceAllString(userMention.ReplaceAllString(s, "someone"), " "))
}

func clipRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n-3]) + "..."
	}
	return s
}

// handleVote is a click on a recap's controls.
func (p *Plugin) handleVote(ctx context.Context, ix *core.Ix, customID string) {
	c, ok := ix.I.(discord.ComponentInteraction)
	if !ok {
		return
	}
	msgID := c.Message.ID.String()
	run, ok, err := p.store.Posted(ctx, ix.GuildID, msgID)
	if err != nil {
		ix.RespondErr("could not look that recap up", err)
		return
	}
	// Switched off, recaps take no feedback either: nothing said meanwhile
	// should rewrite the notes when they come back.
	if cfg, cerr := p.store.Config(ctx, ix.GuildID); !ok || cerr != nil || !cfg.Enabled {
		ix.RespondInfo("recap", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapNotVotable, nil))
		return
	}
	var useful *bool
	var noise []int
	switch customID {
	case voteUp, voteDown:
		v := customID == voteUp
		useful = &v
	case voteMark:
		noise = picked(ix.Values(), run.Highlights)
	case voteWrong:
		wrong := picked(ix.Values(), run.Highlights)
		if err := p.store.MarkWrong(ctx, ix.GuildID, msgID, ix.UserID, wrong, p.now()); err != nil {
			ix.RespondErr("could not save that", err)
			return
		}
		ix.RespondInfo("thanks", p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapWrong, nil)+"\n-# "+markedLine("wrong", wrong))
		return
	}
	marked, err := p.store.Vote(ctx, ix.GuildID, msgID, ix.UserID, useful, noise, p.now())
	if err != nil {
		ix.RespondErr("could not save that", err)
		return
	}
	msg := p.speaker.Line(ctx, ix.GuildID, voice.KeyRecapThanks, nil)
	// A pick replaces the last, so say what stands.
	if noise != nil {
		msg += "\n-# " + markedLine("noise", marked)
	}
	ix.RespondInfo("thanks", msg)
	p.learn(ix.GuildID)
}

// picked is the highlights a pick names, of n, never nil.
func picked(values []string, n int) []int {
	out := []int{}
	for _, s := range values {
		if i, err := strconv.Atoi(s); err == nil && i >= 0 && i < n && !slices.Contains(out, i) {
			out = append(out, i)
		}
	}
	return out
}

// learn proposes new notes on its own time, where enough has been said.
func (p *Plugin) learn(guildID string) {
	p.mu.Lock()
	if p.closing || p.learning[guildID] {
		p.mu.Unlock()
		return
	}
	p.learning[guildID] = true
	p.wg.Add(1)
	p.mu.Unlock()
	go func() {
		defer func() {
			p.mu.Lock()
			delete(p.learning, guildID)
			p.mu.Unlock()
			p.wg.Done()
			if r := recover(); r != nil {
				p.log.Error("recaps: panic while learning", "guild", guildID, "value", r)
			}
		}()
		ctx, cancel := context.WithTimeout(context.Background(), writeTimeout)
		defer cancel()
		// Not yet is most clicks' answer, and not worth a line.
		if err := p.propose(ctx, guildID); err != nil && !errors.Is(err, errNotYet) {
			p.log.Info("recaps: notes not proposed", "guild", guildID, "err", err)
		}
	}()
}

// errNotYet is not enough said yet, or too soon since the last rewrite.
var errNotYet = errors.New("recaps: not enough feedback yet")

// propose rewrites the notes from feedback, as a candidate.
func (p *Plugin) propose(ctx context.Context, guildID string) error {
	cfg, err := p.store.Config(ctx, guildID)
	if err != nil {
		return err
	}
	now := p.now().Truncate(time.Microsecond)
	if !cfg.Enabled || cfg.Candidate != "" || (!cfg.ProposedAt.IsZero() && now.Sub(cfg.ProposedAt) < proposeEvery) {
		return errNotYet
	}
	// Feedback counts from the last change of notes (a win or a reset) or the
	// last tournament: a candidate that lost was made of what came before,
	// and the same feedback would only write it again. An attempt starts the
	// wait, but never throws away what was said before it.
	since := now.Add(-lookBack)
	for _, t := range []time.Time{cfg.RevisedAt, cfg.TournamentAt} {
		if t.After(since) {
			since = t
		}
	}
	vs, err := p.store.Verdicts(ctx, guildID, since)
	if err != nil {
		return err
	}
	said := 0
	for _, v := range vs {
		said += v.Useful + v.NotUseful
		for _, n := range v.Noise {
			said += n
		}
	}
	// Enough said, and by more than one member: one person's marks are one
	// person's taste, however many recaps they are spread over.
	if said < proposeAfter {
		return errNotYet
	}
	voters, err := p.store.Voters(ctx, guildID, since, nil)
	if err != nil {
		return err
	}
	if voters < minVoters {
		return errNotYet
	}
	// With no budget to learn on, the feedback waits rather than being spent
	// on a wait.
	if spent, limit, ok := p.engine.Budget(ctx, guildID); !ok || spent >= limit*learnReserve {
		return errNotYet
	}
	// The attempt starts the wait, however it ends: a rewrite that fails or
	// is refused, or recaps that can't be read back, must not be paid for
	// again on the next click.
	// Only from the config as read: a reset meanwhile wins.
	if took, err := p.store.Stamp(ctx, guildID, cfg, now); err != nil || !took {
		return err
	}
	// Only recaps where ordinary members read them teach the guild's notes.
	open, err := p.openChannels(ctx, guildID)
	if err != nil {
		return err
	}
	vs = slices.DeleteFunc(vs, func(v Verdict) bool { return !open[v.ChannelID] })
	var b strings.Builder
	shown, heard := 0, []string{}
	for i, v := range vs[:min(len(vs), lookRecaps)] {
		titles := p.titles(ctx, v)
		if len(titles) == 0 {
			continue
		}
		heard = append(heard, v.MessageID)
		shown += v.Useful + v.NotUseful
		fmt.Fprintf(&b, "\nrecap %d: %d found it useful, %d did not\n", i+1, v.Useful, v.NotUseful)
		for j, t := range titles {
			mark := ""
			if n := v.Noise[j]; n > 0 {
				mark = fmt.Sprintf(" [marked noise by %d]", n)
				shown += n
			}
			fmt.Fprintf(&b, "- %s%s\n", t, mark)
		}
	}
	// The thresholds hold for what the reviser is actually shown, not for
	// marks on recaps too old or since deleted.
	if shown < proposeAfter {
		return errNotYet
	}
	if n, err := p.store.Voters(ctx, guildID, since, heard); err != nil {
		return err
	} else if n < minVoters {
		return errNotYet
	}
	current := cfg.Notes
	if current == "" {
		current = "(none yet)"
	}
	a, err := p.engine.Ask(ctx, guildID, core.Prompt{
		System: reviseRules, User: "current notes:\n" + current + "\n\nwhat members said of recent recaps:\n" + b.String(),
		SchemaName: "notes", Schema: notesSchema, MaxTokens: learnTokens, Timeout: callTimeout, Reserve: learnReserve, Brief: true,
	})
	p.bookLearning(ctx, guildID, a.Cost)
	if err != nil {
		return err
	}
	var out struct {
		Notes []string `json:"notes"`
	}
	if err := json.Unmarshal([]byte(a.Text), &out); err != nil {
		return fmt.Errorf("recaps: unreadable notes: %w", err)
	}
	notes, err := validNotes(out.Notes)
	if err != nil {
		return err
	}
	if notes == cfg.Notes {
		return nil // nothing new to try
	}
	// Only if nothing moved meanwhile: an admin's reset wins.
	if took, err := p.store.Propose(ctx, guildID, notes, now); err != nil || !took {
		return err
	}
	p.record(ctx, guildID, core.ActorSystem, "recaps.notes_proposed", "", fmt.Sprintf("notes=%q cost=%q", notes, dollars(a.Cost)))
	return nil
}

// titleRe is a highlight's title as the recap embed carries it.
var titleRe = regexp.MustCompile(`(?m)^\*\*(.+)\*\*$`)

// titles reads a posted recap's highlight titles back from Discord, in
// order. A recap since deleted says nothing.
func (p *Plugin) titles(ctx context.Context, v Verdict) []string {
	// Paced with every other read (requestGap).
	select {
	case <-ctx.Done():
		return nil
	case <-p.tick:
	}
	m, err := p.history.GetMessage(core.ID(v.ChannelID), core.ID(v.MessageID), rest.WithCtx(ctx))
	if err != nil || m == nil || len(m.Embeds) == 0 {
		return nil
	}
	var out []string
	for _, t := range titleRe.FindAllStringSubmatch(m.Embeds[0].Description, -1) {
		out = append(out, clipRunes(plain(t[1]), noteMax))
	}
	return out
}

const reviseRules = `you keep the notes that steer a discord server's recaps: short rules, in plain lowercase english, about what this server's members want in a recap and what they find noise.

you are shown the current notes and, for recent recaps, how many members found each useful and which highlights they marked as noise.

write the notes again, at most six lines, each one rule under twenty words. keep what still holds, change what feedback contradicts, add what it shows clearly, and drop what nothing supports. rules are about kinds of things (topics, sorts of conversation, length, detail), never about a named person, a specific message or a channel. no ids, no links, no mentions, no quotes from the titles. if feedback shows nothing new, return the current notes unchanged.`

var notesSchema = map[string]any{
	"type": "object", "additionalProperties": false, "required": []string{"notes"},
	"properties": map[string]any{"notes": map[string]any{"type": "array", "items": map[string]any{"type": "string"}}},
}

// badNote is what a note may never carry: an ID, a mention or a link.
var badNote = regexp.MustCompile(`\d{5,}|<|@|https?:|www\.|\{|\}`)

// validNotes is notes as they are kept, or why they can't be.
func validNotes(lines []string) (string, error) {
	// A line that carries what notes may not, or is too long, is dropped;
	// lines stop at notesLines and notesMax. None left is an error, which
	// never quotes a note: log IDs, not content.
	var kept []string
	size := 0
	for _, l := range lines {
		l = strings.TrimSpace(strings.TrimLeft(strings.TrimSpace(punctuation.Replace(l)), "-*• "))
		if l == "" || badNote.MatchString(l) || len([]rune(l)) > noteMax {
			continue
		}
		if len(kept) == notesLines || size+len(l)+3 > notesMax {
			break
		}
		kept = append(kept, "- "+l)
		size += len(l) + 3
	}
	if len(kept) == 0 {
		return "", errNoNotes
	}
	return strings.Join(kept, "\n"), nil
}

// errNoNotes is a rewrite with no line that could be kept.
var errNoNotes = errors.New("recaps: no note in the rewrite could be kept")

// bookLearning books a learning call's cost.
func (p *Plugin) bookLearning(ctx context.Context, guildID string, cost float64) {
	if cost <= 0 {
		return
	}
	if err := p.store.AddRun(context.WithoutCancel(ctx), Run{GuildID: guildID, CreatedAt: p.now(), Tier: "learning", Cost: cost}); err != nil {
		p.log.Error("recaps: book learning", "guild", guildID, "err", err)
	}
}

const judgeRules = `you judge two recaps of the same discord conversations, a and b, written for members who were away. you are shown the conversations, both recaps, and for each recap the lines its highlights cite with the lines around them. a line "m12 steve: text" was written by steve, and only steve.

first count each recap's errors, using the cited lines: a statement no line shows, a thing said or done put on someone other than the author of the line that shows it, a joke told as fact, or two things joined ("led to", "in response") that no answer or mention links. count each wrong statement once.

then say which is better on everything else: covers what the room engaged with most; leaves out small talk and noise; groups by topic; reads plainly; is as long as what happened deserves. answer "same" if neither is clearly better, with one sentence why.`

var judgeSchema = map[string]any{
	"type": "object", "additionalProperties": false, "required": []string{"a_errors", "b_errors", "better", "why"},
	"properties": map[string]any{
		"a_errors": map[string]any{"type": "integer"},
		"b_errors": map[string]any{"type": "integer"},
		"better":   map[string]any{"type": "string", "enum": []string{"a", "b", "same"}},
		"why":      map[string]any{"type": "string"},
	},
}

// verdict is the judge's answer as code reads it: fewer errors wins,
// whatever the judge liked; its preference only breaks a tie. A judge asked
// for one word leaned to the recap that read better, and a fluent recap
// that made things up read better.
func verdict(better string, aErrors, bErrors int) string {
	switch {
	case aErrors < bErrors:
		return "a"
	case bErrors < aErrors:
		return "b"
	}
	return better
}

// cited is what a judge is shown of what one answer cites: the check's own
// evidence, or nothing for an answer with no highlights.
func cited(text string, pk packed) string {
	if e, ok := evidence(text, pk); ok {
		return e
	}
	return "(no highlights)"
}

// tournament writes the window again with the candidate notes and has a
// blind judge pick between that and champ, the recap written with the
// current notes. It returns the winner and what the extra calls cost; on
// any failure the champion stands and the candidate waits.
func (p *Plugin) tournament(ctx context.Context, guildID string, cfg Config, o *outcome, pk packed, champ string) string {
	now := p.now().Truncate(time.Microsecond)
	defer func() {
		// Whatever happened, not again today.
		if err := p.store.Played(context.WithoutCancel(ctx), guildID, cfg.Candidate, now); err != nil {
			p.log.Error("recaps: mark played", "guild", guildID, "err", err)
		}
	}()
	q := prompt(o.plan, pk, cfg.Focus, cfg.Candidate)
	q.Reserve = learnReserve
	rival, err := p.engine.Ask(ctx, guildID, q)
	o.cost, o.learning = o.cost+rival.Cost, o.learning+rival.Cost
	if err != nil {
		return champ
	}
	// A rival that couldn't be posted can't win: it would cost the recap.
	rr, err := parse(rival.Text, pk, o.plan.tier.highlights)
	if err != nil {
		return champ
	}
	if rr, err = p.publishable(ctx, guildID, rr); err != nil || len(rr.highlights) == 0 {
		return champ
	}
	// Held to the same check: a champion with nothing postable left would
	// cost the recap. The rival is posted, and the notes are untouched.
	// A champion that said quiet of its own accord is an answer, not a
	// failure, and is judged like any other.
	cr, err := parse(champ, pk, o.plan.tier.highlights)
	if err != nil {
		return rival.Text
	}
	if cr, err = p.publishable(ctx, guildID, cr); err != nil || (cr.offered > 0 && len(cr.highlights) == 0) {
		return rival.Text
	}
	// The judge reads each as it would be posted, not the raw answers: what
	// parse or the check drops never reaches a reader, so it can't win.
	// Which is a is a coin's toss: a judge leans to what it reads first.
	// Each side comes with what it cites, so the judge can check a name
	// against a few lines instead of the whole day.
	first, second, rivalFirst := judged(cr, pk), judged(rr, pk), p.coin()
	firstCites, secondCites := cited(champ, pk), cited(rival.Text, pk)
	if rivalFirst {
		first, second = second, first
		firstCites, secondCites = secondCites, firstCites
	}
	j, err := p.engine.Ask(ctx, guildID, core.Prompt{
		System: judgeRules, User: "the conversations:\n" + pk.text + "\n\nrecap a:\n" + first + "\n\nrecap b:\n" + second +
			"\n\nwhat recap a cites:\n" + firstCites + "\n\nwhat recap b cites:\n" + secondCites,
		SchemaName: "verdict", Schema: judgeSchema, MaxTokens: learnTokens, Timeout: callTimeout, Reserve: learnReserve, Brief: true,
	})
	o.cost, o.learning = o.cost+j.Cost, o.learning+j.Cost
	if err != nil {
		return champ
	}
	var v struct {
		Better, Why string
		A           *int `json:"a_errors"`
		B           *int `json:"b_errors"`
	}
	// A verdict without both counts is no verdict.
	if err := json.Unmarshal([]byte(j.Text), &v); err != nil || v.A == nil || v.B == nil {
		return champ
	}
	better := verdict(v.Better, *v.A, *v.B)
	won := (better == "a" && rivalFirst) || (better == "b" && !rivalFirst)
	applied, err := p.store.Settle(context.WithoutCancel(ctx), guildID, cfg.Candidate, won, now)
	if err != nil || !applied {
		// Reset or replaced meanwhile: nothing was decided, nothing to log.
		if err != nil {
			p.log.Error("recaps: settle", "guild", guildID, "err", err)
		}
		return champ
	}
	why := clipRunes(strings.TrimSpace(punctuation.Replace(v.Why)), 200)
	if won {
		p.record(context.WithoutCancel(ctx), guildID, core.ActorSystem, "recaps.notes_revised", fmt.Sprintf("%q", cfg.Notes), fmt.Sprintf("notes=%q reason=%q", cfg.Candidate, why))
		return rival.Text
	}
	p.record(context.WithoutCancel(ctx), guildID, core.ActorSystem, "recaps.notes_kept", "", fmt.Sprintf("candidate=%q reason=%q", cfg.Candidate, why))
	return champ
}

// due is whether a candidate waits and a tournament may run now.
func (p *Plugin) due(ctx context.Context, guildID string, cfg Config) bool {
	if cfg.Candidate == "" || (!cfg.TournamentAt.IsZero() && p.now().Sub(cfg.TournamentAt) < playEvery) {
		return false
	}
	// Two more calls must fit in what is left of the recap's time.
	if dl, ok := ctx.Deadline(); ok && time.Until(dl) < 2*callTimeout+30*time.Second {
		return false
	}
	spent, limit, ok := p.engine.Budget(ctx, guildID)
	return ok && spent < limit*learnReserve
}

// teach tells aimod's lent triage which of the weak messages sent were
// worth it, by conversation: every message of one a posted highlight rests
// on was part of what mattered, and every message of one no highlight
// touched was not. A highlight links three messages at most, so labelling
// by link would teach nearly every short reply of a real discussion as
// noise. Weights only, as there.
//
// posted is what was shown, which alone says "worth it"; written is all the
// model wrote, before fit. "Not worth it" is only said of a conversation the
// model saw and wrote nothing about, and only when it had room for more
// (capped is a recap at its tier's highlight limit): a topic cut for length,
// or crowded out, is unknown, not noise.
func (p *Plugin) teach(ctx context.Context, guildID string, pk packed, posted, written recap, capped bool) {
	clusters := func(r recap) map[int]bool {
		out := map[int]bool{}
		for _, h := range r.highlights {
			for _, m := range h.links {
				if c, ok := pk.cluster[m.id]; ok {
					out[c] = true
				}
			}
		}
		return out
	}
	shown, mentioned := clusters(posted), clusters(written)
	// A highlight parse dropped was still about something: with any dropped,
	// what the model left out can't be told, and no negative is taught.
	capped = capped || written.offered > len(written.highlights)
	// In the order sent, so which ones teach doesn't depend on map order.
	n := 0
	for i := 1; i <= len(pk.refs); i++ {
		m, ok := pk.refs[fmt.Sprintf("m%d", i)]
		if !ok || !weak(m) {
			continue
		}
		c, known := pk.cluster[m.id]
		var worth bool
		switch {
		case known && shown[c]:
			worth = true
		case known && !mentioned[c] && !capped:
			worth = false
		default:
			continue
		}
		if n++; n > teachMax {
			return
		}
		p.engine.Teach(ctx, guildID, p.Name(), m.text, worth)
	}
}

// teachMax bounds what one recap teaches.
const teachMax = 100

// weak is a message only words keep: no reactions, no answers, short, and
// no answer itself ("yes" to a question is what was decided). The
// lent triage judges only these, so no amount of mislearning drops what the
// room took up.
func weak(m message) bool {
	return m.reactions == 0 && m.replies == 0 && m.replyTo == "" && m.words < 8
}

// prefilter drops the weak messages the lent triage says are like the ones
// no recap ever rested on.
func (p *Plugin) prefilter(ctx context.Context, guildID string, ms []message) []message {
	return slices.DeleteFunc(ms, func(m message) bool {
		return weak(m) && p.engine.Unlike(ctx, guildID, p.Name(), m.text)
	})
}

// markedLine is what a member marked as what on one recap, as it stands.
func markedLine(what string, marked []int) string {
	if len(marked) == 0 {
		return "nothing marked as " + what
	}
	var ns []string
	for _, i := range marked {
		ns = append(ns, strconv.Itoa(i+1))
	}
	return "marked as " + what + ": highlight " + strings.Join(ns, ", ")
}

// judged is a recap as the judge reads it: what would be posted, with
// people back as the aliases of the conversations, so no ID reaches it.
func judged(r recap, pk packed) string {
	alias := make(map[string]string, len(pk.users))
	for a, id := range pk.users {
		alias[id] = "{" + a + "}"
	}
	back := func(s string) string {
		return userMention.ReplaceAllStringFunc(s, func(t string) string {
			if a, ok := alias[userMention.FindStringSubmatch(t)[1]]; ok {
				return a
			}
			return "someone"
		})
	}
	var b strings.Builder
	b.WriteString(back(r.headline))
	for _, h := range r.highlights {
		b.WriteString("\n- " + back(h.title) + ": " + back(h.body))
	}
	return b.String()
}

// openChannels is the guild's channels an ordinary member reads: @everyone,
// with or without the member role. Threads are left out, as their readers
// can be fewer.
func (p *Plugin) openChannels(ctx context.Context, guildID string) (map[string]bool, error) {
	gid, err := snowflake.Parse(guildID)
	if err != nil {
		return nil, err
	}
	in := rest.WithCtx(ctx)
	chans, err := p.history.GetGuildChannels(gid, in)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	roles, err := p.history.GetRoles(gid, in)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", errNoAccess, err)
	}
	a := newAccess(gid, core.ID(p.memberRole(guildID)), roles)
	open := map[string]bool{}
	for _, ch := range chans {
		for _, w := range a.bases() {
			if a.has(ch, w, readPerms) {
				open[ch.ID().String()] = true
			}
		}
	}
	return open, nil
}
