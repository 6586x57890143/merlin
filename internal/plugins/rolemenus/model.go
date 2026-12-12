package rolemenus

import (
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/disgoorg/disgo/discord"
	"github.com/disgoorg/snowflake/v2"
)

// Style is how members pick from a menu.
type Style string

const (
	StyleButtons   Style = "buttons"
	StyleDropdown  Style = "dropdown"
	StyleReactions Style = "reactions"
)

// Mode is what a pick does.
type Mode string

const (
	// ModeToggle adds an option a member lacks and removes one they hold.
	ModeToggle Mode = "toggle"
	// ModeOne keeps a member to one option: picking another swaps it in.
	// A faction pool is a one-of menu.
	ModeOne Mode = "one"
	// ModeAddOnly hands roles out and never takes them back: a rules
	// agreement, a verified role.
	ModeAddOnly Mode = "add_only"
)

var (
	styles = []Style{StyleButtons, StyleDropdown, StyleReactions}
	modes  = []Mode{ModeToggle, ModeOne, ModeAddOnly}
)

// Discord's limits, and merlin's own, on a menu. Every one is checked when
// the menu is saved (validate), not when it is posted: a card Discord
// refuses is a card that never appears, and the admin who built it is long
// gone from the panel by then.
const (
	maxNameLen        = 32
	maxTitleLen       = 200
	maxBodyLen        = 2000
	maxLabelLen       = 80 // a button's or a select option's label
	maxDescriptionLen = 100
	maxBundle         = 5 // roles one option hands out
	maxRequires       = 5
	maxButtons        = 25 // five rows of five
	selectSize        = 25 // options in one dropdown
	maxSelects        = 4
	maxDropdown       = selectSize * maxSelects
	maxReactions      = 20 // Discord's cap on distinct reactions on a message
	maxCooldown       = 30 * 24 * time.Hour
)

// Option is one thing a member can pick: a label, an emoji, and the roles
// it hands out together (a bundle).
type Option struct {
	// Key is the option's stable name inside its menu, what a button's
	// CustomID and a pick row carry: renaming or reordering options never
	// changes it, so a card posted last month still answers.
	Key         string   `json:"key"`
	Label       string   `json:"label"`
	Description string   `json:"description,omitempty"`
	Emoji       string   `json:"emoji,omitempty"`
	RoleIDs     []string `json:"roles"`
	// Requires is a role a member must already hold to pick this option:
	// a faction before that faction's own sub-roles.
	Requires string `json:"requires,omitempty"`
}

// Spec is everything an admin defines about a menu, stored whole.
type Spec struct {
	Title string `json:"title"`
	Body  string `json:"body,omitempty"`
	Color int    `json:"color,omitempty"`
	Style Style  `json:"style"`
	Mode  Mode   `json:"mode"`
	// MaxPicks caps how many options one member may hold, 0 for no cap.
	// A one-of menu is one by definition and ignores it.
	MaxPicks int `json:"max_picks,omitempty"`
	// Cooldown is how long after picking a one-of option a member must
	// wait before switching to another. Seconds, so the JSON reads plainly.
	CooldownSeconds int64 `json:"cooldown_seconds,omitempty"`
	// Requires is roles of which a member must hold at least one to use
	// the menu at all.
	Requires []string `json:"requires,omitempty"`
	// Next is the menu offered after a pick here, 0 for none: a chain.
	Next    int64    `json:"next,omitempty"`
	Options []Option `json:"options"`
	// Strict takes a menu's roles back from members who lose the role
	// they required (enforced on member updates, posted menus only). Off
	// by default: a requirement otherwise gates adding only.
	Strict bool `json:"strict,omitempty"`
	// LastKey numbers options, so a deleted option's key is never reused
	// by a new one that a stale pick row would then point at.
	LastKey int `json:"last_key,omitempty"`
}

// Menu is a stored menu.
type Menu struct {
	ID      int64
	GuildID string
	Name    string
	Spec
	BannerName           string
	ChannelID, MessageID string
	Version              int
}

// Cooldown is Spec.CooldownSeconds as a duration.
func (s Spec) Cooldown() time.Duration { return time.Duration(s.CooldownSeconds) * time.Second }

// Option is the option keyed key.
func (s Spec) Option(key string) (Option, bool) {
	for _, o := range s.Options {
		if o.Key == key {
			return o, true
		}
	}
	return Option{}, false
}

// newKey is a fresh option key.
func (s *Spec) newKey() string {
	s.LastKey++
	return "o" + strconv.Itoa(s.LastKey)
}

// Posted is whether the menu has a card in a channel.
func (m Menu) Posted() bool { return m.ChannelID != "" && m.MessageID != "" }

// namePattern is what a menu may be called: short, lowercase, and safe in
// an autocomplete list and a log line.
var namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)

func validateName(name string) error {
	if len(name) == 0 || len(name) > maxNameLen || !namePattern.MatchString(name) {
		return fmt.Errorf("a menu's name is 1 to %d lowercase letters, digits, - or _", maxNameLen)
	}
	return nil
}

// validate is every limit on s, so a menu that saves is one Discord will
// draw.
func (s Spec) validate() error {
	if !slices.Contains(styles, s.Style) {
		return fmt.Errorf("unknown style %q", s.Style)
	}
	if !slices.Contains(modes, s.Mode) {
		return fmt.Errorf("unknown mode %q", s.Mode)
	}
	if strings.TrimSpace(s.Title) == "" {
		return errors.New("a menu needs a title")
	}
	if n := utf8.RuneCountInString(s.Title); n > maxTitleLen {
		return fmt.Errorf("the title is %d characters; the most is %d", n, maxTitleLen)
	}
	if n := utf8.RuneCountInString(s.Body); n > maxBodyLen {
		return fmt.Errorf("the text is %d characters; the most is %d", n, maxBodyLen)
	}
	if s.Color < 0 || s.Color > 0xFFFFFF {
		return errors.New("the colour is not a colour")
	}
	if s.MaxPicks < 0 || s.MaxPicks > maxDropdown {
		return errors.New("the most picks is out of range")
	}
	if s.CooldownSeconds < 0 || s.Cooldown() > maxCooldown {
		return fmt.Errorf("the switch cooldown is at most %d days", int(maxCooldown/(24*time.Hour)))
	}
	if len(s.Requires) > maxRequires {
		return fmt.Errorf("a menu can require at most %d roles", maxRequires)
	}
	if limit := s.optionLimit(); len(s.Options) > limit {
		return fmt.Errorf("a %s menu holds at most %d options; this one has %d", s.Style, limit, len(s.Options))
	}
	keys, emoji := map[string]bool{}, map[string]bool{}
	for _, o := range s.Options {
		if o.Key == "" || keys[o.Key] {
			return fmt.Errorf("option %q has a missing or repeated key", o.Label)
		}
		keys[o.Key] = true
		if err := o.validate(); err != nil {
			return err
		}
		if s.Style == StyleReactions {
			if o.Emoji == "" {
				return fmt.Errorf("option %q needs an emoji: a reaction menu is picked by emoji", o.Label)
			}
			if r := reactionKey(o.Emoji); emoji[r] {
				return fmt.Errorf("two options share the emoji %s", o.Emoji)
			} else {
				emoji[r] = true
			}
		}
	}
	return nil
}

func (s Spec) optionLimit() int {
	switch s.Style {
	case StyleDropdown:
		return maxDropdown
	case StyleReactions:
		return maxReactions
	}
	return maxButtons
}

func (o Option) validate() error {
	if strings.TrimSpace(o.Label) == "" {
		return errors.New("every option needs a label")
	}
	if n := utf8.RuneCountInString(o.Label); n > maxLabelLen {
		return fmt.Errorf("the label %q is %d characters; the most is %d", o.Label, n, maxLabelLen)
	}
	if n := utf8.RuneCountInString(o.Description); n > maxDescriptionLen {
		return fmt.Errorf("the description of %q is %d characters; the most is %d", o.Label, n, maxDescriptionLen)
	}
	if len(o.RoleIDs) == 0 || len(o.RoleIDs) > maxBundle {
		return fmt.Errorf("option %q hands out 1 to %d roles", o.Label, maxBundle)
	}
	ids := slices.Clone(o.RoleIDs)
	if o.Requires != "" {
		ids = append(ids, o.Requires)
	}
	for _, id := range ids {
		if _, err := snowflake.Parse(id); err != nil {
			return fmt.Errorf("option %q names a role that is not a role", o.Label)
		}
	}
	if o.Requires != "" && slices.Contains(o.RoleIDs, o.Requires) {
		return fmt.Errorf("option %q cannot require a role it hands out", o.Label)
	}
	if o.Emoji != "" {
		if _, err := parseEmoji(o.Emoji); err != nil {
			return fmt.Errorf("option %q: %w", o.Label, err)
		}
	}
	return nil
}

// customEmoji is a server or app emoji as Discord writes it in a message:
// <:name:id>, or <a:name:id> when animated.
var customEmoji = regexp.MustCompile(`^<(a?):([A-Za-z0-9_]{2,32}):([0-9]{15,21})>$`)

// parseEmoji reads what an admin typed as an emoji: a custom emoji as
// Discord writes it, or a short run of unicode with no letters or spaces,
// which is as close as merlin gets to knowing it is an emoji without a
// table of them. Discord is the final judge: a card it refuses is reported
// and the edit undone (see saveAndRedraw).
func parseEmoji(s string) (discord.ComponentEmoji, error) {
	s = strings.TrimSpace(s)
	if m := customEmoji.FindStringSubmatch(s); m != nil {
		id, err := snowflake.Parse(m[3])
		if err != nil {
			return discord.ComponentEmoji{}, errors.New("that custom emoji has a broken ID")
		}
		return discord.ComponentEmoji{ID: id, Name: m[2], Animated: m[1] == "a"}, nil
	}
	if s == "" || utf8.RuneCountInString(s) > 10 {
		return discord.ComponentEmoji{}, errors.New("that is not one emoji")
	}
	// Every emoji has a character past ASCII; "1" or "!!" are not emoji.
	if !strings.ContainsFunc(s, func(r rune) bool { return r > unicode.MaxASCII }) {
		return discord.ComponentEmoji{}, errors.New("that is not one emoji: paste the emoji itself, or a custom one as <:name:id>")
	}
	for _, r := range s {
		if unicode.IsLetter(r) || unicode.IsSpace(r) || r == '<' || r == '>' || r == ':' {
			return discord.ComponentEmoji{}, errors.New("that is not one emoji: paste the emoji itself, or a custom one as <:name:id>")
		}
	}
	return discord.ComponentEmoji{Name: s}, nil
}

// reactionKey is an emoji as the reaction endpoints and events name it:
// name:id for a custom emoji, the character itself otherwise.
func reactionKey(s string) string {
	e, err := parseEmoji(s)
	if err != nil {
		return s
	}
	if e.ID != 0 {
		return e.Name + ":" + e.ID.String()
	}
	return e.Name
}

// matchKey is what identifies an emoji when a reaction comes in: a custom
// emoji's ID alone (renaming it must not break the menu), a unicode one
// without its variation selector (clients send "❤" and "❤️"
// alike).
func matchKey(s string) string {
	e, err := parseEmoji(s)
	if err != nil {
		return s
	}
	if e.ID != 0 {
		return e.ID.String()
	}
	return strings.ReplaceAll(e.Name, "️", "")
}

// eventReactionKey is matchKey for an emoji as a reaction event carries it.
func eventReactionKey(e discord.PartialEmoji) string {
	switch {
	case e.ID != nil:
		return e.ID.String()
	case e.Name != nil:
		return strings.ReplaceAll(*e.Name, "️", "")
	}
	return ""
}

// optionByReaction is the option a reaction picks.
func (s Spec) optionByReaction(key string) (Option, bool) {
	for _, o := range s.Options {
		if o.Emoji != "" && matchKey(o.Emoji) == key {
			return o, true
		}
	}
	return Option{}, false
}

// allRoles is every role the menu's options hand out.
func (s Spec) allRoles() []string {
	var out []string
	for _, o := range s.Options {
		for _, r := range o.RoleIDs {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// parseColor reads "#3A7DBA", "3a7dba" or "" (no colour).
func parseColor(s string) (int, error) {
	s = strings.TrimPrefix(strings.TrimSpace(s), "#")
	if s == "" {
		return 0, nil
	}
	v, err := strconv.ParseUint(s, 16, 32)
	if err != nil || len(s) != 6 {
		return 0, errors.New("a colour is six hex digits, like #3A7DBA")
	}
	return int(v), nil
}

func formatColor(c int) string {
	if c == 0 {
		return ""
	}
	return fmt.Sprintf("#%06X", c)
}
