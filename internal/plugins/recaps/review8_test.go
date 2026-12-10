package recaps

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
)

// A reset between reading the config and stamping wins: the proposal stops.
func TestAResetBeforeTheStampWins(t *testing.T) {
	r := newRig(t)
	read := r.store.cfg
	_ = r.store.ResetNotes(t.Context(), guild, now)
	if took, _ := r.store.Stamp(t.Context(), guild, read, now.Add(time.Minute)); took {
		t.Fatal("a stamp from before a reset took")
	}
}

// A champion that said quiet of its own accord is judged, not replaced.
func TestAQuietChampionIsJudged(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.store.cfg.Notes, r.store.cfg.Candidate = "- old", "- new"
	r.p.coin = func() bool { return false }
	b, _ := json.Marshal(map[string]any{"headline": "nothing much", "highlights": []any{}})
	rival := strings.Replace(good("m3"), "the patch split the room", "the rival highlight", 1)
	r.engine.outs = []string{string(b), rival, verdictJSON("a")}
	r.show(t, member)
	if r.engine.asked() != 3 || r.store.cfg.Notes != "- old" {
		t.Fatalf("asked %d notes %q", r.engine.asked(), r.store.cfg.Notes)
	}
}

// Topics cut for length, or crowded out at the cap, are unknown, not noise.
func TestCutTopicsAreNotNoise(t *testing.T) {
	r := newRig(t)
	a := msgAt("1", general, "1", "short one", 10)
	b := msgAt("2", art, "2", "short two", 9)
	c := msgAt("3", "302", "3", "short three", 8)
	for _, m := range []*message{&a, &b, &c} {
		m.words = 2
	}
	pk := packed{refs: map[string]message{"m1": a, "m2": b, "m3": c}, cluster: map[string]int{"1": 0, "2": 1, "3": 2}}
	posted := recap{highlights: []highlight{{links: []message{a}}}}
	written := recap{highlights: []highlight{{links: []message{a}}, {links: []message{b}}}}
	r.p.teach(context.Background(), guild, pk, posted, written, false)
	if len(r.engine.taught) != 2 || !r.engine.taught["short one"] || r.engine.taught["short three"] {
		t.Fatalf("%+v", r.engine.taught)
	}
	if _, ok := r.engine.taught["short two"]; ok {
		t.Fatal("a topic cut for length was taught")
	}
	r.engine.taught = nil
	r.p.teach(context.Background(), guild, pk, posted, written, true)
	if len(r.engine.taught) != 1 {
		t.Fatalf("at the cap, an unmentioned topic was taught as noise: %+v", r.engine.taught)
	}
}

// A folded run carries what it drew, and is never weak.
func TestAFoldedRunIsNotWeak(t *testing.T) {
	a := msgAt("1", general, "1", "lol", 10)
	b := msgAt("2", general, "1", "wait the patch nerfed the sniper", 9)
	b.reactions = 6
	c := msgAt("3", general, "2", "yes it did, finally", 8)
	d := msgAt("4", general, "3", "about time honestly", 7)
	for _, m := range []*message{&a, &b, &c, &d} {
		m.words, m.score = 6, 1
	}
	pk := pack(planFor([]message{a, b, c, d}, longWindow), nil, nil, nil)
	found := false
	for _, m := range pk.refs {
		if m.id == "1" {
			found = true
			if weak(m) || m.reactions != 6 {
				t.Fatalf("%+v", m)
			}
		}
	}
	if !found {
		t.Fatal("the run was not sent")
	}
}

func TestMarkedLine(t *testing.T) {
	if markedLine("noise", nil) != "nothing marked as noise" || markedLine("noise", []int{0, 2}) != "marked as noise: highlight 1, 3" {
		t.Fatal(markedLine("noise", []int{0, 2}))
	}
}
