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

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

func msgAt(id, channel, author, text string, minutes int) message {
	return message{id: id, channelID: channel, authorID: author, author: "user" + author, text: text, at: now.Add(-time.Duration(minutes) * time.Minute)}
}

// What the filter keeps, and why. The room's reactions and answers beat
// what a message says.
func TestSiftKeepsSubstanceAndWhatTheRoomTookUp(t *testing.T) {
	reacted := msgAt("3", general, "2", "lmaooo", 58)
	reacted.reactions = 6
	bot := msgAt("9", general, "", "a bot post that looks perfectly substantive", 50)
	for _, c := range []struct {
		m    message
		keep bool
	}{
		{msgAt("1", general, "1", "the server event moves to saturday at eight utc", 60), true},
		{msgAt("2", general, "2", "lol", 59), false},
		{reacted, true},
		{msgAt("4", general, "3", "hahahaha same", 57), false},
		{msgAt("5", general, "3", "!play some song please now", 56), false},
		{msgAt("6", general, "3", "https://example.com/x", 55), false},
		{msgAt("7", general, "3", "<:pog:123> <:pog:123>", 54), false},
		{msgAt("8", general, "4", "too short", 53), false},
		{msgAt("11", general, "4", "too cool lol", 48), false},
		{msgAt("12", general, "4", "good good goood", 47), false},
		{msgAt("13", general, "4", "hello hello everyone", 46), false},
		{bot, false},
		{msgAt("10", general, "5", "i opted out of recaps and should stay out", 49), false},
	} {
		got := sift([]message{c.m}, []string{"5"})
		if (len(got) == 1) != c.keep {
			t.Errorf("%q: kept %v, want %v", c.m.text, len(got) == 1, c.keep)
		}
	}
}

// An answer from someone else keeps what it answers, and a repeat is
// dropped.
func TestSiftCountsRepliesAndDropsRepeats(t *testing.T) {
	q := msgAt("1", general, "1", "ok", 60)
	a := msgAt("2", general, "2", "yes it is out now", 59)
	a.replyTo = "1"
	// An "ok" back to your own message is still noise, and no answer.
	self := msgAt("3", general, "1", "ok", 58)
	self.replyTo = "1"
	dup := msgAt("4", general, "2", "yes it is out now", 57)
	got := sift([]message{q, a, self, dup}, nil)
	var ids []string
	for _, m := range got {
		ids = append(ids, m.id)
	}
	if !slices.Equal(ids, []string{"1", "2"}) {
		t.Fatalf("kept %v", ids)
	}
	if got[0].replies != 1 {
		t.Fatalf("a reply to yourself counted: %d", got[0].replies)
	}
	if score(got[0]) <= score(message{words: 1}) {
		t.Fatal("an answered message scored no higher")
	}
}

func TestSquash(t *testing.T) {
	for in, want := range map[string]string{"lolll": "lol", "hahahaha": "haha", "sooo": "so", "okay": "okay"} {
		if got := squash(in, 1); got != want {
			t.Errorf("squash(%q) = %q, want %q", in, got, want)
		}
	}
}

// conv is a conversation of n messages by people, at minutes ago.
func conv(channel string, minutes, people int) []message {
	var out []message
	for i := range 4 {
		m := msgAt(fmt.Sprintf("%s-%d-%d", channel, minutes, i), channel, fmt.Sprint(i%people+1), "a real sentence about the thing that happened", minutes-i)
		m.words, m.score = 8, 1
		out = append(out, m)
	}
	return out
}

// Twelve hours when they hold enough, a day otherwise; the tier follows how
// many conversations had substance.
func TestTheWindowAndTierFollowWhatHappened(t *testing.T) {
	var busyDay []message
	for i := range 5 {
		busyDay = append(busyDay, conv(general, 60+i*120, 3)...)
	}
	if p := choose(busyDay, now); p.window != shortWindow || p.tier.name != "normal" || len(p.clusters) != 5 {
		t.Fatalf("busy: %v %s %d", p.window, p.tier.name, len(p.clusters))
	}
	slow := append(conv(general, 60, 2), conv(art, 20*60, 2)...)
	if p := choose(slow, now); p.window != longWindow || p.tier.name != "light" || len(p.clusters) != 2 {
		t.Fatalf("slow: %v %s %d", p.window, p.tier.name, len(p.clusters))
	}
	alone := conv(general, 60, 1)
	if p := choose(alone, now); p.tier != quiet {
		t.Fatalf("one person talking to themselves is %s", p.tier.name)
	}
	for n, want := range map[int]string{0: "quiet", 1: "light", 3: "light", 4: "normal", 8: "normal", 9: "busy"} {
		if got := tierFor(n, 20).name; got != want {
			t.Errorf("tierFor(%d) = %s, want %s", n, got, want)
		}
	}
	// One channel busy all day is one conversation by the clock, and a busy
	// day: in production it was "light", and the model saw 80 of 1,200.
	for kept, want := range map[int]string{0: "light", 101: "normal", 401: "busy"} {
		if got := tierFor(1, kept).name; got != want {
			t.Errorf("tierFor(1, %d) = %s, want %s", kept, got, want)
		}
	}
}

// One heavily reacted message is a moment on its own.
func TestAMomentStandsAlone(t *testing.T) {
	m := msgAt("1", general, "1", "we hit ten thousand members today", 60)
	m.reactions, m.score = 40, 10
	if p := choose([]message{m}, now); len(p.clusters) != 1 {
		t.Fatal("the moment was lost")
	}
}

// Packing stays inside the tier's room, heaviest first, and gives aliases
// only to what it sent.
func TestPackStaysInItsRoom(t *testing.T) {
	var ms []message
	for c := range 12 {
		ch := fmt.Sprint(500 + c)
		for i := range 40 {
			m := msgAt(fmt.Sprintf("%d-%d", c, i), ch, fmt.Sprint(i%4+1), strings.Repeat("words about it {u1} ", 20), 600-i*2)
			m.words, m.score = 60, float64(c+1)
			ms = append(ms, m)
		}
	}
	p := choose(ms, now)
	if p.tier.name != "busy" {
		t.Fatalf("tier %s", p.tier.name)
	}
	pk := pack(p, map[string]string{"511": "heaviest"}, nil, nil)
	if len(pk.text) > p.tier.chars+500 {
		t.Fatalf("packed %d chars into %d", len(pk.text), p.tier.chars)
	}
	if !strings.Contains(pk.text, "#heaviest") || strings.Contains(pk.text, "{u1}") {
		t.Fatalf("heaviest first, and no braces from members:\n%.600s", pk.text)
	}
	if len(pk.refs) == 0 || pk.sent < len(pk.refs) || len(pk.users) != 4 {
		t.Fatalf("refs %d sent %d users %d", len(pk.refs), pk.sent, len(pk.users))
	}
}

// One author's run folds into one line.
func TestARunFoldsIntoOneLine(t *testing.T) {
	a := msgAt("1", general, "1", "first part of a thought", 10)
	b := msgAt("2", general, "1", "and the second part", 9)
	c := msgAt("3", general, "2", "a reply from someone else", 8)
	lines := pick([]message{a, b, c}, 1000, func(s string) int { return len(s) })
	if len(lines) != 2 || lines[0].text != "first part of a thought / and the second part" || lines[0].count != 2 {
		t.Fatalf("%+v", lines)
	}
	if got := pick([]message{a, b, c}, 10, func(s string) int { return len(s) }); len(got) != 0 {
		t.Fatalf("no room still picked %d", len(got))
	}
}

func packedFor() packed {
	return packed{
		users: map[string]string{"u1": "11", "u2": "12"},
		refs:  map[string]message{"m1": {id: "21", channelID: general}, "m2": {id: "22", channelID: art}},
		// u1 wrote m1, and u2 m2.
		grounds: map[string][]string{"m1": {"11"}, "m2": {"12"}},
	}
}

func answerJSON(headline string, hs ...map[string]any) string {
	b, _ := json.Marshal(map[string]any{"headline": headline, "highlights": hs})
	return string(b)
}

// What the model made up is dropped; what it wrote is made safe to post.
func TestParseDropsWhatWasMadeUp(t *testing.T) {
	pk := packedFor()
	text := answerJSON("the day in brief",
		map[string]any{"title": "kept", "body": "{u1} and {u7} talked (m1, m2) about [a link](https://x.y) and @everyone <@999> <:pog:5> http://evil.example/x", "refs": []string{"m2", "{m1}", "m9", "m2"}},
		map[string]any{"title": "no refs", "body": "made up", "refs": []string{"m9"}},
		map[string]any{"title": "", "body": "no title", "refs": []string{"m1"}},
		map[string]any{"title": "the m4 rifle", "body": "u1 liked it, u2 did not", "refs": []string{"m1"}},
	)
	r, err := parse(text, pk, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(r.highlights) != 2 {
		t.Fatalf("%+v", r.highlights)
	}
	h := r.highlights[0]
	if h.body != "<@11> and someone talked about a link and everyone" {
		t.Errorf("body %q", h.body)
	}
	if len(h.links) != 2 || h.links[0].id != "22" || h.links[1].id != "21" {
		t.Errorf("links %+v", h.links)
	}
	// Bare, a person is still named, where the refs show them; u2 wrote
	// none of them, so is not tied to it.
	if r.highlights[1].title != "the m4 rifle" || r.highlights[1].body != "<@11> liked it, someone did not" {
		t.Errorf("%+v", r.highlights[1])
	}
	if r, _ := parse(text, pk, 1); len(r.highlights) != 1 {
		t.Error("the limit was not held")
	}
	if _, err := parse("not json", pk, 3); err == nil {
		t.Error("garbage parsed")
	}
	if _, err := parse(answerJSON(""), pk, 3); !errors.Is(err, errEmpty) {
		t.Errorf("no headline: %v", err)
	}
}

func TestTidyClipsAndStraightens(t *testing.T) {
	got := tidy("a \u201cquote\u201d \u2014 then\u2026 "+strings.Repeat("x", 200), packedFor(), everyone, 40)
	if !strings.HasPrefix(got, `a "quote", then... x`) || len([]rune(got)) > 40 || !strings.HasSuffix(got, "...") {
		t.Fatalf("%q", got)
	}
}

// A line aimod would not post is dropped; a recap left with nothing says
// it was a quiet one.
func TestPublishableDropsWhatAimodWouldNotPost(t *testing.T) {
	r := newRig(t)
	rc, err := r.p.publishable(t.Context(), guild, recap{headline: "fine", highlights: []highlight{
		{title: "ok", body: "fine"}, {title: "bad", body: "badword here"},
	}})
	if err != nil || len(rc.highlights) != 1 || rc.highlights[0].title != "ok" {
		t.Fatalf("%+v %v", rc, err)
	}
}

// What a run costs adds up on the panel.
func TestThePanelShowsWhatRecapsCost(t *testing.T) {
	r := newRig(t)
	r.store.runs = []Run{
		{MessageID: "1", CreatedAt: now.Add(-time.Hour), Cost: 0.01, WindowHours: 24, Tier: "normal"},
		{CreatedAt: now.Add(-2 * time.Hour), Cost: 0.002},
		{MessageID: "2", CreatedAt: now.Add(-10 * 24 * time.Hour), Cost: 0.03},
	}
	ix, _ := paneltest.IxCommand(t, op, "recap", nil)
	text := paneltest.IxTexts(r.p.panel(t.Context(), ix, ""))
	for _, want := range []string{"24 hours, normal, $0.0100", "$0.0120 · 1 posted · 2 calls", "$0.0420 · 2 posted · 3 calls", "per call", "$0.0140", "$0.50 of $2.00", "$1.60 all ai"} {
		if !strings.Contains(text, want) {
			t.Errorf("panel is missing %q:\n%s", want, text)
		}
	}
	r.engine.noKey, r.p.scanning = true, false
	if pn := r.p.panel(t.Context(), ix, ""); pn.Color != core.ColorWarning || !strings.Contains(paneltest.IxTexts(pn), "message content intent is off") {
		t.Error("no key and no reading look fine")
	}
	r.store.err = errors.New("down")
	if pn := r.p.panel(t.Context(), ix, ""); pn.Color != core.ColorError {
		t.Error("unreadable settings look fine")
	}
}

func TestEveryControlAnswersAndSaves(t *testing.T) {
	r := newRig(t)
	r.store.cfg = Config{FreshMinutes: 60, ExemptChannelIDs: []string{"301"}}
	click := func(id string) {
		t.Helper()
		ix, w := paneltest.IxClick(t, op, id, nil)
		r.p.handlePanelSet(t.Context(), ix, id)
		if !w.Answered() {
			t.Errorf("%s unanswered", id)
		}
	}
	click(panelSet + "on")
	if !r.store.cfg.Enabled {
		t.Error("not on")
	}
	click(panelSet + "off")
	if r.store.cfg.Enabled {
		t.Error("not off")
	}
	click(panelSet + "gone")
	click(panelSet + "focus")

	ix, _ := paneltest.IxCommand(t, op, "recap", nil)
	pn := r.p.panel(t.Context(), ix, "")
	pick, _ := paneltest.IxComponent(t, op, panelSet+"exempt", 8, &pn, "302")
	r.p.handlePanelSet(t.Context(), pick, panelSet+"exempt")
	if !slices.Equal(r.store.cfg.ExemptChannelIDs, []string{"302"}) {
		t.Errorf("exempt %v", r.store.cfg.ExemptChannelIDs)
	}
	fresh, _ := paneltest.IxPick(t, op, panelSet+"fresh", &pn, "180")
	r.p.handlePanelSet(t.Context(), fresh, panelSet+"fresh")
	if r.store.cfg.FreshMinutes != 180 {
		t.Errorf("fresh %d", r.store.cfg.FreshMinutes)
	}
	bad, _ := paneltest.IxPick(t, op, panelSet+"fresh", &pn, "7")
	r.p.handlePanelSet(t.Context(), bad, panelSet+"fresh")
	if r.store.cfg.FreshMinutes != 180 {
		t.Error("an offered-nowhere value was saved")
	}

	form, w := paneltest.IxSubmit(t, op, formFocus, map[string]string{"focus": "  game   patches\nand art  "})
	r.p.handleFocusForm(t.Context(), form, formFocus)
	if r.store.cfg.Focus != "game patches and art" || !w.Answered() {
		t.Errorf("focus %q", r.store.cfg.Focus)
	}
	long, _ := paneltest.IxSubmit(t, op, formFocus, map[string]string{"focus": strings.Repeat("x", focusMax+1)})
	r.p.handleFocusForm(t.Context(), long, formFocus)
	if r.store.cfg.Focus != "game patches and art" {
		t.Error("an overlong focus was saved")
	}
	for _, want := range []string{"recaps.enabled_set|off|on", "recaps.enabled_set|on|off", "recaps.channel_exempted||<#302>",
		"recaps.channel_included||<#301>", "recaps.fresh_set|1 hour|3 hours", `recaps.focus_set|""|"game patches and art"`} {
		if !strings.Contains(r.audit.all(), want) {
			t.Errorf("no audit of %s in\n%s", want, r.audit.all())
		}
	}
	if freshName(15) != "15 minutes" || len(freshPicker(45, false).Options) != len(freshChoices)+1 {
		t.Error("an unlisted fresh window is not shown")
	}

	r.store.err = errors.New("down")
	click(panelSet + "on")
	click(panelSet + "focus")
	r.p.handlePanelSet(t.Context(), fresh, panelSet+"fresh")
	r.p.handleFocusForm(t.Context(), form, formFocus)
	pick, _ = paneltest.IxComponent(t, op, panelSet+"exempt", 8, &pn, "303")
	r.p.handlePanelSet(t.Context(), pick, panelSet+"exempt")
}

func TestOptOutIsYourOwn(t *testing.T) {
	r := newRig(t)
	for _, on := range []bool{true, false} {
		ix, w := paneltest.IxCommand(t, member, "recap", func(p map[string]any) {
			p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "opt-out", "type": 1,
				"options": []any{map[string]any{"name": "enabled", "type": 5, "value": on}}}}
		})
		r.p.handleOptOut(t.Context(), ix)
		if slices.Contains(r.store.cfg.OptOutUserIDs, member) != on || !w.Answered() {
			t.Fatalf("opt-out %v: %v", on, r.store.cfg.OptOutUserIDs)
		}
	}
	r.store.err = errors.New("down")
	ix, w := paneltest.IxCommand(t, member, "recap", func(p map[string]any) {
		p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "opt-out", "type": 1,
			"options": []any{map[string]any{"name": "enabled", "type": 5, "value": true}}}}
	})
	r.p.handleOptOut(t.Context(), ix)
	if !strings.Contains(w.All(), "could not save") {
		t.Fatal(w.All())
	}
}

func TestInitRegistersAFullyWiredCommandTree(t *testing.T) {
	r := newRig(t)
	if err := r.p.commands.Finalize(); err != nil {
		t.Fatal(err)
	}
	if err := r.p.Start(t.Context()); err != nil || r.p.Name() != "recaps" || r.p.Help().Title == "" {
		t.Error("not a plugin")
	}
	if r.p.Perms(guild) == 0 {
		t.Error("an enabled guild asks for nothing")
	}
	r.store.cfg.Enabled = false
	if r.p.Perms(guild) != 0 {
		t.Error("an off guild asks for permissions")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if err := r.p.Shutdown(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestCountAndDollars(t *testing.T) {
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := count(n); got != want {
			t.Errorf("count(%d) = %s", n, got)
		}
	}
	if dollars(0.00421) != "$0.0042" {
		t.Error(dollars(0.00421))
	}
}

// A busy recap stays inside Discord's limit by whole highlights, each with
// its jump link.
func TestALongRecapKeepsWholeHighlights(t *testing.T) {
	r := newRig(t)
	o := outcome{plan: plan{window: longWindow, tier: busy}, recap: recap{headline: "a lot happened"}}
	for i := range 10 {
		o.recap.highlights = append(o.recap.highlights, highlight{
			title: fmt.Sprintf("topic %d", i), body: strings.Repeat("words ", 115),
			links: []message{{id: "21", channelID: general}, {id: "22", channelID: general}},
		})
	}
	e := r.p.embed(t.Context(), guild, o)
	if len(e.Description) > descriptionRoom || !strings.HasSuffix(e.Description, "/300/21)") || strings.Contains(e.Description, "truncated") {
		t.Fatalf("%d chars, ends %q", len(e.Description), e.Description[len(e.Description)-40:])
	}
	if !strings.Contains(e.Footer.Text, "busy") {
		t.Fatal(e.Footer.Text)
	}
}

// Mentions go to the model as aliases, never IDs; channels by name.
func TestPackSendsNoIDs(t *testing.T) {
	a := msgAt("1", general, "1", "<@2002> your build is up in <#300> <@&5> <:pog:123>", 10)
	a.mentions = map[string]string{"2002": "builder"}
	b := msgAt("2", general, "3", "<@9999> and <@!2002> thanks a lot for that", 9)
	c := msgAt("3", general, "4", "it works on my machine now, thanks everyone", 8)
	for _, m := range []*message{&a, &b, &c} {
		m.words, m.score = 8, 1
	}
	p := planFor([]message{a, b, c}, longWindow)
	pk := pack(p, map[string]string{general: "general"}, []string{"7777"}, nil)
	if strings.ContainsAny(pk.text, "<>") || strings.Contains(pk.text, "2002") || strings.Contains(pk.text, "9999") {
		t.Fatalf("IDs reached the model:\n%s", pk.text)
	}
	if !strings.Contains(pk.text, "people: user1, builder,") || !strings.Contains(pk.text, "#general @role :pog:") || !strings.Contains(pk.text, "someone and builder") {
		t.Fatalf("%s", pk.text)
	}
}

func TestTidyDropsEmoji(t *testing.T) {
	if got := tidy("patch day \U0001F525\U0001F525 ❤️ done", packedFor(), everyone, 100); got != "patch day done" {
		t.Fatalf("%q", got)
	}
}

// A repeat somebody answered, or a second wordless post, is no repeat.
func TestRepeatsTheRoomTookUpStay(t *testing.T) {
	a := msgAt("1", general, "1", "", 10)
	a.attachments = 1
	b := msgAt("2", general, "1", "", 9)
	b.attachments = 1
	c := msgAt("3", general, "2", "where is that from, it looks great", 8)
	c.replyTo = "2"
	got := sift([]message{a, b, c}, nil)
	if len(got) != 2 || got[0].id != "2" {
		t.Fatalf("%+v", got)
	}
}

// everyone lets any listed person be named, for tests about other things.
var everyone = map[string]bool{"11": true, "12": true}
