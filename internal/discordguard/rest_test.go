package discordguard

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// wire records what reaches Discord and answers every request with body,
// under status if one is set.
type wire struct {
	mu       sync.Mutex
	requests []string
	body     string
	status   int
}

func (w *wire) RoundTrip(r *http.Request) (*http.Response, error) {
	var b []byte
	if r.Body != nil {
		b, _ = io.ReadAll(r.Body)
	}
	w.mu.Lock()
	w.requests = append(w.requests, r.Method+" "+r.URL.String()+" "+string(b))
	status := w.status
	w.mu.Unlock()
	if status == 0 {
		status = http.StatusOK
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(w.body)),
		Header: http.Header{"Content-Type": []string{"application/json"}}, Request: r}, nil
}

func restGuard(gate GuildGate, body string) (*Guard, *wire) {
	w := &wire{body: body}
	g := New(rest.New(rest.NewClient("t", rest.WithHTTPClient(&http.Client{Transport: w}))), gate, testLogger(), false)
	return g, w
}

// A reposted member's text pings nobody, whatever the caller asked for.
func TestWebhookPostsPingNobody(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{"id":"9","channel_id":"2","content":"x","author":{"id":"3","username":"u"}}`)
	id, err := g.For("100").CreateWebhookMessage(5, "tok", 7, discord.WebhookMessageCreate{
		Content: "@everyone hi", AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{discord.AllowedMentionTypeEveryone}},
	}, true)
	if err != nil || id == nil || id.ID != 9 {
		t.Fatalf("posted %+v, err %v", id, err)
	}
	if len(w.requests) != 1 || !strings.Contains(w.requests[0], `"allowed_mentions":{"parse":[],`) ||
		!strings.Contains(w.requests[0], "/webhooks/5/tok") || !strings.Contains(w.requests[0], "wait=true") || !strings.Contains(w.requests[0], "thread_id=7") {
		t.Fatalf("sent %v", w.requests)
	}
}

// A paused guild's writes never reach Discord; its reads still do.
func TestPausedWritesStayHome(t *testing.T) {
	g, w := restGuard(fakeGate{paused: map[string]bool{"100": true}}, `[]`)
	ops := g.For("100")
	if err := ops.DeleteMessage(2, 3); !Skipped(err) {
		t.Fatalf("a paused delete returned %v", err)
	}
	until := time.Now().Add(time.Hour)
	if err := ops.TimeoutMember(100, 3, &until); !Skipped(err) {
		t.Fatalf("a paused timeout returned %v", err)
	}
	if len(w.requests) != 0 {
		t.Fatalf("paused writes reached Discord: %v", w.requests)
	}
	if _, err := ops.GetMessages(2, 0, 10); err != nil || len(w.requests) != 1 {
		t.Fatalf("a read was refused: %v %v", err, w.requests)
	}
}

// Lifting a timeout sends null, which is what clears it.
func TestTimeoutNilLiftsIt(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{"user":{"id":"3","username":"u"},"roles":[],"joined_at":"2026-01-01T00:00:00Z"}`)
	if err := g.For("100").TimeoutMember(100, 3, nil); err != nil {
		t.Fatal(err)
	}
	if len(w.requests) != 1 || !strings.Contains(w.requests[0], `"communication_disabled_until":null`) {
		t.Fatalf("sent %v", w.requests)
	}
}

// ID 0, a stored ID that was not a snowflake, is refused before anything is sent.
func TestUnparseableIDsAreRefused(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{}`)
	if err := g.For("100").DeleteMessage(0, 3); err == nil || len(w.requests) != 0 {
		t.Fatalf("err %v, sent %v", err, w.requests)
	}
}

// An empty overwrite list is sent as one, which is what clears a channel's
// overwrites. Left out, Discord keeps the old ones: that is how a revealed
// rotation channel once stayed hidden from everybody.
func TestEmptyOverwritesAreSent(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{"id":"2","type":0,"guild_id":"100","name":"general"}`)
	none := []discord.PermissionOverwrite{}
	if _, err := g.For("100").UpdateChannel(2, discord.GuildTextChannelUpdate{PermissionOverwrites: &none}); err != nil {
		t.Fatal(err)
	}
	if len(w.requests) != 1 || !strings.Contains(w.requests[0], `"permission_overwrites":[]`) {
		t.Fatalf("sent %v", w.requests)
	}
}

// Disconnecting sends channel_id null, the one value disgo's MemberUpdate
// cannot carry.
func TestDisconnectSendsNull(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{"user":{"id":"3","username":"u"},"roles":[],"joined_at":"2026-01-01T00:00:00Z"}`)
	if err := g.For("100").DisconnectMember(100, 3); err != nil {
		t.Fatal(err)
	}
	if len(w.requests) != 1 || !strings.Contains(w.requests[0], `PATCH`) || !strings.Contains(w.requests[0], `{"channel_id":null}`) {
		t.Fatalf("sent %v", w.requests)
	}
}

// noteJournal keeps what each Begin was told.
type noteJournal struct{ details []string }

func (j *noteJournal) Begin(_ context.Context, _, op, target, detail string) (int64, error) {
	j.details = append(j.details, op+" "+target+" "+detail)
	return int64(len(j.details)), nil
}
func (j *noteJournal) Finish(context.Context, int64, error) error                { return nil }
func (j *noteJournal) PruneBefore(context.Context, time.Time) (int64, error) { return 0, nil }

// The journal says what an overwrite was for and what it set, not only that
// a channel's permissions were touched.
func TestJournalRecordsWhatAnOverwriteSet(t *testing.T) {
	g, _ := restGuard(fakeGate{}, `{}`)
	j := &noteJournal{}
	g.WithJournal(j)
	ops := g.For("100")
	allow, deny := discord.Permissions(0), discord.PermissionViewChannel
	if err := ops.UpdatePermissionOverwrite(2, 7, discord.MemberPermissionOverwriteUpdate{Allow: &allow, Deny: &deny}); err != nil {
		t.Fatal(err)
	}
	if err := ops.DeletePermissionOverwrite(2, 7); err != nil {
		t.Fatal(err)
	}
	if len(j.details) != 2 || !strings.Contains(j.details[0], `for=7 {"type":1,"allow":"0","deny":"1024"}`) || j.details[1] != "channel.permissions 2 delete for=7" {
		t.Fatalf("journal got %q", j.details)
	}
}

// A reaction's emoji reaches Discord as one path segment, keycaps and
// custom emoji included, and a role menu's picks never touch the budget
// jail and grants share.
func TestReactionsAndPicks(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{}`)
	ops := g.For("100")
	for _, e := range []string{"#️⃣", "crow:123456789012345678"} {
		if err := ops.AddReaction(2, 3, e); err != nil {
			t.Fatal(err)
		}
	}
	if err := ops.RemoveUserReaction(2, 3, "🦉", 4); err != nil {
		t.Fatal(err)
	}
	all := strings.Join(w.requests, "\n")
	for _, want := range []string{"/channels/2/messages/3/reactions/%23%EF%B8%8F%E2%83%A3/@me", "/reactions/crow:123456789012345678/@me", "/reactions/%F0%9F%A6%89/4"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %s in\n%s", want, all)
		}
	}
	for range opCaps[opMemberRoleAdd] + 1 {
		if err := ops.AddPickedRole(100, 4, 5); err != nil {
			t.Fatalf("picks share jail's budget: %v", err)
		}
	}
	if err := ops.AddMemberRole(100, 4, 5); err != nil {
		t.Fatalf("picks used up jail's budget: %v", err)
	}
}

// The newcomer nudge pings the members it names and nobody else.
func TestMentioningPingsOnlyWhoItNames(t *testing.T) {
	g, w := restGuard(fakeGate{}, `{"id":"9","channel_id":"2","content":"x","author":{"id":"3","username":"u"}}`)
	_, err := g.For("100").CreateMessageMentioning(2, discord.MessageCreate{Content: "<@4> @everyone",
		AllowedMentions: &discord.AllowedMentions{Parse: []discord.AllowedMentionType{discord.AllowedMentionTypeEveryone, discord.AllowedMentionTypeRoles}}}, []snowflake.ID{4})
	if err != nil || len(w.requests) != 1 || !strings.Contains(w.requests[0], `"allowed_mentions":{"parse":[],"roles":null,"users":["4"]`) {
		t.Fatalf("%v %v", err, w.requests)
	}
}
