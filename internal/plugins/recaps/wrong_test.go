package recaps

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

// Saying a highlight is wrong is kept apart from saying it was unwanted:
// however many say it, the notes are never rewritten from it.
func TestWrongMarksNeverTeachTheNotes(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.posted = postedRecap()
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 2}}
	r.engine.out = notesJSON("leave out greetings")
	for i := range 2 * proposeAfter {
		w := r.click(t, fmt.Sprint(i+1), voteWrong, "500", "0", "7", "x")
		if body := w.All(); !strings.Contains(body, "marked as wrong: highlight 1") || !strings.Contains(body, `"flags":64`) {
			t.Fatalf("%s", body)
		}
	}
	// One real vote more is still one vote, by one member.
	r.click(t, "1", voteUp, "500")
	if n, _ := r.store.Voters(t.Context(), guild, time.Time{}, nil); n != 1 || r.engine.asked() != 0 || r.store.cfg.Candidate != "" {
		t.Fatalf("wrong marks taught the notes: %d voters, %d calls", n, r.engine.asked())
	}
	if v := r.store.votes["500"]["1"]; len(v.wrong) != 1 || v.useful == nil {
		t.Fatalf("a vote and a wrong mark did not both stand: %+v", v)
	}
	if body := r.click(t, "1", voteWrong, "500").All(); !strings.Contains(body, "nothing marked as wrong") {
		t.Fatalf("a pick could not be taken back: %s", body)
	}
	r.store.err = errors.New("down")
	if body := r.click(t, "1", voteWrong, "500", "0").All(); strings.Contains(body, "marked as wrong") {
		t.Fatalf("a mark that was not saved was confirmed: %s", body)
	}
}

// The panel says how much was marked wrong and links the recaps to read.
func TestThePanelShowsWhatWasWrong(t *testing.T) {
	r := newRig(t)
	r.store.runs = []Run{{GuildID: guild, ChannelID: general, MessageID: "500", CreatedAt: now, Highlights: 6}}
	ix, w := paneltest.IxCommand(t, op, "recap", nil)
	r.p.handleSettings(t.Context(), ix)
	if body := w.All(); !strings.Contains(body, "0 of 6 highlights") || strings.Contains(body, "most marks") {
		t.Fatalf("%s", body)
	}
	r.click(t, "1", voteWrong, "500", "0", "1")
	r.click(t, "2", voteWrong, "500", "1")
	ix, w = paneltest.IxCommand(t, op, "recap", nil)
	r.p.handleSettings(t.Context(), ix)
	if body := w.All(); !strings.Contains(body, "2 of 6 highlights") || !strings.Contains(body, "[3](https://discord.com/channels/"+guild+"/"+general+"/500)") {
		t.Fatalf("%s", body)
	}
}

// Someone written by another name the list gives them is them; a name two
// people share is neither, and a made up one is still nobody.
func TestABracedUsernameIsThatPerson(t *testing.T) {
	ms := chat()
	ms[0].author, ms[0].handle = "Justitsministeriet", "w_jl.liam"
	ms[1].author, ms[1].handle = "Munki", "twin_"
	ms[2].author, ms[2].handle = "Zoltan", "twin"
	pk := pack(planFor(ms, longWindow), nil, nil, map[string]string{})
	named := map[string]bool{"1": true, "2": true, "3": true}
	for in, want := range map[string]string{
		"{w_jl.liam} made a map":       "<@1> made a map",
		"{Justitsministeriet} made it": "<@1> made it",
		"{munki} and {zoltan} tried":   "<@2> and <@3> tried",
		"{twin} tried":                 "someone tried",
		"{nobody} tried":               "someone tried",
		"{the new map} is out":         "the new map is out",
	} {
		if got := tidy(in, pk, named, 200); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
	// Still held to what the refs show.
	if got := tidy("{w_jl.liam} made a map", pk, nil, 200); got != "someone made a map" {
		t.Errorf("ungrounded: %q", got)
	}
	// What the judge reads names people by alias, never by another name.
	if got := judged(recap{headline: "<@1> made a map"}, pk); got != "{justitsministeri} made a map" {
		t.Errorf("judged: %q", got)
	}
}

// The triage never judges an answer: a "yes" alone carries what was decided.
func TestAnAnswerIsNeverWeak(t *testing.T) {
	if !weak(message{words: 1}) || weak(message{words: 1, replyTo: "9"}) {
		t.Fatal("an answer was weak, or a stray word was not")
	}
}

// Highlights that don't fit the embed are counted, not lost in silence.
func TestWhatDidNotFitIsCounted(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	for i := range 10 { // a busy day, so eight highlights are allowed
		r.talk(conversation(general, 60*(i+1), fmt.Sprintf("season%d", i))...)
	}
	var hs []map[string]any
	for i := range 8 {
		hs = append(hs, map[string]any{"title": fmt.Sprintf("topic %d", i), "body": strings.Repeat("a long body here. ", 45), "refs": []string{"m1"}})
	}
	r.engine.out = answerJSON("a long day", hs...)
	r.show(t, member)
	posted := r.store.runs[0].Highlights
	if posted == 0 || posted == 8 || !strings.Contains(r.audit.all(), fmt.Sprintf("highlights=%d cut=%d ", posted, 8-posted)) {
		t.Fatalf("posted %d: %s", posted, r.audit.all())
	}
}
