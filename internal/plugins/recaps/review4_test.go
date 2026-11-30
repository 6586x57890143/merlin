package recaps

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core/paneltest"
	"github.com/6586x57890143/merlin/internal/voice"
)

// A recap that failed doesn't cost its asker their turn.
func TestAFailedRecapLeavesTheAskerFree(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.err, r.engine.cost = errors.New("gateway down"), 0
	r.show(t, member)
	r.engine.err, r.engine.out = nil, good("m1")
	r.show(t, member)
	if r.engine.asked() != 2 {
		t.Fatalf("asked %d: the failure counted as a turn", r.engine.asked())
	}
}

// A channel merlin may not read is no failed read: a quiet day is still quiet.
func TestAChannelMerlinCantReadIsNotAFailure(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.channels = append(r.history.channels, channel("350", discord.ChannelTypeGuildText, "", now.Add(-time.Minute)))
	r.talk(say("350", "1", "gm", 30, 0))
	r.history.pageErrs = map[snowflake.ID]error{snowflake.MustParse(general): &rest.Error{Response: &http.Response{StatusCode: http.StatusForbidden}, Code: rest.JSONErrorCodeMissingAccess}}
	w := r.show(t, member)
	if !strings.Contains(w.All(), "nothing much happened") {
		t.Fatal(w.All())
	}
}

// With no budget, the day isn't read at all.
func TestNoBudgetReadsNothing(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.noKey = true
	w := r.show(t, member)
	if r.history.read(general) || !strings.Contains(w.All(), `"flags":64`) {
		t.Fatalf("read %v: %s", r.history.asked, w.All())
	}
}

// Shutting down says so, not that one is on its way.
func TestClosingIsNotWriting(t *testing.T) {
	r := newRig(t)
	if r.p.claim(guild) != "" || r.p.claim(guild) != voice.KeyRecapWriting {
		t.Fatal("a second claim while writing")
	}
	r.p.release(guild)
	_ = r.p.Shutdown(context.Background())
	if r.p.claim(guild) != voice.KeyRecapFailed {
		t.Fatal("a claim during shutdown")
	}
}

// A busy archived thread under a parent quiet for days is still read.
func TestAThreadUnderAQuietParent(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.channels = append(r.history.channels, channel("330", discord.ChannelTypeGuildText, "", now.Add(-72*time.Hour)))
	th := channel("331", discord.ChannelTypeGuildPublicThread, "330", now.Add(-2*time.Hour))
	r.history.archived = append(r.history.archived, th.(discord.GuildThread))
	chans, _, _, err := r.p.channels(context.Background(), guild, general, Config{}, now.Add(-24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range chans {
		if c.ID().String() == "331" {
			return
		}
	}
	t.Fatal("the thread was missed")
}

// Lines are charged what they cost once mentions are names.
func TestPickChargesWhatIsSent(t *testing.T) {
	a := msgAt("1", general, "1", "see <#300> and <#301>", 10)
	long := func(s string) int { return len(s) + 200 }
	if got := pick([]message{a}, 250, long); len(got) != 0 {
		t.Fatal("a line was charged less than it costs")
	}
	_ = paneltest.IxGuild
}
