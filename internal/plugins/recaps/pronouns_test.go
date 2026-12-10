package recaps

import (
	"errors"
	"strings"
	"testing"

	"github.com/6586x57890143/merlin/internal/core/paneltest"
)

// Pronouns are read from a display name only where it plainly holds a set,
// and are no part of the name.
func TestSplitName(t *testing.T) {
	for _, c := range []struct{ name, bare, set string }{
		{"Sam (she/her)", "Sam", setShe},
		{"Sam [He / Him / His]", "Sam", setHe},
		{"kiwi | they/she", "kiwi", setThey},
		{"she/they kiwi", "kiwi", setShe},
		{"Sam (he/him) B", "Sam B", setHe},
		{"she/her", "she/her", setShe},
		// Not a set: a name that holds the letters, or one word of one.
		{"Sheldon", "Sheldon", ""},
		{"the/them", "the/them", ""},
		{"he who waits", "he who waits", ""},
		{"and/or", "and/or", ""},
		{"Hershey/Himalaya", "Hershey/Himalaya", ""},
		{"he/hims", "he/hims", ""},
	} {
		if bare, set := splitName(c.name); bare != c.bare || set != c.set {
			t.Errorf("%q: %q %q, want %q %q", c.name, bare, set, c.bare, c.set)
		}
	}
}

// chat is three people, the first with a name that states pronouns.
func chat() []message {
	a := msgAt("1", general, "1", "i finished the map for saturday, who wants to try it", 30)
	a.author, a.handle = "Sam (she/her)", "samb99"
	b := msgAt("2", general, "2", "he did great work on that map, try it everyone", 29)
	c := msgAt("3", general, "3", "i will try it tonight with the others from my team", 28)
	ms := []message{a, b, c}
	for i := range ms {
		ms[i].words, ms[i].score = 8, 1
	}
	return ms
}

// What a member set beats their name, their name beats nothing, and a
// lookup that failed knows nobody's: never a guess, and never the name over
// a choice that could not be read.
func TestWhosePronounsAreKnown(t *testing.T) {
	for _, c := range []struct {
		what   string
		stated map[string]string
		want   string
	}{
		{"by name", map[string]string{}, "people: sam [she/her] (samb99), user2, user3\n"},
		{"by choice", map[string]string{"1": setThey, "2": setHe}, "people: sam [they/them] (samb99), user2 [he/him], user3\n"},
		{"name only", map[string]string{"1": nameOnly}, "people: sam [name only] (samb99), user2, user3\n"},
		{"unreadable", nil, "people: sam (samb99), user2, user3\n"},
	} {
		pk := pack(planFor(chat(), longWindow), nil, nil, c.stated)
		if !strings.HasPrefix(pk.text, c.want) {
			t.Errorf("%s: %s", c.what, pk.text)
		}
		if got := pk.shown("1"); got != "Sam" {
			t.Errorf("%s: shown as %q", c.what, got)
		}
	}
}

// The check is told again, at each highlight, what the people it names
// asked for.
func TestTheCheckSeesPronounsWhereTheyAreUsed(t *testing.T) {
	pk := pack(planFor(chat(), longWindow), nil, nil, map[string]string{})
	got, ok := evidence(answerJSON("a map", map[string]any{"title": "the map", "body": "{sam} finished his map and user2 liked it", "refs": []string{"m1"}}), pk)
	if !ok || !strings.Contains(got, "refs: m1\npronouns: sam [she/her], user2 (name or they)\nmessages:\nm1 sam:") {
		t.Fatalf("%s", got)
	}
}

func TestPronounSlips(t *testing.T) {
	pk := packed{
		users:    map[string]string{"sam": "1", "munki": "2", "otto": "3"},
		pronouns: map[string]string{"1": setShe, "3": setHe},
	}
	for _, c := range []struct {
		body string
		want int
	}{
		{"{sam} finished her map", 0},
		{"{sam} finished his map", 1},
		{"munki said he would try it", 1},
		{"{munki} said they would try it", 0},
		{"{munki} showed {otto} his map", 0},
		{"{munki} showed {otto} her map", 1},
		// Somebody else's words, and somebody who isn't a member.
		{`{munki} wrote "he is late again"`, 0},
		{"the mayor said he would resign", 0},
		// The letters, not the word.
		{"{munki} left the theatre there", 0},
	} {
		if got := pronounSlips(answerJSON("a map", map[string]any{"title": "a map", "body": c.body, "refs": []string{"m1"}}), pk); got != c.want {
			t.Errorf("%q: %d, want %d", c.body, got, c.want)
		}
	}
	if got := pronounSlips(answerJSON("munki and his map"), pk); got != 1 {
		t.Errorf("headline: %d", got)
	}
	if got := pronounSlips("not json", pk); got != 0 {
		t.Errorf("unreadable: %d", got)
	}
}

// The check sees the gaps the writer saw, and where one conversation ends
// and the next begins: neighbours by number can be hours apart.
func TestTheCheckSeesGaps(t *testing.T) {
	pk := packed{
		refs:    map[string]message{"m1": {id: "1"}, "m2": {id: "2"}, "m3": {id: "3"}, "m4": {id: "4"}},
		lines:   map[string]string{"m1": "m1 a: one", "m2": "m2 b: two", "m3": "m3 a: three", "m4": "m4 c: elsewhere"},
		cluster: map[string]int{"1": 0, "2": 0, "3": 0, "4": 1},
		gaps:    map[string]int{"m1": 3, "m2": 40},
	}
	got, _ := evidence(answerJSON("h", map[string]any{"title": "t", "body": "b", "refs": []string{"m1", "m4"}}), pk)
	if !strings.HasSuffix(got, "messages:\nm1 a: one\n(40 not shown)\nm2 b: two\nm3 a: three\n...\nm4 c: elsewhere\n") {
		t.Fatalf("%s", got)
	}
}

// A recap is written with what members asked for, says in the audit how
// often it slipped, and is still posted when pronouns can't be read.
func TestARecapUsesStatedPronouns(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.pronouns = map[string]string{"1": setShe}
	r.engine.out = answerJSON("a patch argument", map[string]any{"title": "the patch", "body": "{user1} said his hotfix lands", "refs": []string{"m4"}})
	r.show(t, member)
	if q := r.engine.prompts[0].User; !strings.Contains(q, "user1 [she/her]") {
		t.Fatalf("the writer was not told:\n%s", q)
	}
	if !strings.Contains(r.audit.all(), "pronoun_slips=1") {
		t.Errorf("%s", r.audit.all())
	}

	r = newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.pronounsErr = errors.New("down")
	r.engine.out = good("m1")
	if body := r.show(t, member).All(); strings.Contains(body, "no recap") || !strings.Contains(body, "the patch split the room") {
		t.Fatalf("a recap was lost to a pronoun lookup:\n%s", body)
	}
}

// A member sets their own, privately, and nothing of it reaches the audit.
func TestPronounsAreYourOwnAndUnaudited(t *testing.T) {
	r := newRig(t)
	set := func(v string) string {
		ix, w := paneltest.IxCommand(t, member, "recap", func(p map[string]any) {
			p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "pronouns", "type": 1,
				"options": []any{map[string]any{"name": "use", "type": 3, "value": v}}}}
		})
		r.p.handlePronouns(t.Context(), ix)
		return w.All()
	}
	for _, v := range pronounSets {
		if body := set(v); r.store.pronouns[member] != v || !strings.Contains(body, "everyone who reads them") || !strings.Contains(body, `"flags":64`) {
			t.Fatalf("%s: %v\n%s", v, r.store.pronouns, body)
		}
	}
	if set("anything else"); r.store.pronouns[member] != nameOnly {
		t.Fatalf("free text was stored: %v", r.store.pronouns)
	}
	if body := set(clearPronouns); len(r.store.pronouns) != 0 || !strings.Contains(body, "display name") {
		t.Fatalf("%v\n%s", r.store.pronouns, body)
	}
	if got := r.audit.all(); got != "" {
		t.Errorf("audited: %s", got)
	}
	r.store.err = errors.New("down")
	if body := set(setHe); !strings.Contains(body, "could not save") {
		t.Fatal(body)
	}
}
