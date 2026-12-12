package rolemenus

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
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
	guild = paneltest.IxGuild
	op    = "418" // the bootstrap operator
	user  = "1001"
)

// memStore is Store in memory.
type memStore struct {
	mu       sync.Mutex
	next     int64
	menus    map[int64]Menu
	banners  map[int64][]byte
	picks    map[int64]map[string]Pick
	welcome  map[string]Welcome
	failPick bool
	failSet  bool // SetPick and SetPosted fail
	// afterPicks runs once Picks has answered, outside the lock: a member
	// acting while a bulk job is under way.
	afterPicks func()
}

func newMemStore() *memStore {
	return &memStore{menus: map[int64]Menu{}, banners: map[int64][]byte{}, picks: map[int64]map[string]Pick{}, welcome: map[string]Welcome{}}
}

func (s *memStore) Menus(_ context.Context, guildID string) ([]Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []Menu
	for _, m := range s.menus {
		if m.GuildID == guildID {
			m.Options = slices.Clone(m.Options)
			out = append(out, m)
		}
	}
	slices.SortFunc(out, func(a, b Menu) int { return strings.Compare(a.Name, b.Name) })
	return out, nil
}

func (s *memStore) CreateMenu(_ context.Context, m Menu) (Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, o := range s.menus {
		if o.GuildID == m.GuildID && o.Name == m.Name {
			return m, ErrNameTaken
		}
	}
	s.next++
	m.ID, m.Version = s.next, 1
	s.menus[m.ID] = m
	return m, nil
}

func (s *memStore) SaveMenu(_ context.Context, m Menu) (Menu, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	cur, ok := s.menus[m.ID]
	if !ok || cur.GuildID != m.GuildID || cur.Version != m.Version {
		return m, ErrConflict
	}
	for _, o := range s.menus {
		if o.ID != m.ID && o.GuildID == m.GuildID && o.Name == m.Name {
			return m, ErrNameTaken
		}
	}
	m.Version++
	m.BannerName, m.ChannelID, m.MessageID = cur.BannerName, cur.ChannelID, cur.MessageID
	s.menus[m.ID] = m
	return m, nil
}

func (s *memStore) SetPosted(_ context.Context, _ string, id int64, ch, msg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSet {
		return errors.New("postgres is down")
	}
	m := s.menus[id]
	m.ChannelID, m.MessageID = ch, msg
	s.menus[id] = m
	return nil
}

func (s *memStore) DeleteMenu(_ context.Context, _ string, id int64) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.menus, id)
	delete(s.picks, id)
	return nil
}

func (s *memStore) Banner(_ context.Context, _ string, id int64) ([]byte, string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.banners[id], s.menus[id].BannerName, nil
}

func (s *memStore) SetBanner(_ context.Context, _ string, id int64, data []byte, name string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	m := s.menus[id]
	if data == nil {
		name = ""
	}
	m.BannerName = name
	s.menus[id], s.banners[id] = m, data
	return nil
}

func (s *memStore) Pick(_ context.Context, menuID int64, userID string) (Pick, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failPick {
		return Pick{}, false, errors.New("postgres is down")
	}
	p, ok := s.picks[menuID][userID]
	return p, ok, nil
}

func (s *memStore) SetPick(_ context.Context, _ string, p Pick) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failSet {
		return errors.New("postgres is down")
	}
	if s.picks[p.MenuID] == nil {
		s.picks[p.MenuID] = map[string]Pick{}
	}
	s.picks[p.MenuID][p.UserID] = p
	return nil
}

func (s *memStore) Picks(_ context.Context, menuID int64) ([]Pick, error) {
	s.mu.Lock()
	var out []Pick
	for _, p := range s.picks[menuID] {
		out = append(out, p)
	}
	f := s.afterPicks
	s.afterPicks = nil
	s.mu.Unlock()
	if f != nil {
		f()
	}
	return out, nil
}

func (s *memStore) AdoptPicks(_ context.Context, _ string, menuID int64, picks map[string]string, at time.Time) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.picks[menuID] == nil {
		s.picks[menuID] = map[string]Pick{}
	}
	n := 0
	for u, k := range picks {
		if _, ok := s.picks[menuID][u]; !ok {
			s.picks[menuID][u] = Pick{MenuID: menuID, UserID: u, OptionKey: k, PickedAt: at, Adopted: true}
			n++
		}
	}
	return n, nil
}

func (s *memStore) DeletePick(_ context.Context, menuID int64, userID string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.picks[menuID], userID)
	return nil
}

func (s *memStore) Welcome(_ context.Context, guildID string) (Welcome, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	w, ok := s.welcome[guildID]
	return w, ok, nil
}

func (s *memStore) SetWelcome(_ context.Context, guildID string, w Welcome) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if w.MenuID == 0 {
		delete(s.welcome, guildID)
	} else {
		s.welcome[guildID] = w
	}
	return nil
}

// dmBase is added to a user ID to make their fake DM channel's.
const dmBase = 1_000_000

// fakeOps records what merlin did in Discord.
type fakeOps struct {
	mu         sync.Mutex
	added      []string // user:role
	removed    []string
	posted     []discord.MessageCreate
	updated    []discord.MessageUpdate
	deleted    []string
	reacted    []string
	unreacted  []string
	failAdd    string // a role whose add Discord refuses
	failRemove bool   // every role removal is refused
	gone       bool   // UpdateMessage answers Unknown Message
	refuse     error  // UpdateMessage and CreateMessage answer this
	members    map[string]*discord.Member
	dmShut     bool // CreateDMChannel refuses, as for closed DMs
	dms        []discord.MessageCreate
	pinged     [][]snowflake.ID
	listed     []discord.Member // GetMembers pages through these
	goneCh     snowflake.ID     // a channel Discord says is gone
}

func (o *fakeOps) AddPickedRole(_, u, r snowflake.ID) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if r.String() == o.failAdd {
		return errors.New("missing access")
	}
	o.added = append(o.added, u.String()+":"+r.String())
	return nil
}

func (o *fakeOps) RemovePickedRole(_, u, r snowflake.ID) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.failRemove {
		return errors.New("missing access")
	}
	o.removed = append(o.removed, u.String()+":"+r.String())
	return nil
}

func (o *fakeOps) CreateMessage(c snowflake.ID, m discord.MessageCreate) (*discord.Message, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.refuse != nil {
		return nil, o.refuse
	}
	if c > dmBase { // a DM channel
		o.dms = append(o.dms, m)
		return &discord.Message{ID: 9000}, nil
	}
	o.posted = append(o.posted, m)
	return &discord.Message{ID: snowflake.ID(7000 + len(o.posted))}, nil
}

func (o *fakeOps) UpdateMessage(_, _ snowflake.ID, u discord.MessageUpdate) (*discord.Message, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.gone {
		return nil, unknownMessage()
	}
	if o.refuse != nil {
		return nil, o.refuse
	}
	o.updated = append(o.updated, u)
	return &discord.Message{}, nil
}

func (o *fakeOps) DeleteMessage(_, m snowflake.ID) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.deleted = append(o.deleted, m.String())
	return nil
}

func (o *fakeOps) AddReaction(_, _ snowflake.ID, emoji string) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.reacted = append(o.reacted, emoji)
	return nil
}

func (o *fakeOps) RemoveUserReaction(_, _ snowflake.ID, emoji string, u snowflake.ID) error {
	o.mu.Lock()
	defer o.mu.Unlock()
	o.unreacted = append(o.unreacted, u.String()+":"+emoji)
	return nil
}

func (o *fakeOps) CreateDMChannel(u snowflake.ID) (*discord.DMChannel, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.dmShut {
		return nil, restErr(50007)
	}
	var dm discord.DMChannel
	if err := json.Unmarshal([]byte(`{"id":"`+(u+dmBase).String()+`","type":1}`), &dm); err != nil {
		return nil, err
	}
	return &dm, nil
}

func (o *fakeOps) SendWelcomeDM(c snowflake.ID, m discord.MessageCreate) (*discord.Message, error) {
	return o.CreateMessage(c, m)
}

func (o *fakeOps) CreateMessageMentioning(c snowflake.ID, m discord.MessageCreate, users []snowflake.ID) (*discord.Message, error) {
	if c == o.goneCh {
		return nil, restErr(10003)
	}
	o.mu.Lock()
	o.pinged = append(o.pinged, users)
	o.mu.Unlock()
	return o.CreateMessage(c, m)
}

func (o *fakeOps) GetMembers(_ snowflake.ID, limit int, after snowflake.ID) ([]discord.Member, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	var out []discord.Member
	for _, m := range o.listed {
		if m.User.ID > after && len(out) < limit {
			out = append(out, m)
		}
	}
	return out, nil
}

func (o *fakeOps) GetMember(_, u snowflake.ID) (*discord.Member, error) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if m, ok := o.members[u.String()]; ok {
		return m, nil
	}
	return nil, unknownMember()
}

type sentences struct {
	held map[string]bool
	err  error
}

func (s sentences) Restricted(_ context.Context, _, userID string) (bool, error) {
	return s.held[userID], s.err
}

type settings struct{ off bool }

func (s settings) PluginEnabled(string, string) bool { return !s.off }

type audits struct {
	mu   sync.Mutex
	rows []string
}

func (a *audits) Record(_ context.Context, _, _, action, _, newValue string) error {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.rows = append(a.rows, action+" "+newValue)
	return nil
}

func (a *audits) all() string {
	a.mu.Lock()
	defer a.mu.Unlock()
	return strings.Join(a.rows, "\n")
}

type noAuth struct{}

func (noAuth) ModRoleIDs(string) []string   { return nil }
func (noAuth) AdminUserIDs(string) []string { return nil }
func (noAuth) ActionPolicy(string, string) core.ActionPolicy {
	return core.ActionPolicy{}
}

type rig struct {
	p     *Plugin
	store *memStore
	ops   *fakeOps
	held  *sentences
	audit *audits
	now   time.Time
	// refused is roles PickableRole says no to.
	refused map[string]bool
}

func newRig(t *testing.T) *rig {
	t.Helper()
	sp, err := voice.New(slog.New(slog.DiscardHandler), voice.WithRand(func(int) int { return 0 }))
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{store: newMemStore(), ops: &fakeOps{members: map[string]*discord.Member{}}, held: &sentences{held: map[string]bool{}},
		audit: &audits{}, now: time.Date(2026, 12, 12, 12, 0, 0, 0, time.UTC), refused: map[string]bool{}}
	r.p = New(r.store, func(string) Ops { return r.ops }, settings{}, r.held, sp)
	r.p.now = func() time.Time { return r.now }
	r.p.pickable = func(_, id string) error {
		if r.refused[id] {
			return core.ErrForbidden{Reason: "the role carries moderation or management permissions"}
		}
		return nil
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	router := core.NewCommandRouter(core.NewPermissions(nil, noAuth{}, op), nil, log)
	if err := r.p.Init(core.Deps{Audit: r.audit, Logger: log, Commands: router, BotID: 2}); err != nil {
		t.Fatal(err)
	}
	return r
}

// menu stores a menu in the guild and loads it.
func (r *rig) menu(t *testing.T, name string, s Spec) Menu {
	t.Helper()
	if s.Style == "" {
		s.Style = StyleButtons
	}
	if s.Mode == "" {
		s.Mode = ModeToggle
	}
	if s.Title == "" {
		s.Title = name
	}
	m, err := r.store.CreateMenu(context.Background(), Menu{GuildID: guild, Name: name, Spec: s})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.p.reload(context.Background(), guild); err != nil {
		t.Fatal(err)
	}
	return m
}

func (r *rig) pick(m Menu, roles []string, h how, keys ...string) outcome {
	return r.p.apply(context.Background(), pick{guildID: guild, userID: user, roles: roles, menu: m, keys: keys, how: h})
}

func unknownMessage() error { return restErr(10008) }
func unknownMember() error  { return restErr(10007) }

func restErr(code int) error {
	return &rest.Error{Code: rest.JSONErrorCode(code), Message: "Unknown", Response: &http.Response{StatusCode: http.StatusNotFound}}
}
