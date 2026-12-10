package recaps

import (
	"fmt"
	"strings"
	"testing"
)

// People go by their names: lowercased, letters and digits, unique, never
// a ref or a word the prompt means something by.
func TestNameAlias(t *testing.T) {
	taken := map[string]string{}
	for _, c := range []struct{ name, want string }{
		{"Steve!", "steve"},
		{"steve", "steve2"},
		{"Кирилл", "кирилл"},
		{"🥝", "u4"},
		{"m12", "u5"},
		{"Someone", "u6"},
		{"averyveryverylongdisplayname", "averyveryverylon"},
	} {
		got := nameAlias(c.name, taken, len(taken)+1)
		if got != c.want {
			t.Errorf("%q: %q, want %q", c.name, got, c.want)
		}
		taken[got] = "id"
	}
}

// Messages left out between two lines are marked, so they aren't read as
// one exchange; a line is written as its author's name.
func TestPackMarksWhatIsNotShown(t *testing.T) {
	var ms []message
	for i := range 12 {
		m := msgAt(fmt.Sprint(i+1), general, fmt.Sprint(i%3+1), strings.Repeat("filler words here ", 4), 60-i)
		m.words, m.score = 8, 0
		if i == 0 || i == 11 {
			m.score, m.text = 9, fmt.Sprintf("the line that matters number %d", i)
		}
		ms = append(ms, m)
	}
	p := planFor(ms, longWindow)
	p.tier.chars = 400
	pk := pack(p, map[string]string{general: "general"}, nil, nil)
	if !strings.Contains(pk.text, " not shown)\nm3 user3: the line that matters number 11") {
		t.Fatalf("%s", pk.text)
	}
}

// The check sees each highlight with what it cites and the lines around
// it, and what it sends back is what is posted; a check that fails leaves
// the answer as written.
func TestTheCheckCorrectsTheAnswer(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = answerJSON("a patch argument",
		map[string]any{"title": "the patch", "body": "{user3} announced a hotfix", "refs": []string{"m4"}})
	fixed := answerJSON("a patch argument",
		map[string]any{"title": "the patch", "body": "{user1} said a hotfix lands on friday", "refs": []string{"m4"}})
	r.engine.checked = &fixed
	w := r.show(t, member)
	if len(r.engine.checks) != 1 {
		t.Fatalf("checked %d times", len(r.engine.checks))
	}
	q := r.engine.checks[0].User
	for _, want := range []string{"body: {user3} announced a hotfix", "refs: m4", "m2 user2:", "m4 user1: fair, they said a hotfix"} {
		if !strings.Contains(q, want) {
			t.Errorf("the check was not shown %q:\n%s", want, q)
		}
	}
	if body := w.All(); !strings.Contains(body, "said a hotfix lands on friday") || strings.Contains(body, "announced") {
		t.Fatalf("the checked answer was not posted:\n%s", body)
	}
	if !strings.Contains(r.audit.all(), `check="rewrote 1 of 1, dropped 0"`) {
		t.Errorf("the audit does not say what the check did: %s", r.audit.all())
	}
	if len(r.store.runs) != 1 || r.store.runs[0].Cost != 2*r.engine.cost {
		t.Errorf("the check's cost was not booked: %+v", r.store.runs)
	}

	// Failed or unreadable, the answer stands.
	for _, checked := range []*string{nil, new("not json")} {
		r := newRig(t)
		publicGuild(r)
		r.talk(conversation(general, 30, "season")...)
		r.engine.out = answerJSON("a patch argument",
			map[string]any{"title": "the patch", "body": "{user1} said a hotfix lands", "refs": []string{"m4"}})
		r.engine.checked = checked
		if body := r.show(t, member).All(); !strings.Contains(body, "said a hotfix lands") {
			t.Fatalf("the answer was lost:\n%s", body)
		}
		if !strings.Contains(r.audit.all(), `check="not run"`) {
			t.Errorf("%s", r.audit.all())
		}
	}
}

// A check that leaves nothing of a busy answer is a failed recap, never a
// quiet day.
func TestACheckThatDropsEverythingIsNoQuietDay(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = good("m1")
	none := answerJSON("nothing happened")
	r.engine.checked = &none
	if body := r.show(t, member).All(); !strings.Contains(body, "no recap") {
		t.Fatalf("%s", body)
	}
}

// A bare name is a person under the same check, unless it is also an
// English word; runs of people the refs don't show are others; a clip ends
// at a sentence.
func TestBareNamesAreCheckedToo(t *testing.T) {
	pk := packed{users: map[string]string{"munki": "11", "zoe": "12", "post": "13", "ket": "14", "baka": "15", "sun": "16"}}
	named := map[string]bool{"11": true}
	got := tidy("munki asked zoe, ket and baka about the post under the sun. Munki left", pk, named, 200)
	if got != "<@11> asked others about the post under the sun. <@11> left" {
		t.Fatalf("%q", got)
	}
	long := "first sentence here is long enough to keep. second one runs on and on past the end"
	if got := tidy(long, pk, named, 60); got != "first sentence here is long enough to keep." {
		t.Fatalf("%q", got)
	}
}

// The legend names someone as shown and by username, where those differ
// from their alias.
func TestTheLegendCarriesUsernames(t *testing.T) {
	a := msgAt("1", general, "1", "who is around tonight for a game", 30)
	a.author, a.handle = "Justitsministeriet", "wjlliam"
	b := msgAt("2", general, "2", "i am, william, give me ten minutes", 29)
	c := msgAt("3", general, "1", "great, see you in the lobby then", 28)
	for _, m := range []*message{&a, &b, &c} {
		m.words, m.score = 8, 1
	}
	pk := pack(planFor([]message{a, b, c}, longWindow), nil, nil, nil)
	if !strings.Contains(pk.text, "people: justitsministeri (Justitsministeriet, wjlliam), user2") {
		t.Fatalf("%s", pk.text)
	}
}

// A ref is read however a model writes it.
func TestRefOf(t *testing.T) {
	for in, want := range map[string]string{"m12": "m12", "{m12}": "m12", "M12 steve": "m12", "[m3]": "m3", "7": "m7", "steve": ""} {
		if got := refOf(in); got != want {
			t.Errorf("%q: %q, want %q", in, got, want)
		}
	}
}

// Someone a highlight names without citing is named plainly if they took
// part in its conversation, and "someone" only if not; the headline names
// everyone plainly. A name holding another's alias is not read again.
func TestPeopleNearButUncitedAreNamedPlainly(t *testing.T) {
	pk := packed{
		users: map[string]string{"watts": "11", "baile": "12", "kelly": "13", "zed": "14"},
		names: map[string]string{"11": "watts", "12": "baile", "13": "Kelly *Jean* zed", "14": "zed"},
	}
	named, near := map[string]bool{"11": true}, map[string]bool{"11": true, "12": true, "13": true}
	got := tidyFor("{watts} shared baile's stream and {kelly} said no. {zed} too", pk, named, near, false, 200)
	if got != `<@11> shared baile's stream and Kelly \*Jean\* zed said no. someone too` {
		t.Fatalf("%q", got)
	}
	if got := tidyFor("{watts} and {baile} argued", pk, named, near, true, 200); got != "watts and baile argued" {
		t.Fatalf("headline %q", got)
	}
}

// A check that kept highlights but no headline takes the first one's title:
// the writer's headline may be about a highlight the check dropped.
func TestACheckWithNoHeadlineTakesATitle(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.out = answerJSON("the writer's headline",
		map[string]any{"title": "the patch", "body": "{user3} announced a hotfix", "refs": []string{"m4"}})
	fixed := answerJSON("", map[string]any{"title": "the patch", "body": "{user1} said a hotfix lands on friday", "refs": []string{"m4"}})
	r.engine.checked = &fixed
	body := r.show(t, member).All()
	if strings.Contains(body, "the writer's headline") || !strings.Contains(body, `"the patch\n\n**the patch**`) || !strings.Contains(body, "lands on friday") {
		t.Fatalf("%s", body)
	}
	if !strings.Contains(r.engine.checks[0].User, "people: user1") {
		t.Errorf("the check was not told who is who:\n%s", r.engine.checks[0].User)
	}
}
