package recaps

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// defaultFresh is how long a recap is shown again before a new one is
// written, where an admin has not said.
const defaultFresh = 60

// Config is one guild's settings. The zero value, off, is what a guild with
// no row has.
type Config struct {
	Enabled          bool
	ExemptChannelIDs []string
	// OptOutUserIDs are members whose messages are never read into a recap,
	// each put there by themselves.
	OptOutUserIDs []string
	Focus         string
	FreshMinutes  int
}

// Run is one recap: counts and cost, never words. A call that posted
// nothing has no MessageID.
type Run struct {
	GuildID, ChannelID, MessageID, Tier string
	CreatedAt                           time.Time
	WindowHours                         int
	Read, Kept, Sent, Highlights        int
	Cost                                float64
}

// Spend is what recaps cost over a stretch: posted recaps, every paid call
// (failed ones too), and what all of it cost.
type Spend struct {
	Recaps, Calls int
	Cost          float64
}

type Store interface {
	Config(ctx context.Context, guildID string) (Config, error)
	SetEnabled(ctx context.Context, guildID string, on bool) error
	SetExempt(ctx context.Context, guildID, channelID string, on bool) error
	SetOptOut(ctx context.Context, guildID, userID string, on bool) error
	SetFocus(ctx context.Context, guildID, focus string) error
	SetFresh(ctx context.Context, guildID string, minutes int) error
	AddRun(ctx context.Context, r Run) error
	// Latest is the last recap posted in channelID, or anywhere for "".
	Latest(ctx context.Context, guildID, channelID string) (Run, bool, error)
	// SpentSince counts every run since, posted or not.
	SpentSince(ctx context.Context, guildID string, since time.Time) (Spend, error)
	// PruneBefore is audit.Pruner.
	PruneBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

type pgStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) Store { return &pgStore{pool: pool} }

func (s *pgStore) Config(ctx context.Context, guildID string) (Config, error) {
	c := Config{FreshMinutes: defaultFresh}
	err := s.pool.QueryRow(ctx, `SELECT enabled, exempt_channel_ids, opt_out_user_ids, focus, fresh_minutes FROM recaps_config WHERE guild_id = $1`, guildID).
		Scan(&c.Enabled, &c.ExemptChannelIDs, &c.OptOutUserIDs, &c.Focus, &c.FreshMinutes)
	if errors.Is(err, pgx.ErrNoRows) {
		return Config{FreshMinutes: defaultFresh}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("recaps store: read config: %w", err)
	}
	return c, nil
}

// set writes one column. col is a literal from this file, never input.
func (s *pgStore) set(ctx context.Context, col, guildID string, v any) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO recaps_config (guild_id, `+col+`) VALUES ($1, $2)
		ON CONFLICT (guild_id) DO UPDATE SET `+col+` = EXCLUDED.`+col, guildID, v); err != nil {
		return fmt.Errorf("recaps store: set %s: %w", col, err)
	}
	return nil
}

func (s *pgStore) SetEnabled(ctx context.Context, guildID string, on bool) error {
	return s.set(ctx, "enabled", guildID, on)
}

func (s *pgStore) SetFocus(ctx context.Context, guildID, focus string) error {
	return s.set(ctx, "focus", guildID, focus)
}

func (s *pgStore) SetFresh(ctx context.Context, guildID string, minutes int) error {
	return s.set(ctx, "fresh_minutes", guildID, minutes)
}

func (s *pgStore) SetExempt(ctx context.Context, guildID, channelID string, on bool) error {
	return s.setMember(ctx, "exempt_channel_ids", guildID, channelID, on)
}

func (s *pgStore) SetOptOut(ctx context.Context, guildID, userID string, on bool) error {
	return s.setMember(ctx, "opt_out_user_ids", guildID, userID, on)
}

// setMember adds id to a list column or takes it off, in one statement, so
// two members opting out at once both land. col is one of the two literals
// above, never input.
func (s *pgStore) setMember(ctx context.Context, col, guildID, id string, on bool) error {
	list := `array_remove(c.` + col + `, $2)`
	if on {
		list = `array_append(` + list + `, $2)`
	}
	if _, err := s.pool.Exec(ctx, `INSERT INTO recaps_config AS c (guild_id, `+col+`)
		VALUES ($1, CASE WHEN $3 THEN ARRAY[$2::text] ELSE '{}'::text[] END)
		ON CONFLICT (guild_id) DO UPDATE SET `+col+` = `+list, guildID, id, on); err != nil {
		return fmt.Errorf("recaps store: set %s: %w", col, err)
	}
	return nil
}

func (s *pgStore) AddRun(ctx context.Context, r Run) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO recaps_runs (guild_id, channel_id, message_id, created_at, window_hours, tier,
		read_count, kept_count, sent_count, highlights, cost_usd) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11)`,
		r.GuildID, r.ChannelID, r.MessageID, r.CreatedAt, r.WindowHours, r.Tier, r.Read, r.Kept, r.Sent, r.Highlights, r.Cost); err != nil {
		return fmt.Errorf("recaps store: add run: %w", err)
	}
	return nil
}

func (s *pgStore) Latest(ctx context.Context, guildID, channelID string) (Run, bool, error) {
	r := Run{GuildID: guildID}
	err := s.pool.QueryRow(ctx, `SELECT channel_id, message_id, created_at, window_hours, tier, read_count, kept_count, sent_count, highlights, cost_usd
		FROM recaps_runs WHERE guild_id = $1 AND message_id <> '' AND ($2 = '' OR channel_id = $2) ORDER BY created_at DESC LIMIT 1`, guildID, channelID).
		Scan(&r.ChannelID, &r.MessageID, &r.CreatedAt, &r.WindowHours, &r.Tier, &r.Read, &r.Kept, &r.Sent, &r.Highlights, &r.Cost)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("recaps store: latest: %w", err)
	}
	return r, true, nil
}

func (s *pgStore) SpentSince(ctx context.Context, guildID string, since time.Time) (Spend, error) {
	var sp Spend
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE message_id <> ''), count(*) FILTER (WHERE cost_usd > 0), COALESCE(sum(cost_usd), 0)
		FROM recaps_runs WHERE guild_id = $1 AND created_at >= $2`, guildID, since).Scan(&sp.Recaps, &sp.Calls, &sp.Cost); err != nil {
		return Spend{}, fmt.Errorf("recaps store: spend: %w", err)
	}
	return sp, nil
}

func (s *pgStore) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM recaps_runs WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("recaps store: prune: %w", err)
	}
	return tag.RowsAffected(), nil
}
