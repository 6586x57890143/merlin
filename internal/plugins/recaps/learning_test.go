package recaps

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

func (s *memStore) Posted(_ context.Context, _, messageID string) (Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.runs {
		if r.MessageID == messageID && messageID != "" {
			return r, true, nil
		}
	}
	return Run{}, false, s.err
}

func (s *memStore) Vote(_ context.Context, _, messageID, userID string, useful *bool, noise []int, at time.Time) ([]int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return nil, s.err
	}
	if s.votes == nil {
		s.votes = map[string]map[string]vote{}
	}
	if s.votes[messageID] == nil {
		s.votes[messageID] = map[string]vote{}
	}
	v := s.votes[messageID][userID]
	if useful != nil {
		v.useful = useful
	}
	if noise != nil {
		v.noise = noise
	}
	v.at = at
	s.votes[messageID][userID] = v
	return v.noise, nil
}

func (s *memStore) MarkWrong(_ context.Context, _, messageID, userID string, wrong []int, at time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.votes == nil {
		s.votes = map[string]map[string]vote{}
	}
	if s.votes[messageID] == nil {
		s.votes[messageID] = map[string]vote{}
	}
	v, had := s.votes[messageID][userID]
	if v.wrong = wrong; !had {
		v.at = at
	}
	s.votes[messageID][userID] = v
	return nil
}

func (s *memStore) WrongSince(_ context.Context, _ string, since time.Time) (Wrong, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var w Wrong
	for _, r := range s.runs {
		if r.MessageID == "" || r.CreatedAt.Before(since) {
			continue
		}
		w.Posted += r.Highlights
		seen, marks := map[int]bool{}, 0
		for _, v := range s.votes[r.MessageID] {
			for _, i := range v.wrong {
				seen[i] = true
				marks++
			}
		}
		if w.Marked += len(seen); marks > 0 {
			w.Worst = append(w.Worst, WrongRecap{ChannelID: r.ChannelID, MessageID: r.MessageID, Marks: marks})
		}
	}
	return w, s.err
}

func (s *memStore) Verdicts(_ context.Context, _ string, since time.Time) ([]Verdict, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Verdict
	for _, r := range s.runs {
		vs, ok := s.votes[r.MessageID]
		if !ok {
			continue
		}
		v := Verdict{ChannelID: r.ChannelID, MessageID: r.MessageID, Noise: map[int]int{}}
		for _, x := range vs {
			if x.at.Before(since) || (x.useful == nil && len(x.noise) == 0) {
				continue
			}
			if x.useful != nil && *x.useful {
				v.Useful++
			} else if x.useful != nil {
				v.NotUseful++
			}
			for _, n := range x.noise {
				v.Noise[n]++
			}
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *memStore) Stamp(_ context.Context, _ string, read Config, at time.Time) (bool, error) {
	took := false
	err := s.edit(func(c *Config) {
		if c.Candidate == "" && c.ProposedAt.Equal(read.ProposedAt) && c.RevisedAt.Equal(read.RevisedAt) {
			c.ProposedAt, took = at, true
		}
	})
	return took, err
}

func (s *memStore) Settle(_ context.Context, _, candidate string, adopt bool, at time.Time) (bool, error) {
	applied := false
	err := s.edit(func(c *Config) {
		if c.Candidate != candidate {
			return
		}
		if adopt {
			c.Notes, c.RevisedAt = c.Candidate, at
		}
		c.Candidate, c.TournamentAt, applied = "", at, true
	})
	return applied, err
}

func (s *memStore) Played(_ context.Context, _, candidate string, at time.Time) error {
	return s.edit(func(c *Config) {
		if c.Candidate == candidate {
			c.TournamentAt = at
		}
	})
}

func (s *memStore) ResetNotes(_ context.Context, _ string, at time.Time) error {
	return s.edit(func(c *Config) {
		c.Notes, c.Candidate, c.RevisedAt, c.ProposedAt, c.TournamentAt = "", "", at, time.Time{}, time.Time{}
	})
}

func (s *memStore) Voters(_ context.Context, _ string, since time.Time, messageIDs []string) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	users := map[string]bool{}
	for id, vs := range s.votes {
		if messageIDs != nil && !slices.Contains(messageIDs, id) {
			continue
		}
		for u, x := range vs {
			if !x.at.Before(since) && (x.useful != nil || len(x.noise) > 0) {
				users[u] = true
			}
		}
	}
	return len(users), nil
}

func (s *memStore) Propose(_ context.Context, _, notes string, at time.Time) (bool, error) {
	took := false
	err := s.edit(func(c *Config) {
		if c.ProposedAt.Equal(at) && c.Candidate == "" {
			c.Candidate, took = notes, true
		}
	})
	return took, err
}

func (e *fakeEngine) Unlike(_ context.Context, _, _, text string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.skip && strings.Contains(text, "skippable")
}

func (e *fakeEngine) Teach(_ context.Context, _, _, text string, worth bool) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.taught == nil {
		e.taught = map[string]bool{}
	}
	e.taught[text] = worth
}

func (h *fakeHistory) GetMessage(channelID, messageID snowflake.ID, _ ...rest.RequestOpt) (*discord.Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if d, ok := h.posted[messageID]; ok {
		return &discord.Message{ID: messageID, ChannelID: channelID, Embeds: []discord.Embed{{Description: d}}}, nil
	}
	return nil, errors.New("unknown message")
}

// click is a member pressing customID on the recap posted as messageID.
func (r *rig) click(t *testing.T, user, customID, messageID string, values ...string) *paneltest.Wire {
	t.Helper()
	typ := 2
	if customID == voteMark || customID == voteWrong {
		typ = 3
	}
	ix, w := paneltest.IxComponentOn(t, user, customID, typ, 0, nil, values...)
	c := ix.I.(discord.ComponentInteraction)
	c.Message.ID = snowflake.MustParse(messageID)
	ix.I = c
	r.p.handleVote(context.Background(), ix, customID)
	r.p.wg.Wait()
	return w
}

func postedRecap() map[snowflake.ID]string {
	return map[snowflake.ID]string{500: "a day\n\n**the patch argument**\nbody\n\n**greetings**\nhello"}
}

func notesJSON(lines ...string) string {
	b, _ := json.Marshal(map[string]any{"notes": lines})
	return string(b)
}

// Votes are one per member per recap, and the noise pick is checked against
// the recap's own highlights.
func TestVotesAreCounted(t *testing.T) {
	r := newRig(t)
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 3}}
	r.click(t, "1", voteUp, "500")
	r.click(t, "1", voteDown, "500")
	r.click(t, "2", voteMark, "500", "1", "2", "7", "x")
	w := r.click(t, "3", voteUp, "999")
	if !strings.Contains(w.All(), `"flags":64`) {
		t.Fatal("a vote on something not a recap was not refused privately")
	}
	vs, _ := r.store.Verdicts(context.Background(), guild, time.Time{})
	if len(vs) != 1 || vs[0].Useful != 0 || vs[0].NotUseful != 1 || vs[0].Noise[1] != 1 || vs[0].Noise[2] != 1 || len(vs[0].Noise) != 2 {
		t.Fatalf("%+v", vs)
	}
}

// Enough feedback proposes a candidate, from titles read back from Discord;
// nothing members wrote goes to the reviser.
func TestFeedbackProposesACandidate(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = map[snowflake.ID]string{500: "a day\n\n**the patch argument**\nbody text from the recap\n-# <#300>\n\n**greetings**\nhello"}
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.out = notesJSON("leave out greetings", "say how arguments ended")
	for i := range proposeAfter - 1 {
		r.click(t, fmt.Sprint(i+1), voteMark, "500", "1")
	}
	if r.store.cfg.Candidate != "" || r.engine.asked() != 0 {
		t.Fatal("proposed before enough was said")
	}
	r.click(t, "9", voteUp, "500")
	if r.store.cfg.Candidate != "- leave out greetings\n- say how arguments ended" {
		t.Fatalf("candidate %q", r.store.cfg.Candidate)
	}
	q := r.engine.prompts[0].User
	if !strings.Contains(q, "greetings [marked noise by 4]") || !strings.Contains(q, "1 found it useful") || strings.Contains(q, "body text") {
		t.Fatalf("%s", q)
	}
	if len(r.store.runs) != 2 || r.store.runs[1].Tier != "learning" {
		t.Fatalf("the reviser's cost was not booked: %+v", r.store.runs)
	}
	if !strings.Contains(r.audit.all(), "recaps.notes_proposed") {
		t.Fatal(r.audit.all())
	}
	// Not again until the candidate has competed.
	r.click(t, "10", voteUp, "500")
	if r.engine.asked() != 1 {
		t.Fatal("proposed twice")
	}
}

func TestNotesAreChecked(t *testing.T) {
	for _, bad := range [][]string{{"mention <@123>"}, {"see https://x.y"}, {"user 123456789 is loud"}, {strings.Repeat("x", noteMax+1)}} {
		if _, err := validNotes(bad); err == nil {
			t.Errorf("%q kept", bad)
		}
	}
	got, err := validNotes([]string{"- one", "  ", "skip what <@1> posts", "* two", "3", "4", "5", "6", "7"})
	if err != nil || strings.Count(got, "\n") != notesLines-1 || !strings.HasPrefix(got, "- one\n- two") {
		t.Fatalf("%q %v", got, err)
	}
}

func verdictJSON(better string, errs ...int) string {
	a, b := 0, 0
	if len(errs) == 2 {
		a, b = errs[0], errs[1]
	}
	out, _ := json.Marshal(map[string]any{"a_errors": a, "b_errors": b, "better": better, "why": "it says what happened"})
	return string(out)
}

// The tournament: the candidate writes the same window, a blind judge picks,
// order by coin, mapped back. A winning candidate becomes the notes and its
// recap is posted; a losing one is dropped.
func TestTheTournament(t *testing.T) {
	for _, c := range []struct {
		name       string
		rivalFirst bool
		better     string
		won        bool
		errs       []int
	}{
		{"rival read first and picked", true, "a", true, nil},
		{"rival read second and picked", false, "b", true, nil},
		{"champion picked", false, "a", false, nil},
		{"a tie keeps the champion", true, "same", false, nil},
		// Fewer errors wins whatever the judge liked.
		{"the rival made fewer errors", true, "b", true, []int{0, 2}},
		{"the champion made fewer errors", false, "b", false, []int{1, 3}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			publicGuild(r)
			r.talk(conversation(general, 30, "season")...)
			r.store.cfg.Notes, r.store.cfg.Candidate = "- old", "- new"
			r.p.coin = func() bool { return c.rivalFirst }
			champ := good("m1")
			rival := strings.Replace(good("m3"), "the patch split the room", "the rival highlight", 1)
			r.engine.outs = []string{champ, rival, verdictJSON(c.better, c.errs...)}
			w := r.show(t, member)
			if r.engine.asked() != 3 {
				t.Fatalf("asked %d", r.engine.asked())
			}
			if !strings.Contains(r.engine.prompts[1].System, "- new") || !strings.Contains(r.engine.prompts[0].System, "- old") {
				t.Fatal("the two recaps were not written with their own notes")
			}
			judge := r.engine.prompts[2].User
			if !strings.Contains(judge, "what recap a cites:") || !strings.Contains(judge, "m1 user1:") {
				t.Fatalf("the judge was not shown what each side cites:\n%s", judge)
			}
			first := strings.Index(judge, "the rival") < strings.Index(judge, "the patch split")
			if first != c.rivalFirst {
				t.Fatal("the order is not the coin's")
			}
			if strings.Contains(judge, "- new") || strings.Contains(judge, "- old") {
				t.Fatal("the judge saw the notes")
			}
			posted := strings.Contains(w.All(), "the rival")
			if posted != c.won || (r.store.cfg.Notes == "- new") != c.won || r.store.cfg.Candidate != "" || r.store.cfg.TournamentAt.IsZero() {
				t.Fatalf("posted rival %v, notes %q candidate %q", posted, r.store.cfg.Notes, r.store.cfg.Candidate)
			}
			if !strings.Contains(w.All(), "of it learning") {
				t.Fatal("the footer doesn't say what learning cost")
			}
		})
	}
}

// No tournament twice in a day; a rival that couldn't be written leaves the
// champion standing and the candidate waiting, played for today.
func TestNoTournament(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.cfg.Candidate, r.store.cfg.TournamentAt = "- new", now.Add(-time.Hour)
	r.engine.out = good("m1")
	r.show(t, member)
	if r.engine.asked() != 1 || r.store.cfg.Candidate != "- new" {
		t.Fatal("played twice in a day")
	}

	r = newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.cfg.Candidate = "- new"
	r.engine.outs = []string{good("m1"), "not json"}
	r.show(t, member)
	if r.engine.asked() != 2 || r.store.cfg.Candidate != "- new" || r.store.cfg.TournamentAt.IsZero() {
		t.Fatalf("asked %d, candidate %q", r.engine.asked(), r.store.cfg.Candidate)
	}
}

// The lent triage only ever drops weak messages, and is taught by which of
// the sent ones a highlight rests on.
func TestTheTriageIsLentAndTaught(t *testing.T) {
	r := newRig(t)
	weakOne := msgAt("1", general, "1", "skippable little thing here", 10)
	weakOne.words = 4
	strong := msgAt("2", general, "2", "skippable but the room loved it", 9)
	strong.words, strong.reactions = 6, 3
	r.engine.skip = true
	got := r.p.prefilter(context.Background(), guild, []message{weakOne, strong})
	if len(got) != 1 || got[0].id != "2" {
		t.Fatalf("%+v", got)
	}
	// Labels are by conversation: a short reply in a discussion a highlight
	// covered was part of it, even uncited; one elsewhere was not.
	reply := msgAt("3", general, "3", "agreed on that one", 8)
	reply.words = 4
	aside := msgAt("4", art, "4", "unrelated small aside", 7)
	aside.words = 3
	pk := packed{
		refs:    map[string]message{"m1": weakOne, "m2": strong, "m3": reply, "m4": aside},
		cluster: map[string]int{"1": 0, "2": 0, "3": 0, "4": 1},
	}
	hl := recap{highlights: []highlight{{links: []message{strong}}}}
	r.p.teach(context.Background(), guild, pk, hl, hl, false)
	if len(r.engine.taught) != 3 || !r.engine.taught[weakOne.text] || !r.engine.taught[reply.text] || r.engine.taught[aside.text] {
		t.Fatalf("%+v", r.engine.taught)
	}
}

// The panel shows the notes and can reset them.
func TestThePanelResetsNotes(t *testing.T) {
	r := newRig(t)
	r.store.cfg.Notes, r.store.cfg.Candidate, r.store.cfg.RevisedAt = "- shorter", "- shorter still", now
	ix, _ := paneltest.IxCommand(t, op, "recap", nil)
	text := paneltest.IxTexts(r.p.panel(t.Context(), ix, ""))
	if !strings.Contains(text, "- shorter") || !strings.Contains(text, "waits to compete") {
		t.Fatal(text)
	}
	click, _ := paneltest.IxClick(t, op, panelSet+"reset", nil)
	r.p.handlePanelSet(t.Context(), click, panelSet+"reset")
	if r.store.cfg.Notes != "" || r.store.cfg.Candidate != "" || !strings.Contains(r.audit.all(), "recaps.notes_reset") {
		t.Fatalf("%+v", r.store.cfg)
	}
}

// A posted recap carries its feedback controls; a quiet one has none.
func TestTheControls(t *testing.T) {
	if len(feedback(outcome{})) != 0 {
		t.Fatal("a quiet recap has controls")
	}
	c := feedback(outcome{recap: recap{highlights: []highlight{{title: `the \*patch\* <@11>`}}}})
	b, _ := json.Marshal(c)
	if len(c) != 3 || !strings.Contains(string(b), voteWrong) || !strings.Contains(string(b), `"label":"the *patch* someone"`) {
		t.Fatalf("%s", b)
	}
}
