package core

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sync"

	"github.com/6586x57890143/merlin/internal/obs"
	"github.com/6586x57890143/merlin/internal/ratelimit"
	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/disgo/rest"
	"github.com/disgoorg/snowflake/v2"
)

// Ix is one interaction as a plugin on disgo sees it: disgo's own decoding
// of what Discord sent, the REST client its answer goes through, and the
// guild and member as the string IDs merlin's settings are keyed by.
//
// A handler registered with HandleIx, HandleComponentIx or HandleModalIx
// gets one, after the router's plugin gate and Authorize. Every response
// method below carries merlin's flags, the attachments its embeds point at
// and the no-pings rule.
type Ix struct {
	I discord.Interaction
	// Rest answers the interaction. Every response call is authorised by the
	// interaction's own token, so it shares no rate limit with anything the
	// bot does as itself.
	Rest rest.Rest
	// GuildID is "" outside a server; the router refuses those first.
	GuildID string
	// UserID is whoever the interaction is from, and ChannelID the channel
	// it came from.
	UserID, ChannelID string
	// mu orders the handler's first response against the router's
	// automatic defer (handlerCtx), and ack is which of them got there:
	// ackNone, ackHandler, or the deferral type the router sent.
	mu  sync.Mutex
	ack discord.InteractionResponseType
}

// ackNone and ackHandler are Ix.ack's states that are not a deferral sent by
// the router. Neither is a response type Discord defines.
const (
	ackNone    discord.InteractionResponseType = 0
	ackHandler discord.InteractionResponseType = -1
)

// NewIx decodes raw, an INTERACTION_CREATE's data, as the gateway would.
func NewIx(raw []byte, r rest.Rest) (*Ix, error) {
	if r == nil {
		return nil, errors.New("core: no REST client for an Ix handler (CommandRouter.WithRest)")
	}
	i, err := discord.UnmarshalInteraction(raw)
	if err != nil {
		return nil, fmt.Errorf("core: decoding the interaction: %w", err)
	}
	return IxOf(i, r), nil
}

// IxOf is the Ix for an interaction the gateway has decoded, answered
// through r.
func IxOf(i discord.Interaction, r rest.Rest) *Ix {
	ix := &Ix{I: i, Rest: r, UserID: i.User().ID.String()}
	// The channel is optional in the payload, and disgo's wraps an interface
	// that is nil without it: read it only when it is there, since a panic
	// here is outside every handler's recover.
	if c := i.Channel(); c.MessageChannel != nil {
		ix.ChannelID = c.ID().String()
	}
	if g := i.GuildID(); g != nil {
		ix.GuildID = g.String()
	}
	return ix
}

// Member is the invoking member, nil outside a server.
func (ix *Ix) Member() *discord.ResolvedMember { return ix.I.Member() }

// noPings is the AllowedMentions every response carries: nothing parsed,
// nobody listed. The REST client applies the same by default
// (WithDefaultAllowedMentions in NewRest); this is stated per call so a
// response built somewhere else still cannot ping.
func noPings() *discord.AllowedMentions {
	return &discord.AllowedMentions{Parse: []discord.AllowedMentionType{}}
}

// NoPings is noPings for a plugin building its own message.
func NoPings() *discord.AllowedMentions { return noPings() }

// NewRest is the REST client the router hands every Ix: the bot's token,
// mentions off unless a call says otherwise, and client, which is the
// session's own so every interaction reply is timed for /perf and reported
// to cygnet when refused, as every other request is. A nil client is
// disgo's default.
//
// Its rate limiter is skua's: a 429 waits the millisecond retry_after in
// its body rather than Retry-After's rounded-up second, a user-scope 429
// waits its bucket's reset (measured faster in skua with no more 429s), and
// every wait for a bucket is recorded for /perf.
func NewRest(token string, client *http.Client) rest.Rest {
	opts := []rest.ClientConfigOpt{
		rest.WithRateLimiter(obs.Limiter(ratelimit.Precise(rest.NewRateLimiter(), true), obs.Default)),
	}
	if client != nil {
		opts = append(opts, rest.WithHTTPClient(client))
	}
	return rest.New(rest.NewClient(token, opts...), rest.WithDefaultAllowedMentions(*noPings()))
}

func (ix *Ix) respond(t discord.InteractionResponseType, data discord.InteractionResponseData) error {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.ack > ackNone {
		return ix.afterAutoDefer(t, data)
	}
	err := ix.Rest.CreateInteractionResponse(ix.I.ID(), ix.I.Token(), discord.InteractionResponse{Type: t, Data: data})
	if err == nil {
		ix.ack = ackHandler
	}
	return err
}

// autoDefer acknowledges for a handler still working as Discord's window
// closes. A click, or a form opened from one, is deferred as an update, so
// the redraw lands on the panel it came from; anything else as a private
// "thinking" message.
func (ix *Ix) autoDefer() {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	if ix.ack != ackNone {
		return
	}
	t, data := discord.InteractionResponseTypeDeferredCreateMessage, discord.InteractionResponseData(discord.MessageCreate{Flags: discord.MessageFlagEphemeral})
	switch i := ix.I.(type) {
	case discord.ComponentInteraction:
		t, data = discord.InteractionResponseTypeDeferredUpdateMessage, nil
	case discord.ModalSubmitInteraction:
		if i.Message != nil {
			t, data = discord.InteractionResponseTypeDeferredUpdateMessage, nil
		}
	}
	if ix.Rest.CreateInteractionResponse(ix.I.ID(), ix.I.Token(), discord.InteractionResponse{Type: t, Data: data}) == nil {
		ix.ack = t
	}
}

// afterAutoDefer delivers the handler's first response once the router has
// deferred for it: a deferral is already done, an update edits the message,
// and a new message replaces the "thinking" placeholder, or is a follow-up
// when the deferral was an update, so it does not overwrite the panel.
//
// ponytail: a public answer lands private, since Discord fixed that at the
// router's defer; a public surface slow enough to hit this should DeferPublic
// itself first.
func (ix *Ix) afterAutoDefer(t discord.InteractionResponseType, data discord.InteractionResponseData) error {
	switch t {
	case discord.InteractionResponseTypeDeferredCreateMessage, discord.InteractionResponseTypeDeferredUpdateMessage:
		return nil
	case discord.InteractionResponseTypeUpdateMessage:
		if m, ok := data.(discord.MessageUpdate); ok {
			return ix.edit(m)
		}
	case discord.InteractionResponseTypeCreateMessage:
		m, ok := data.(discord.MessageCreate)
		if !ok {
			break
		}
		if ix.ack == discord.InteractionResponseTypeDeferredUpdateMessage {
			_, err := ix.Rest.CreateFollowupMessage(ix.I.ApplicationID(), ix.I.Token(), m)
			return err
		}
		return ix.edit(updateOf(m))
	}
	return fmt.Errorf("core: a response of type %d came after merlin had already deferred for it", t)
}

// updateOf is m as an edit of the deferred placeholder. Ephemerality was
// fixed by the defer and cannot be edited, so only Components V2 carries.
func updateOf(m discord.MessageCreate) discord.MessageUpdate {
	u := discord.MessageUpdate{Files: m.Files, Attachments: noAttachments(), AllowedMentions: m.AllowedMentions}
	if m.Content != "" {
		u.Content = &m.Content
	}
	if len(m.Embeds) > 0 {
		u.Embeds = &m.Embeds
	}
	if len(m.Components) > 0 {
		u.Components = &m.Components
	}
	if m.Flags.Has(discord.MessageFlagIsComponentsV2) {
		f := discord.MessageFlagIsComponentsV2
		u.Flags = &f
	}
	return u
}

func (ix *Ix) edit(m discord.MessageUpdate) error {
	_, err := ix.Rest.UpdateInteractionResponse(ix.I.ApplicationID(), ix.I.Token(), m)
	return err
}

// noAttachments is an empty, not omitted, attachment list: an edit that
// omits it keeps what is on the message and appends the new uploads, until
// Discord's cap of ten refuses the eleventh (see followUpFiles).
func noAttachments() *[]discord.AttachmentUpdate { return &[]discord.AttachmentUpdate{} }

// RespondEmbed is RespondEmbed: embed, privately, with what it references.
func (ix *Ix) RespondEmbed(embed discord.Embed) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Embeds: []discord.Embed{Bulleted(embed)}, Files: EmbedUploads(embed),
		Flags: discord.MessageFlagEphemeral, AllowedMentions: noPings(),
	})
}

// RespondPublic answers in the channel for everyone, for a view somebody
// asked to share (/rapsheet view public:true); Discord will not forward an
// ephemeral message.
func (ix *Ix) RespondPublic(embed discord.Embed, components []discord.LayoutComponent) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Embeds: []discord.Embed{Bulleted(embed)}, Components: components, Files: EmbedUploads(embed), AllowedMentions: noPings(),
	})
}

// errAlreadyAcknowledged is Discord's 40060: the interaction was already
// responded to or deferred.
const errAlreadyAcknowledged = 40060

// AutoDeferred is whether the router acknowledged ix itself, privately,
// before the handler did: a DeferPublic after that is a no-op, and whatever
// follows lands where only the asker sees it.
func (ix *Ix) AutoDeferred() bool {
	ix.mu.Lock()
	defer ix.mu.Unlock()
	return ix.ack > ackNone
}

// Tell answers privately with msg, falling back to a follow-up when the
// interaction was already acknowledged. The router's refusals and its panic
// recovery use it; the fallback matters most there, since a handler that
// deferred and then panicked would otherwise leave the member with nothing
// and the log with nothing either.
func (ix *Ix) Tell(msg string) {
	err := ix.RespondText(msg)
	if err == nil {
		return
	}
	if re, ok := errors.AsType[*rest.Error](err); ok && re.Code == errAlreadyAcknowledged {
		_, _ = ix.Rest.CreateFollowupMessage(ix.I.ApplicationID(), ix.I.Token(), discord.MessageCreate{
			Content: msg, Flags: discord.MessageFlagEphemeral, AllowedMentions: noPings(),
		})
	}
}

// RespondText answers with plain text, privately.
func (ix *Ix) RespondText(content string) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Content: content, Flags: discord.MessageFlagEphemeral, AllowedMentions: noPings(),
	})
}

// RespondEmbedWithComponents is RespondEmbed with controls under it.
func (ix *Ix) RespondEmbedWithComponents(embed discord.Embed, components []discord.LayoutComponent) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Embeds: []discord.Embed{Bulleted(embed)}, Components: components, Files: EmbedUploads(embed),
		Flags: discord.MessageFlagEphemeral, AllowedMentions: noPings(),
	})
}

// RespondOK, RespondErr, RespondInfo and RespondWarn are the core helpers
// of the same names.
func (ix *Ix) RespondOK(title, msg string) { _ = ix.RespondEmbed(Embed(ColorSuccess, title, msg)) }

func (ix *Ix) RespondErr(title string, err error) {
	_ = ix.RespondEmbed(Embed(ColorError, title, err.Error()))
}

func (ix *Ix) RespondInfo(title, msg string) { _ = ix.RespondEmbed(Embed(ColorInfo, title, msg)) }

func (ix *Ix) RespondWarn(title, msg string) { _ = ix.RespondEmbed(Embed(ColorWarning, title, msg)) }

// Defer is DeferResponse: acknowledged privately, answered by a FollowUp.
func (ix *Ix) Defer() error {
	return ix.respond(discord.InteractionResponseTypeDeferredCreateMessage, discord.MessageCreate{Flags: discord.MessageFlagEphemeral})
}

// DeferPublic is DeferResponsePublic, for an answer meant for the channel.
func (ix *Ix) DeferPublic() error {
	return ix.respond(discord.InteractionResponseTypeDeferredCreateMessage, nil)
}

// FollowUpOK, FollowUpErr, FollowUpEmbed and FollowUpEmbedWithFiles are the
// core helpers of the same names: the deferred placeholder replaced.
func (ix *Ix) FollowUpOK(title, msg string) error {
	return ix.FollowUpEmbed(Embed(ColorSuccess, title, msg))
}

func (ix *Ix) FollowUpErr(title string, err error) error {
	return ix.FollowUpEmbed(Embed(ColorError, title, err.Error()))
}

func (ix *Ix) FollowUpEmbed(embed discord.Embed) error {
	return ix.FollowUpEmbedWithFiles(embed)
}

func (ix *Ix) FollowUpEmbedWithFiles(embed discord.Embed, extra ...*discord.File) error {
	return ix.edit(discord.MessageUpdate{
		Embeds: &[]discord.Embed{Bulleted(embed)}, Files: append(EmbedUploads(embed), extra...),
		Attachments: noAttachments(), AllowedMentions: noPings(),
	})
}

// FollowUpEmbedWithComponents is the core helper of the same name.
func (ix *Ix) FollowUpEmbedWithComponents(embed discord.Embed, components []discord.LayoutComponent) error {
	_, err := ix.FollowUpEmbedPosted(embed, components)
	return err
}

// FollowUpEmbedPosted is FollowUpEmbedWithComponents for a caller that keeps
// the posted message's ID.
func (ix *Ix) FollowUpEmbedPosted(embed discord.Embed, components []discord.LayoutComponent) (string, error) {
	m, err := ix.Rest.UpdateInteractionResponse(ix.I.ApplicationID(), ix.I.Token(), discord.MessageUpdate{
		Embeds: &[]discord.Embed{Bulleted(embed)}, Components: &components, Files: EmbedUploads(embed),
		Attachments: noAttachments(), AllowedMentions: noPings(),
	})
	if err != nil || m == nil {
		return "", err
	}
	return m.ID.String(), nil
}

// DeferUpdate is DeferUpdate: a click acknowledged, nothing changed yet.
func (ix *Ix) DeferUpdate() error {
	return ix.respond(discord.InteractionResponseTypeDeferredUpdateMessage, nil)
}

// UpdateEmbedWithComponents redraws the message a click arrived on.
func (ix *Ix) UpdateEmbedWithComponents(embed discord.Embed, components []discord.LayoutComponent) error {
	return ix.respond(discord.InteractionResponseTypeUpdateMessage, discord.MessageUpdate{
		Embeds: &[]discord.Embed{Bulleted(embed)}, Components: &components, Files: EmbedUploads(embed),
		Attachments: noAttachments(), AllowedMentions: noPings(),
	})
}

// RespondPanel, UpdatePanel, DeferPanelUpdate and FollowUpPanel are the
// panel helpers of the same names, for a Panel built from Parts.
func (ix *Ix) RespondPanel(p Panel) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Components: p.Layout(), Files: p.Uploads(),
		Flags: discord.MessageFlagEphemeral | discord.MessageFlagIsComponentsV2, AllowedMentions: noPings(),
	})
}

// RespondComponents answers privately with Components V2 laid out as
// given, for an answer that is not a panel: a role menu's reply carrying
// the next menu in a chain.
func (ix *Ix) RespondComponents(c []discord.LayoutComponent) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Components: c, Flags: discord.MessageFlagEphemeral | discord.MessageFlagIsComponentsV2, AllowedMentions: noPings(),
	})
}

// RespondPanelPublic posts p in the channel for everyone, for the one
// surface meant to be read by the whole server (/help post).
func (ix *Ix) RespondPanelPublic(p Panel) error {
	return ix.respond(discord.InteractionResponseTypeCreateMessage, discord.MessageCreate{
		Components: p.Layout(), Files: p.Uploads(), Flags: discord.MessageFlagIsComponentsV2, AllowedMentions: noPings(),
	})
}

// OnPrivateMessage is whether a click came from a message only the clicker
// can see. A click on a public one is answered with a private copy rather
// than by redrawing what everyone sees.
func (ix *Ix) OnPrivateMessage() bool {
	c, ok := ix.I.(discord.ComponentInteraction)
	return ok && c.Message.Flags.Has(discord.MessageFlagEphemeral)
}

func (ix *Ix) UpdatePanel(p Panel) error {
	c, flags := p.Layout(), discord.MessageFlagIsComponentsV2
	return ix.respond(discord.InteractionResponseTypeUpdateMessage, discord.MessageUpdate{
		Components: &c, Files: p.Uploads(), Attachments: noAttachments(), Flags: &flags, AllowedMentions: noPings(),
	})
}

func (ix *Ix) DeferPanelUpdate() error { return ix.DeferUpdate() }

func (ix *Ix) FollowUpPanel(p Panel) error {
	c := p.Layout()
	return ix.edit(discord.MessageUpdate{Components: &c, Files: p.Uploads(), Attachments: noAttachments(), AllowedMentions: noPings()})
}

// OpenModal answers with a form; see the core helper of the same name. A
// form Discord refuses is said so to the member: a button that opens
// nothing otherwise reads as merlin not responding, and only the log knew.
func (ix *Ix) OpenModal(customID, title string, fields ...discord.LayoutComponent) error {
	if r := []rune(title); len(r) > 45 {
		title = string(r[:45])
	}
	err := ix.respond(discord.InteractionResponseTypeModal, discord.ModalCreate{CustomID: customID, Title: title, Components: fields})
	if err != nil {
		ix.Tell("✗ That form could not open. This is merlin's fault, not yours; the operator can see why in the log.")
	}
	return err
}

// Args is LeafArgs: the invoked leaf's options by name. disgo has already
// walked the subcommand path, so this is its map.
func (ix *Ix) Args() map[string]discord.SlashCommandOption {
	if c, ok := ix.I.(discord.ApplicationCommandInteraction); ok {
		if d, ok := c.Data.(discord.SlashCommandInteractionData); ok {
			return d.Options
		}
	}
	return nil
}

// CustomID is a click's or a form's custom ID, "" for a command.
func (ix *Ix) CustomID() string {
	switch i := ix.I.(type) {
	case discord.ComponentInteraction:
		return i.Data.CustomID()
	case discord.ModalSubmitInteraction:
		return i.Data.CustomID
	}
	return ""
}

// Values is what a select submitted, entity picks as their IDs.
func (ix *Ix) Values() []string {
	c, ok := ix.I.(discord.ComponentInteraction)
	if !ok {
		return nil
	}
	var ids []snowflake.ID
	switch d := c.Data.(type) {
	case discord.StringSelectMenuInteractionData:
		return d.Values
	case discord.UserSelectMenuInteractionData:
		ids = d.Values
	case discord.RoleSelectMenuInteractionData:
		ids = d.Values
	case discord.ChannelSelectMenuInteractionData:
		ids = d.Values
	case discord.MentionableSelectMenuInteractionData:
		ids = d.Values
	}
	out := make([]string, len(ids))
	for n, id := range ids {
		out[n] = id.String()
	}
	return out
}

// FirstValue is the first value a select submitted, or "".
func (ix *Ix) FirstValue() string {
	if v := ix.Values(); len(v) > 0 {
		return v[0]
	}
	return ""
}

// ModalValues is ModalValues: a form's text inputs by custom ID.
func (ix *Ix) ModalValues() map[string]string {
	out := map[string]string{}
	m, ok := ix.I.(discord.ModalSubmitInteraction)
	if !ok {
		return out
	}
	for c := range m.Data.AllComponents() {
		if in, ok := c.(discord.TextInputComponent); ok {
			out[in.CustomID] = in.Value
		}
	}
	return out
}

// SelectDiff is SelectDiff: what a member changed on a select drawn with
// the current values preselected, diffed against what the message they
// clicked on really showed.
func (ix *Ix) SelectDiff(customID string) (added, removed []string) {
	var shown []string
	if c, ok := ix.I.(discord.ComponentInteraction); ok {
		for comp := range c.Message.AllComponents() {
			shown = append(shown, preselected(comp, customID)...)
		}
	}
	picked := ix.Values()
	for _, v := range picked {
		if !slices.Contains(shown, v) {
			added = append(added, v)
		}
	}
	for _, v := range shown {
		if !slices.Contains(picked, v) {
			removed = append(removed, v)
		}
	}
	return added, removed
}

// preselected is what comp drew as already picked, if it is the select
// customID.
func preselected(comp discord.Component, customID string) []string {
	var defaults []discord.SelectMenuDefaultValue
	switch m := comp.(type) {
	case discord.StringSelectMenuComponent:
		if m.CustomID != customID {
			return nil
		}
		var out []string
		for _, o := range m.Options {
			if o.Default {
				out = append(out, o.Value)
			}
		}
		return out
	case discord.UserSelectMenuComponent:
		if m.CustomID != customID {
			return nil
		}
		defaults = m.DefaultValues
	case discord.RoleSelectMenuComponent:
		if m.CustomID != customID {
			return nil
		}
		defaults = m.DefaultValues
	case discord.ChannelSelectMenuComponent:
		if m.CustomID != customID {
			return nil
		}
		defaults = m.DefaultValues
	case discord.MentionableSelectMenuComponent:
		if m.CustomID != customID {
			return nil
		}
		defaults = m.DefaultValues
	}
	out := make([]string, 0, len(defaults))
	for _, d := range defaults {
		out = append(out, d.ID.String())
	}
	return out
}

// ResolvedUser is the user a command's user option named, as Discord
// resolved it on the interaction; nil if it did not.
func (ix *Ix) ResolvedUser(id string) *discord.User {
	c, ok := ix.I.(discord.ApplicationCommandInteraction)
	if !ok {
		return nil
	}
	d, ok := c.Data.(discord.SlashCommandInteractionData)
	if !ok {
		return nil
	}
	for sf, u := range d.Resolved.Users {
		if sf.String() == id {
			return &u
		}
	}
	return nil
}
