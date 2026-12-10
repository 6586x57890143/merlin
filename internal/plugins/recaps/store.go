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
	// Notes are what feedback has taught, in the prompt of every recap, and
	// Candidate a rewrite of them waiting to compete (improve.go).
	Notes, Candidate string
	// RevisedAt, ProposedAt and TournamentAt are zero for never.
	RevisedAt, ProposedAt, TournamentAt time.Time
}

// Verdict is what members said of one posted recap.
type Verdict struct {
	ChannelID, MessageID string
	Useful, NotUseful    int
	// Noise is how many marked each highlight, by position.
	Noise map[int]int
}

// Wrong is how many highlights members marked wrong, of how many posted,
// and the recaps with the most marks, worst first.
type Wrong struct {
	Marked, Posted int
	Worst          []WrongRecap
}

// WrongRecap is one recap and how many marks it has, one a member a highlight.
type WrongRecap struct {
	ChannelID, MessageID string
	Marks                int
}

// worstRecaps is how many recaps Wrong names.
const worstRecaps = 3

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
	// Learning is the part of Cost spent on learning (improve.go).
	Learning float64
}

type Store interface {
	Config(ctx context.Context, guildID string) (Config, error)
	SetEnabled(ctx context.Context, guildID string, on bool) error
	SetExempt(ctx context.Context, guildID, channelID string, on bool) error
	SetOptOut(ctx context.Context, guildID, userID string, on bool) error
	// Pronouns are what members asked to be called, by user ID, never nil
	// without an error. SetPronouns sets a member's own; "" forgets them.
	Pronouns(ctx context.Context, guildID string) (map[string]string, error)
	SetPronouns(ctx context.Context, guildID, userID, pronouns string) error
	SetFocus(ctx context.Context, guildID, focus string) error
	SetFresh(ctx context.Context, guildID string, minutes int) error
	AddRun(ctx context.Context, r Run) error
	// Latest is the last recap posted in channelID, or anywhere for "".
	Latest(ctx context.Context, guildID, channelID string) (Run, bool, error)
	// SpentSince counts every run since, posted or not.
	SpentSince(ctx context.Context, guildID string, since time.Time) (Spend, error)
	// Posted is the recap posted as messageID, if it is one.
	Posted(ctx context.Context, guildID, messageID string) (Run, bool, error)
	// Vote records a member's word on a recap: useful when non-nil, noise
	// (replacing their last pick) when non-nil, the other left as it was
	// unless it predates the last change of notes. It returns their noise
	// marks as they now stand.
	Vote(ctx context.Context, guildID, messageID, userID string, useful *bool, noise []int, at time.Time) ([]int, error)
	// MarkWrong records which highlights a member says are wrong, replacing
	// their last pick and touching nothing else they said.
	MarkWrong(ctx context.Context, guildID, messageID, userID string, wrong []int, at time.Time) error
	// WrongSince is what members marked wrong of the recaps posted since.
	WrongSince(ctx context.Context, guildID string, since time.Time) (Wrong, error)
	// Verdicts are what members said since, recap by recap, newest first.
	Verdicts(ctx context.Context, guildID string, since time.Time) ([]Verdict, error)
	// Voters is how many members have said anything since, of the recaps
	// posted as messageIDs, or of any for nil.
	Voters(ctx context.Context, guildID string, since time.Time, messageIDs []string) (int, error)
	// Stamp starts a proposal at at, if the config is still as read: no
	// reset, win or other proposal since. Propose sets notes as the candidate
	// of the proposal stamped at at, if nothing has moved since.
	Stamp(ctx context.Context, guildID string, read Config, at time.Time) (bool, error)
	Propose(ctx context.Context, guildID, notes string, at time.Time) (bool, error)
	// Settle ends candidate's tournament: adopted or dropped. It does
	// nothing if the candidate is no longer the one that competed.
	Settle(ctx context.Context, guildID, candidate string, adopt bool, at time.Time) (bool, error)
	// Played notes a tournament that settled nothing, if candidate still waits.
	Played(ctx context.Context, guildID, candidate string, at time.Time) error
	// ResetNotes clears the notes and counts only feedback after at.
	ResetNotes(ctx context.Context, guildID string, at time.Time) error
	// PruneBefore is audit.Pruner.
	PruneBefore(ctx context.Context, cutoff time.Time) (int64, error)
}

type pgStore struct{ pool *pgxpool.Pool }

func NewPostgresStore(pool *pgxpool.Pool) Store { return &pgStore{pool: pool} }

func (s *pgStore) Config(ctx context.Context, guildID string) (Config, error) {
	c := Config{FreshMinutes: defaultFresh}
	var revised, proposed, played *time.Time
	err := s.pool.QueryRow(ctx, `SELECT enabled, exempt_channel_ids, opt_out_user_ids, focus, fresh_minutes, notes, candidate_notes,
		notes_revised_at, proposed_at, tournament_at FROM recaps_config WHERE guild_id = $1`, guildID).
		Scan(&c.Enabled, &c.ExemptChannelIDs, &c.OptOutUserIDs, &c.Focus, &c.FreshMinutes, &c.Notes, &c.Candidate, &revised, &proposed, &played)
	if errors.Is(err, pgx.ErrNoRows) {
		return Config{FreshMinutes: defaultFresh}, nil
	}
	if err != nil {
		return Config{}, fmt.Errorf("recaps store: read config: %w", err)
	}
	for _, t := range []struct {
		from *time.Time
		to   *time.Time
	}{{revised, &c.RevisedAt}, {proposed, &c.ProposedAt}, {played, &c.TournamentAt}} {
		if t.from != nil {
			*t.to = t.from.UTC()
		}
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

func (s *pgStore) Pronouns(ctx context.Context, guildID string) (map[string]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id, pronouns FROM recaps_pronouns WHERE guild_id = $1`, guildID)
	if err != nil {
		return nil, fmt.Errorf("recaps store: pronouns: %w", err)
	}
	out := map[string]string{}
	var id, set string
	if _, err := pgx.ForEachRow(rows, []any{&id, &set}, func() error {
		out[id] = set
		return nil
	}); err != nil {
		return nil, fmt.Errorf("recaps store: pronouns: %w", err)
	}
	return out, nil
}

func (s *pgStore) SetPronouns(ctx context.Context, guildID, userID, pronouns string) error {
	q, args := `DELETE FROM recaps_pronouns WHERE guild_id = $1 AND user_id = $2`, []any{guildID, userID}
	if pronouns != "" {
		q, args = `INSERT INTO recaps_pronouns (guild_id, user_id, pronouns) VALUES ($1, $2, $3)
			ON CONFLICT (guild_id, user_id) DO UPDATE SET pronouns = EXCLUDED.pronouns`, append(args, pronouns)
	}
	if _, err := s.pool.Exec(ctx, q, args...); err != nil {
		return fmt.Errorf("recaps store: set pronouns: %w", err)
	}
	return nil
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
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FILTER (WHERE message_id <> ''), count(*) FILTER (WHERE cost_usd > 0 AND tier <> 'learning'), COALESCE(sum(cost_usd), 0),
		COALESCE(sum(cost_usd) FILTER (WHERE tier = 'learning'), 0)
		FROM recaps_runs WHERE guild_id = $1 AND created_at >= $2`, guildID, since).Scan(&sp.Recaps, &sp.Calls, &sp.Cost, &sp.Learning); err != nil {
		return Spend{}, fmt.Errorf("recaps store: spend: %w", err)
	}
	return sp, nil
}

func (s *pgStore) PruneBefore(ctx context.Context, cutoff time.Time) (int64, error) {
	tag, err := s.pool.Exec(ctx, `DELETE FROM recaps_runs WHERE created_at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("recaps store: prune: %w", err)
	}
	votes, err := s.pool.Exec(ctx, `DELETE FROM recaps_feedback WHERE at < $1`, cutoff)
	if err != nil {
		return 0, fmt.Errorf("recaps store: prune feedback: %w", err)
	}
	return tag.RowsAffected() + votes.RowsAffected(), nil
}

func (s *pgStore) Posted(ctx context.Context, guildID, messageID string) (Run, bool, error) {
	r := Run{GuildID: guildID, MessageID: messageID}
	err := s.pool.QueryRow(ctx, `SELECT channel_id, created_at, highlights FROM recaps_runs WHERE guild_id = $1 AND message_id = $2`,
		guildID, messageID).Scan(&r.ChannelID, &r.CreatedAt, &r.Highlights)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, fmt.Errorf("recaps store: posted: %w", err)
	}
	return r, true, nil
}

func (s *pgStore) Vote(ctx context.Context, guildID, messageID, userID string, useful *bool, noise []int, at time.Time) ([]int, error) {
	if noise == nil && useful == nil {
		return nil, nil
	}
	n := noise
	if n == nil {
		n = []int{}
	}
	// A pick replaces the member's last; what they said before the notes
	// last changed is cleared rather than carried past it by a new click.
	var kept []int32
	if err := s.pool.QueryRow(ctx, `INSERT INTO recaps_feedback AS f (guild_id, message_id, user_id, useful, noise, at)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (guild_id, message_id, user_id) DO UPDATE SET
			useful = COALESCE(EXCLUDED.useful, CASE WHEN f.at < (SELECT COALESCE(GREATEST(notes_revised_at, tournament_at), '-infinity') FROM recaps_config WHERE guild_id = $1)
				THEN NULL ELSE f.useful END),
			noise = CASE WHEN $7 THEN EXCLUDED.noise
				WHEN f.at < (SELECT COALESCE(GREATEST(notes_revised_at, tournament_at), '-infinity') FROM recaps_config WHERE guild_id = $1) THEN '{}'
				ELSE f.noise END,
			at = EXCLUDED.at
		RETURNING noise`, guildID, messageID, userID, useful, n, at, noise != nil).Scan(&kept); err != nil {
		return nil, fmt.Errorf("recaps store: vote: %w", err)
	}
	out := make([]int, len(kept))
	for i, k := range kept {
		out[i] = int(k)
	}
	return out, nil
}

func (s *pgStore) MarkWrong(ctx context.Context, guildID, messageID, userID string, wrong []int, at time.Time) error {
	// at is when they voted for the notes, so an existing row keeps its own.
	if _, err := s.pool.Exec(ctx, `INSERT INTO recaps_feedback (guild_id, message_id, user_id, wrong, at) VALUES ($1, $2, $3, $4, $5)
		ON CONFLICT (guild_id, message_id, user_id) DO UPDATE SET wrong = EXCLUDED.wrong`, guildID, messageID, userID, wrong, at); err != nil {
		return fmt.Errorf("recaps store: mark wrong: %w", err)
	}
	return nil
}

func (s *pgStore) WrongSince(ctx context.Context, guildID string, since time.Time) (Wrong, error) {
	var w Wrong
	if err := s.pool.QueryRow(ctx, `SELECT COALESCE(sum(highlights), 0) FROM recaps_runs
		WHERE guild_id = $1 AND message_id <> '' AND created_at >= $2`, guildID, since).Scan(&w.Posted); err != nil {
		return Wrong{}, fmt.Errorf("recaps store: wrong: %w", err)
	}
	rows, err := s.pool.Query(ctx, `SELECT r.channel_id, r.message_id, count(DISTINCT i), count(*)
		FROM recaps_feedback f JOIN recaps_runs r ON r.guild_id = f.guild_id AND r.message_id = f.message_id, unnest(f.wrong) AS i
		WHERE f.guild_id = $1 AND r.created_at >= $2
		GROUP BY r.channel_id, r.message_id, r.created_at ORDER BY count(*) DESC, r.created_at DESC`, guildID, since)
	if err != nil {
		return Wrong{}, fmt.Errorf("recaps store: wrong: %w", err)
	}
	var r WrongRecap
	var marked int
	if _, err := pgx.ForEachRow(rows, []any{&r.ChannelID, &r.MessageID, &marked, &r.Marks}, func() error {
		if w.Marked += marked; len(w.Worst) < worstRecaps {
			w.Worst = append(w.Worst, r)
		}
		return nil
	}); err != nil {
		return Wrong{}, fmt.Errorf("recaps store: wrong: %w", err)
	}
	return w, nil
}

func (s *pgStore) Verdicts(ctx context.Context, guildID string, since time.Time) ([]Verdict, error) {
	rows, err := s.pool.Query(ctx, `SELECT r.channel_id, f.message_id, f.useful, f.noise FROM recaps_feedback f
		JOIN recaps_runs r ON r.guild_id = f.guild_id AND r.message_id = f.message_id
		WHERE f.guild_id = $1 AND f.at >= $2 AND r.created_at >= $2 AND (f.useful IS NOT NULL OR cardinality(f.noise) > 0)
		ORDER BY r.created_at DESC`, guildID, since)
	if err != nil {
		return nil, fmt.Errorf("recaps store: verdicts: %w", err)
	}
	var out []Verdict
	at := map[string]int{}
	var channel, message string
	var useful *bool
	var noise []int32
	if _, err := pgx.ForEachRow(rows, []any{&channel, &message, &useful, &noise}, func() error {
		i, ok := at[message]
		if !ok {
			i = len(out)
			at[message] = i
			out = append(out, Verdict{ChannelID: channel, MessageID: message, Noise: map[int]int{}})
		}
		v := &out[i]
		if useful != nil && *useful {
			v.Useful++
		} else if useful != nil {
			v.NotUseful++
		}
		for _, n := range noise {
			v.Noise[int(n)]++
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("recaps store: verdicts: %w", err)
	}
	return out, nil
}

func (s *pgStore) Stamp(ctx context.Context, guildID string, read Config, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE recaps_config SET proposed_at = $2
		WHERE guild_id = $1 AND candidate_notes = '' AND proposed_at IS NOT DISTINCT FROM $3 AND notes_revised_at IS NOT DISTINCT FROM $4`,
		guildID, at, nullTime(read.ProposedAt), nullTime(read.RevisedAt))
	if err != nil {
		return false, fmt.Errorf("recaps store: stamp: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

// nullTime is t for a nullable column: NULL for never.
func nullTime(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

func (s *pgStore) Settle(ctx context.Context, guildID, candidate string, adopt bool, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE recaps_config SET
			notes = CASE WHEN $3 THEN candidate_notes ELSE notes END,
			notes_revised_at = CASE WHEN $3 THEN $4 ELSE notes_revised_at END,
			candidate_notes = '', tournament_at = $4
		WHERE guild_id = $1 AND candidate_notes = $2`, guildID, candidate, adopt, at)
	if err != nil {
		return false, fmt.Errorf("recaps store: settle: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *pgStore) ResetNotes(ctx context.Context, guildID string, at time.Time) error {
	if _, err := s.pool.Exec(ctx, `UPDATE recaps_config SET notes = '', candidate_notes = '', notes_revised_at = $2, proposed_at = NULL, tournament_at = NULL
		WHERE guild_id = $1`, guildID, at); err != nil {
		return fmt.Errorf("recaps store: reset notes: %w", err)
	}
	return nil
}

func (s *pgStore) Played(ctx context.Context, guildID, candidate string, at time.Time) error {
	if _, err := s.pool.Exec(ctx, `UPDATE recaps_config SET tournament_at = $2 WHERE guild_id = $1 AND candidate_notes = $3`, guildID, at, candidate); err != nil {
		return fmt.Errorf("recaps store: played: %w", err)
	}
	return nil
}

func (s *pgStore) Voters(ctx context.Context, guildID string, since time.Time, messageIDs []string) (int, error) {
	var n int
	if err := s.pool.QueryRow(ctx, `SELECT count(DISTINCT f.user_id) FROM recaps_feedback f
		JOIN recaps_runs r ON r.guild_id = f.guild_id AND r.message_id = f.message_id
		WHERE f.guild_id = $1 AND f.at >= $2 AND r.created_at >= $2 AND (f.useful IS NOT NULL OR cardinality(f.noise) > 0)
			AND ($3::text[] IS NULL OR f.message_id = ANY($3))`,
		guildID, since, messageIDs).Scan(&n); err != nil {
		return 0, fmt.Errorf("recaps store: voters: %w", err)
	}
	return n, nil
}

func (s *pgStore) Propose(ctx context.Context, guildID, notes string, at time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `UPDATE recaps_config SET candidate_notes = $2
		WHERE guild_id = $1 AND proposed_at = $3 AND candidate_notes = ''`, guildID, notes, at)
	if err != nil {
		return false, fmt.Errorf("recaps store: propose: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}
