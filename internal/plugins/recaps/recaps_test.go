package recaps

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/core/paneltest"
	"github.com/6586x57890143/merlin/internal/voice"
)

const (
	guild   = paneltest.IxGuild
	op      = "900"
	member  = "950"
	general = "300"
	art     = "301"
	staff   = "302"
	left    = "303"
)

var now = time.Date(2026, 11, 30, 18, 0, 0, 0, time.UTC)

// memStore is Store in memory.
type memStore struct {
	mu          sync.Mutex
	cfg         Config
	runs        []Run
	votes       map[string]map[string]vote // message ID -> user ID
	pronouns    map[string]string
	pronounsErr error
	err         error
}

type vote struct {
	useful *bool
	noise  []int
	wrong  []int
	at     time.Time
}

func (s *memStore) Config(context.Context, string) (Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	c := s.cfg
	c.ExemptChannelIDs, c.OptOutUserIDs = slices.Clone(c.ExemptChannelIDs), slices.Clone(c.OptOutUserIDs)
	return c, s.err
}

func (s *memStore) edit(f func(*Config)) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	f(&s.cfg)
	return nil
}

func toggled(list []string, id string, on bool) []string {
	list = slices.DeleteFunc(slices.Clone(list), func(x string) bool { return x == id })
	if on {
		list = append(list, id)
	}
	return list
}

func (s *memStore) SetEnabled(_ context.Context, _ string, on bool) error {
	return s.edit(func(c *Config) { c.Enabled = on })
}
func (s *memStore) SetExempt(_ context.Context, _, id string, on bool) error {
	return s.edit(func(c *Config) { c.ExemptChannelIDs = toggled(c.ExemptChannelIDs, id, on) })
}
func (s *memStore) SetOptOut(_ context.Context, _, id string, on bool) error {
	return s.edit(func(c *Config) { c.OptOutUserIDs = toggled(c.OptOutUserIDs, id, on) })
}
func (s *memStore) Pronouns(context.Context, string) (map[string]string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.pronounsErr != nil {
		return nil, s.pronounsErr
	}
	out := map[string]string{}
	maps.Copy(out, s.pronouns)
	return out, nil
}
func (s *memStore) SetPronouns(_ context.Context, _, id, set string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.err != nil {
		return s.err
	}
	if s.pronouns == nil {
		s.pronouns = map[string]string{}
	}
	if s.pronouns[id] = set; set == "" {
		delete(s.pronouns, id)
	}
	return nil
}
func (s *memStore) SetFocus(_ context.Context, _, f string) error {
	return s.edit(func(c *Config) { c.Focus = f })
}
func (s *memStore) SetFresh(_ context.Context, _ string, m int) error {
	return s.edit(func(c *Config) { c.FreshMinutes = m })
}
func (s *memStore) AddRun(_ context.Context, r Run) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.runs = append(s.runs, r)
	return nil
}
func (s *memStore) Latest(_ context.Context, _, channelID string) (Run, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var last Run
	for _, r := range s.runs {
		if r.MessageID != "" && (channelID == "" || r.ChannelID == channelID) && r.CreatedAt.After(last.CreatedAt) {
			last = r
		}
	}
	return last, last.MessageID != "", nil
}
func (s *memStore) SpentSince(_ context.Context, _ string, since time.Time) (Spend, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var sp Spend
	for _, r := range s.runs {
		if !r.CreatedAt.Before(since) {
			sp.Cost += r.Cost
			if r.Tier == "learning" {
				sp.Learning += r.Cost
			}
			if r.Cost > 0 && r.Tier != "learning" {
				sp.Calls++
			}
			if r.MessageID != "" {
				sp.Recaps++
			}
		}
	}
	return sp, nil
}
func (s *memStore) PruneBefore(context.Context, time.Time) (int64, error) { return 0, nil }

type fakeEngine struct {
	mu      sync.Mutex
	out     string
	err     error
	cost    float64
	prompts []core.Prompt
	noKey   bool
	// outs are answers by call, used before out.
	outs   []string
	skip   bool
	taught map[string]bool
	// The check (check.go) is counted apart. Unless checked is set it
	// fails, free, so the answer as written stands.
	checks  []core.Prompt
	checked *string
}

func (e *fakeEngine) Ask(_ context.Context, _ string, q core.Prompt) (core.Answer, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if q.System == checkRules {
		e.checks = append(e.checks, q)
		if e.checked == nil {
			return core.Answer{}, errors.New("no check here")
		}
		return core.Answer{Text: *e.checked, Cost: e.cost}, nil
	}
	e.prompts = append(e.prompts, q)
	out := e.out
	if len(e.outs) > 0 {
		out, e.outs = e.outs[0], e.outs[1:]
	}
	return core.Answer{Text: out, Cost: e.cost}, e.err
}

func (e *fakeEngine) Publishable(_ context.Context, _, text string) (string, error) {
	if strings.Contains(text, "panicword") {
		panic("a check that broke")
	}
	if strings.Contains(text, "badword") {
		return "", nil
	}
	return text, nil
}

func (e *fakeEngine) Budget(context.Context, string) (float64, float64, bool) {
	return 0.5, 2, !e.noKey
}

func (e *fakeEngine) asked() int {
	e.mu.Lock()
	defer e.mu.Unlock()
	return len(e.prompts)
}

// fakeHistory is a guild's channels and messages.
type fakeHistory struct {
	mu       sync.Mutex
	channels []discord.GuildChannel
	threads  []discord.GuildThread
	archived []discord.GuildThread
	posted   map[snowflake.ID]string // recap message -> description
	roles    []discord.Role
	messages map[snowflake.ID][]discord.Message // newest first
	asked    []snowflake.ID
	rolesErr error
	pageErr  error
	// pageErrs fail one channel each.
	pageErrs map[snowflake.ID]error
}

func (h *fakeHistory) GetGuildChannels(snowflake.ID, ...rest.RequestOpt) ([]discord.GuildChannel, error) {
	return h.channels, nil
}
func (h *fakeHistory) GetActiveGuildThreads(snowflake.ID, ...rest.RequestOpt) (*discord.GuildActiveThreads, error) {
	return &discord.GuildActiveThreads{Threads: h.threads}, nil
}
func (h *fakeHistory) GetPublicArchivedThreads(channelID snowflake.ID, _ time.Time, _ int, _ ...rest.RequestOpt) (*discord.GetThreads, error) {
	var out []discord.GuildThread
	for _, th := range h.archived {
		if th.ParentID() != nil && *th.ParentID() == channelID {
			out = append(out, th)
		}
	}
	return &discord.GetThreads{Threads: out}, nil
}
func (h *fakeHistory) GetChannel(id snowflake.ID, _ ...rest.RequestOpt) (discord.Channel, error) {
	for _, th := range append(slices.Clone(h.threads), h.archived...) {
		if th.ID() == id {
			return th, nil
		}
	}
	return nil, errors.New("unknown channel")
}
func (h *fakeHistory) GetRoles(snowflake.ID, ...rest.RequestOpt) ([]discord.Role, error) {
	return h.roles, h.rolesErr
}
func (h *fakeHistory) GetMessages(channelID, _, before, _ snowflake.ID, limit int, _ ...rest.RequestOpt) ([]discord.Message, error) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.asked = append(h.asked, channelID)
	if h.pageErr != nil {
		return nil, h.pageErr
	}
	if err := h.pageErrs[channelID]; err != nil {
		return nil, err
	}
	var out []discord.Message
	for _, m := range h.messages[channelID] {
		if before == 0 || m.ID < before {
			out = append(out, m)
		}
		if len(out) == limit {
			break
		}
	}
	return out, nil
}

func (h *fakeHistory) read(channelID string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	return slices.Contains(h.asked, snowflake.MustParse(channelID))
}

// channel is a channel as Discord sends it. deny is what @everyone is
// denied there; last is its last message's time.
func channel(id string, typ discord.ChannelType, parent string, last time.Time, ows ...map[string]any) discord.GuildChannel {
	raw := map[string]any{"id": id, "guild_id": guild, "name": "chan" + id, "type": typ, "permission_overwrites": ows}
	if parent != "" {
		raw["parent_id"] = parent
	}
	if !last.IsZero() {
		raw["last_message_id"] = snowflake.New(last).String()
	}
	b, _ := json.Marshal(raw)
	var u discord.UnmarshalChannel
	if err := json.Unmarshal(b, &u); err != nil {
		panic(err)
	}
	return u.Channel.(discord.GuildChannel)
}

func deny(role string, p discord.Permissions) map[string]any {
	return map[string]any{"id": role, "type": 0, "allow": "0", "deny": fmt.Sprint(int64(p))}
}

func allow(role string, p discord.Permissions) map[string]any {
	return map[string]any{"id": role, "type": 0, "allow": fmt.Sprint(int64(p)), "deny": "0"}
}

var seq int64

// say is one message, minutes before now, from author.
func say(channelID, author, text string, minutes int, reactions int) discord.Message {
	seq++
	at := now.Add(-time.Duration(minutes) * time.Minute)
	id := snowflake.New(at) + snowflake.ID(seq)
	m := discord.Message{ID: id, ChannelID: snowflake.MustParse(channelID), Content: text, CreatedAt: at,
		Author: discord.User{ID: snowflake.MustParse(author), Username: "user" + author}, Type: discord.MessageTypeDefault}
	if reactions > 0 {
		m.Reactions = []discord.MessageReaction{{Count: reactions}}
	}
	return m
}

type audits struct {
	mu      sync.Mutex
	entries []string
}

func (a *audits) Record(_ context.Context, _, actor, action, was, now string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.entries = append(a.entries, strings.Join([]string{actor, action, was, now}, "|"))
	return nil
}

func (a *audits) all() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.entries, "\n")
}

type rig struct {
	p       *Plugin
	store   *memStore
	engine  *fakeEngine
	history *fakeHistory
	audit   *audits
	bus     *core.EventBus
}

type gate struct{}

func (gate) PluginEnabled(string, string) bool { return true }

// noAuth is a guild that has configured no one.
type noAuth struct{}

func (noAuth) ModRoleIDs(string) []string                    { return nil }
func (noAuth) AdminUserIDs(string) []string                  { return nil }
func (noAuth) ActionPolicy(string, string) core.ActionPolicy { return core.ActionPolicy{} }

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{
		store:  &memStore{cfg: Config{Enabled: true, FreshMinutes: 60}},
		engine: &fakeEngine{cost: 0.0042},
		history: &fakeHistory{
			roles: []discord.Role{
				{ID: snowflake.MustParse(guild), Permissions: discord.PermissionViewChannel | discord.PermissionReadMessageHistory | discord.PermissionSendMessages},
			},
			messages: map[snowflake.ID][]discord.Message{},
		},
		audit: &audits{},
	}
	speaker, err := voice.New(slog.New(slog.NewTextHandler(io.Discard, nil)), voice.WithRand(func(int) int { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	r.p = New(r.store, r.engine, gate{}, func(string) string { return "" }, speaker, true)
	r.p.history = r.history
	tick := make(chan time.Time)
	close(tick) // no pacing in tests
	r.p.tick = tick
	r.p.now = func() time.Time { return now }
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := core.NewCommandRouter(core.NewPermissions(nil, noAuth{}, op), nil, log)
	r.bus = core.NewEventBus(log)
	if err := r.p.Init(core.Deps{Audit: r.audit, Logger: log, Commands: router, Bus: r.bus}); err != nil {
		t.Fatal(err)
	}
	return r
}

// talk puts ms in their channels, newest first as Discord pages them.
func (r *rig) talk(ms ...discord.Message) {
	for _, m := range ms {
		r.history.messages[m.ChannelID] = append(r.history.messages[m.ChannelID], m)
	}
	for id := range r.history.messages {
		slices.SortFunc(r.history.messages[id], func(a, b discord.Message) int { return cmp.Compare(b.ID, a.ID) })
	}
}

// conversation is a real exchange: three people, some reactions.
func conversation(channelID string, minutes int, topic string) []discord.Message {
	return []discord.Message{
		say(channelID, "1", "has anyone tried the new "+topic+" build yet, it changes the whole map rotation", minutes+10, 3),
		say(channelID, "2", "yes and honestly the "+topic+" changes to spawn points make ranked much fairer", minutes+8, 1),
		say(channelID, "3", "disagree, the "+topic+" patch broke the timing on every second round for me", minutes+5, 4),
		say(channelID, "1", "fair, they said a hotfix for "+topic+" lands on friday though", minutes, 2),
	}
}

func (r *rig) show(t *testing.T, user string) *paneltest.Wire {
	t.Helper()
	ix, w := paneltest.IxCommand(t, user, "recap", func(p map[string]any) {
		p["data"].(map[string]any)["options"] = []any{map[string]any{"name": "show", "type": 1}}
	})
	r.p.handleShow(context.Background(), ix)
	r.p.wg.Wait()
	return w
}

func good(refs ...string) string {
	b, _ := json.Marshal(map[string]any{
		"headline": "a patch argument and a friday hotfix",
		"highlights": []map[string]any{{
			"title": "the patch split the room",
			"body":  "{user1} asked about the new build " + string(rune(0x2014)) + " {User2} liked the spawns, {user3} said timing broke (m2). {user9} also.",
			"refs":  refs,
		}},
	})
	return string(b)
}

func publicGuild(r *rig) {
	r.history.channels = []discord.GuildChannel{
		// Where the tests ask from (paneltest), quiet itself.
		channel("101", discord.ChannelTypeGuildText, "", time.Time{}),
		channel(general, discord.ChannelTypeGuildText, "", now.Add(-time.Minute)),
		channel(art, discord.ChannelTypeGuildText, "", now.Add(-48*time.Hour)),
		channel(staff, discord.ChannelTypeGuildText, "", now.Add(-time.Minute), deny(guild, discord.PermissionViewChannel)),
		channel(left, discord.ChannelTypeGuildText, "", now.Add(-time.Minute)),
	}
}

// The whole path: read, sift, one call, posted with its cost, booked and
// logged. Nothing private or left out is read, and a quiet channel is not
// asked for at all.
func TestARecapIsPostedWithItsCost(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.store.cfg.ExemptChannelIDs = []string{left}
	r.talk(conversation(general, 30, "season")...)
	r.talk(say(staff, "4", "private staff talk about a ban that must never leak", 20, 9))
	r.talk(say(left, "4", "this channel is left out and must never be read at all", 20, 9))
	r.engine.out = good("m1", "m3", "m99")
	w := r.show(t, member)

	if r.engine.asked() != 1 {
		t.Fatalf("asked %d times, want 1", r.engine.asked())
	}
	sent := r.engine.prompts[0].User
	if strings.Contains(sent, "private staff") || strings.Contains(sent, "left out") {
		t.Fatalf("a private or left-out channel reached the model:\n%s", sent)
	}
	if r.history.read(staff) || r.history.read(left) || r.history.read(art) {
		t.Fatalf("read %v; only general should have been", r.history.asked)
	}
	if !strings.Contains(sent, "season") || !strings.Contains(sent, "people: user1, user2") {
		t.Fatalf("the conversation is missing:\n%s", sent)
	}
	body := w.All()
	for _, want := range []string{"recap: the last 24 hours", "\\u003c@1\\u003e", "someone also", "cost $0.0042", "jump", "light"} {
		if !strings.Contains(body, want) {
			t.Errorf("the post is missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "\u2014") || strings.Contains(body, "(m2)") || strings.Contains(body, "{u") {
		t.Errorf("model punctuation or aliases leaked:\n%s", body)
	}
	if len(r.store.runs) != 1 || r.store.runs[0].Cost != 0.0042 || r.store.runs[0].Tier != "light" || r.store.runs[0].Highlights != 1 {
		t.Fatalf("runs %+v", r.store.runs)
	}
	if !strings.Contains(r.audit.all(), "recaps.posted") || !strings.Contains(r.audit.all(), `cost="$0.0042"`) {
		t.Fatalf("audit %s", r.audit.all())
	}
}

// A quiet day costs nothing: no call, a line, and nothing to book.
func TestAQuietDayMakesNoCall(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(say(general, "1", "gm", 30, 0), say(general, "2", "lol", 29, 0), say(general, "1", "ok", 28, 0))
	w := r.show(t, member)
	if r.engine.asked() != 0 {
		t.Fatalf("a quiet day asked the model")
	}
	if !strings.Contains(w.All(), "nothing much happened") || !strings.Contains(w.All(), "cost $0.0000") || !strings.Contains(w.All(), "quiet") {
		t.Fatalf("post %s", w.All())
	}
}

// Asking again soon after shows the last one, free.
func TestAFreshRecapIsShownAgain(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.store.runs = []Run{{GuildID: guild, ChannelID: "101", MessageID: "777", CreatedAt: now.Add(-10 * time.Minute)}}
	w := r.show(t, member)
	if r.engine.asked() != 0 || !strings.Contains(w.All(), "channels/100/101/777") || !strings.Contains(w.All(), `"flags":64`) {
		t.Fatalf("asked %d, answered %s", r.engine.asked(), w.All())
	}
}

// A call that fails still books what it cost, and says so.
func TestAFailedCallIsBooked(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.err = errors.New("gateway down")
	r.engine.out = ""
	w := r.show(t, member)
	if len(r.store.runs) != 1 || r.store.runs[0].MessageID != "" || r.store.runs[0].Cost != 0.0042 {
		t.Fatalf("runs %+v", r.store.runs)
	}
	if !strings.Contains(w.All(), "no recap") || !strings.Contains(w.All(), "cost $0.0042") {
		t.Fatalf("answer %s", w.All())
	}
}

type unavailable struct{}

func (unavailable) Error() string     { return "no key" }
func (unavailable) Unavailable() bool { return true }

func TestNoBudgetSaysSo(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.talk(conversation(general, 30, "season")...)
	r.engine.err, r.engine.cost = unavailable{}, 0
	w := r.show(t, member)
	if !strings.Contains(w.All(), "no ai budget") || len(r.store.runs) != 0 {
		t.Fatalf("answer %s runs %+v", w.All(), r.store.runs)
	}
}

// Roles that can't be read leave nothing to tell public from private, so
// nothing is read.
func TestUnreadableRolesReadNothing(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	r.history.rolesErr = errors.New("missing access")
	r.talk(conversation(general, 30, "season")...)
	w := r.show(t, member)
	if r.engine.asked() != 0 || r.history.read(general) || !strings.Contains(w.All(), "couldn't write one") {
		t.Fatalf("asked %d read %v: %s", r.engine.asked(), r.history.asked, w.All())
	}
}

func TestOffAndUnreadable(t *testing.T) {
	r := newRig(t)
	r.store.cfg.Enabled = false
	if w := r.show(t, member); !strings.Contains(w.All(), "recaps are off here") {
		t.Fatal(w.All())
	}
	r = newRig(t)
	r.p.scanning = false
	if w := r.show(t, member); !strings.Contains(w.All(), "message content") {
		t.Fatal(w.All())
	}
	r = newRig(t)
	r.store.err = errors.New("db down")
	if w := r.show(t, member); !strings.Contains(w.All(), "could not read the settings") {
		t.Fatal(w.All())
	}
}

// Two asks at once pay once.
func TestOneRecapAtATime(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	if r.p.claim(guild) != "" || r.p.claim(guild) == "" {
		t.Fatal("a second claim was allowed")
	}
	ix, w := paneltest.IxCommand(t, member, "recap", nil)
	r.p.handleShow(context.Background(), ix)
	if !strings.Contains(w.All(), "already writing one") {
		t.Fatal(w.All())
	}
	r.p.release(guild)
	if r.p.claim(guild) != "" {
		t.Fatal("release did not release")
	}
}

// A long channel is paged back only as far as the window.
func TestPagingStopsAtTheWindow(t *testing.T) {
	r := newRig(t)
	publicGuild(r)
	var ms []discord.Message
	for i := range 250 {
		ms = append(ms, say(general, "1", "message number with enough words to count", i*10, 0))
	}
	r.talk(ms...)
	got, seen, full, err := r.p.readChannel(context.Background(), snowflake.MustParse(general), now.Add(-24*time.Hour))
	if err != nil || !full {
		t.Fatal(full, err)
	}
	// 24 hours at one every ten minutes.
	if len(got) != 145 || seen != 145 {
		t.Fatalf("read %d", len(got))
	}
}

func TestTransient(t *testing.T) {
	if !transient(errors.New("connection reset")) {
		t.Error("a dropped connection is worth another try")
	}
}
