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
	pk := pack(p, map[string]string{general: "general"}, nil)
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
