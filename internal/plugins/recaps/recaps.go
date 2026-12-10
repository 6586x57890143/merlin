// Package recaps posts, on request, what happened in a server over the last
// twelve to twenty four hours: the topics, the discussions and who was in
// them, with the noise left out.
//
// Nothing members write is kept. History is read from Discord when a recap
// is asked for, filtered and packed here for free, sent to one model call
// and dropped once the recap is posted; recaps_runs holds counts, IDs and
// what it cost. The call is aimod's (Engine), on the guild's key and budget,
// as dragoman's are.
package recaps

import (
	"context"
	"log/slog"
	"math/rand/v2"
	"sync"
	"time"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"

	"github.com/6586x57890143/merlin/internal/core"
	"github.com/6586x57890143/merlin/internal/voice"
)

// Engine is what recaps needs of aimod. Satisfied by *aimod.Plugin, wired in
// cmd/bot/main.go.
type Engine interface {
	Ask(ctx context.Context, guildID string, q core.Prompt) (core.Answer, error)
	// Publishable is text as it would be reposted in a guild, or "".
	Publishable(ctx context.Context, guildID, text string) (string, error)
	Budget(ctx context.Context, guildID string) (spent, limit float64, ok bool)
	// Unlike reports whether text is like what use has been taught isn't
	// worth a call, and Teach teaches it (aimod's lent triage).
	Unlike(ctx context.Context, guildID, use, text string) bool
	Teach(ctx context.Context, guildID, use, text string, worth bool)
}

// History is the slice of disgo's REST client a recap reads with.
type History interface {
	GetGuildChannels(guildID snowflake.ID, opts ...rest.RequestOpt) ([]discord.GuildChannel, error)
	GetActiveGuildThreads(guildID snowflake.ID, opts ...rest.RequestOpt) (*discord.GuildActiveThreads, error)
	GetPublicArchivedThreads(channelID snowflake.ID, before time.Time, limit int, opts ...rest.RequestOpt) (*discord.GetThreads, error)
	GetRoles(guildID snowflake.ID, opts ...rest.RequestOpt) ([]discord.Role, error)
	GetChannel(channelID snowflake.ID, opts ...rest.RequestOpt) (discord.Channel, error)
	GetMessage(channelID, messageID snowflake.ID, opts ...rest.RequestOpt) (*discord.Message, error)
	GetMessages(channelID, around, before, after snowflake.ID, limit int, opts ...rest.RequestOpt) ([]discord.Message, error)
}

// Gate is whether the plugin is on in a guild.
type Gate interface {
	PluginEnabled(guildID, plugin string) bool
}

// Plugin implements core.Plugin.
type Plugin struct {
	store   Store
	engine  Engine
	gate    Gate
	history History
	// memberRole is the role every ordinary member is given, or "": what
	// they can see counts as public as well as what @everyone can.
	memberRole func(guildID string) string
	speaker    voice.Source
	scanning   bool

	audit    core.AuditWriter
	commands *core.CommandRouter
	bus      *core.EventBus
	log      *slog.Logger
	now      func() time.Time
	// tick paces page requests across every recap at once (requestGap).
	tick <-chan time.Time
	stop func()
	// wg is the recaps being written, waited for on Shutdown. Added to only
	// under mu, and not once closing is set.
	wg sync.WaitGroup

	mu      sync.Mutex
	closing bool
	// writing is the guilds with a recap under way: one at a time, so two
	// asks never pay for the same window twice.
	writing map[string]bool
	// askers is when each member last started a recap, by guild:user.
	askers map[string]time.Time
	// learning is the guilds whose notes are being rewritten.
	learning map[string]bool
	// coin decides which of a tournament's two recaps the judge reads first.
	coin func() bool
}

// New makes the plugin. scanning is whether Discord sends message content;
// without it the commands register and nothing can be read.
func New(store Store, engine Engine, gate Gate, memberRole func(guildID string) string, speaker voice.Source, scanning bool) *Plugin {
	return &Plugin{
		store: store, engine: engine, gate: gate, memberRole: memberRole, speaker: speaker, scanning: scanning,
		now:     func() time.Time { return time.Now().UTC() },
		writing: map[string]bool{}, askers: map[string]time.Time{}, learning: map[string]bool{},
		coin: func() bool { return rand.IntN(2) == 0 },
	}
}

func (p *Plugin) Name() string { return "recaps" }

func (p *Plugin) Init(deps core.Deps) error {
	p.audit, p.log, p.commands, p.bus = deps.Audit, deps.Logger, deps.Commands, deps.Bus
	if p.history == nil && deps.Rest != nil {
		p.history = deps.Rest
	}
	if p.tick == nil {
		t := time.NewTicker(requestGap)
		p.tick, p.stop = t.C, t.Stop
	}
	p.registerCommands()
	return nil
}

func (p *Plugin) Start(context.Context) error { return nil }

// Shutdown lets a recap being written finish, so what it cost is booked.
func (p *Plugin) Shutdown(ctx context.Context) error {
	p.mu.Lock()
	p.closing = true
	p.mu.Unlock()
	done := make(chan struct{})
	go func() {
		p.wg.Wait()
		// Only once nothing is reading: a recap still paging would wait on
		// a stopped ticker until its budget ran out.
		if p.stop != nil {
			p.stop()
		}
		close(done)
	}()
	select {
	case <-done:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// claim holds guildID, and Shutdown, until release, and answers "" if a
// recap may be written now, or what to say if not.
func (p *Plugin) claim(guildID string) voice.Key {
	p.mu.Lock()
	defer p.mu.Unlock()
	switch {
	case p.closing:
		return voice.KeyRecapFailed
	case p.writing[guildID]:
		return voice.KeyRecapWriting
	}
	p.writing[guildID] = true
	p.wg.Add(1)
	return ""
}

func (p *Plugin) release(guildID string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.writing[guildID] {
		delete(p.writing, guildID)
		p.wg.Done()
	}
}

// Perms is what reading history needs where recaps are on, here and in
// /config.
func (p *Plugin) Perms(guildID string) discord.Permissions {
	if !p.gate.PluginEnabled(guildID, p.Name()) {
		return 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cfg, err := p.store.Config(ctx, guildID)
	if err != nil || !cfg.Enabled {
		return 0
	}
	return discord.PermissionViewChannel | discord.PermissionReadMessageHistory
}

// Help is this plugin's page in /help.
func (p *Plugin) Help() core.Help {
	return core.Help{
		Title: "Recaps",
		Line:  "what happened here while you were away",
		About: "`/recap show` has me read the last twelve to twenty four hours of the channels everyone in this channel can read, and post what mattered: the topics, the discussions and who was in them, with the small talk left out. a busy day gets more words, a quiet one gets a line. asking again soon after shows you the last one for free. mark a recap useful or not, or pick what was noise, and i learn what this server wants: feedback rewrites my notes, and a rewrite is only kept if it beats the old ones in a blind comparison. if i got something wrong, mark that too: `/recap settings` shows how often that happens, and it never changes my notes. i keep nothing anybody wrote, only counts, votes, what you choose for yourself and what each recap cost, which is on every recap. `/recap opt-out` leaves your messages out of them. `/recap pronouns` says how i refer to you; i don't guess, so until you say, there or in your display name, you're your name or they. admins turn it on and pick channels to leave out at `/recap settings`; it runs on ai moderation's key and budget.",
	}
}
