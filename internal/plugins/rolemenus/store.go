package rolemenus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrConflict is a save whose menu changed since it was read: another
// admin got there first. Nothing was written; redraw and try again.
var ErrConflict = errors.New("rolemenus: the menu changed while you were editing it")

// ErrNameTaken is a menu named like another in the same guild.
var ErrNameTaken = errors.New("rolemenus: a menu by that name already exists")

// Pick is one member's record on a one-of menu (migration 0060).
type Pick struct {
	MenuID    int64
	UserID    string
	OptionKey string // "" once they have left every option
	PickedAt  time.Time
	Adopted   bool
}

// Welcome is where a new member is pointed: the menu, and the channel
// merlin asks in when their DMs are shut.
type Welcome struct {
	MenuID    int64
	ChannelID string
}

// Store is the plugin's persistence.
type Store interface {
	// Menus is every menu in guildID, banners left out.
	Menus(ctx context.Context, guildID string) ([]Menu, error)
	// CreateMenu stores a new menu and returns it with its ID.
	CreateMenu(ctx context.Context, m Menu) (Menu, error)
	// SaveMenu writes m's name and spec over the stored menu if it is still
	// at m.Version, and returns it at its new version; ErrConflict if not.
	SaveMenu(ctx context.Context, m Menu) (Menu, error)
	// SetPosted records where the menu's card is; "" for both when it has
	// none.
	SetPosted(ctx context.Context, guildID string, id int64, channelID, messageID string) error
	DeleteMenu(ctx context.Context, guildID string, id int64) error
	// Banner is the menu's banner image, nil when it has none.
	Banner(ctx context.Context, guildID string, id int64) ([]byte, string, error)
	// SetBanner replaces the banner; nil data clears it.
	SetBanner(ctx context.Context, guildID string, id int64, data []byte, name string) error

	// Pick is userID's record on a one-of menu.
	Pick(ctx context.Context, menuID int64, userID string) (Pick, bool, error)
	// SetPick upserts a record.
	SetPick(ctx context.Context, guildID string, p Pick) error
	// Picks is every record on a menu.
	Picks(ctx context.Context, menuID int64) ([]Pick, error)
	// AdoptPicks records each user in picks (user -> option key) as having
	// picked it at at, adopted, where they have no record yet, and returns
	// how many were new.
	AdoptPicks(ctx context.Context, guildID string, menuID int64, picks map[string]string, at time.Time) (int, error)
	// DeletePick forgets userID on a menu.
	DeletePick(ctx context.Context, menuID int64, userID string) error

	Welcome(ctx context.Context, guildID string) (Welcome, bool, error)
	// SetWelcome points new members at a menu; a zero MenuID turns it off.
	SetWelcome(ctx context.Context, guildID string, w Welcome) error
}

type pgStore struct{ pool *pgxpool.Pool }

// NewPostgresStore backs Store with the tables of migration 0060.
func NewPostgresStore(pool *pgxpool.Pool) Store { return &pgStore{pool: pool} }

func (s *pgStore) Menus(ctx context.Context, guildID string) ([]Menu, error) {
	rows, err := s.pool.Query(ctx, `SELECT id, name, spec, banner_name, channel_id, message_id, version
		FROM rolemenus WHERE guild_id = $1 ORDER BY name`, guildID)
	if err != nil {
		return nil, fmt.Errorf("rolemenus store: list: %w", err)
	}
	defer rows.Close()
	var out []Menu
	for rows.Next() {
		m := Menu{GuildID: guildID}
		var raw []byte
		if err := rows.Scan(&m.ID, &m.Name, &raw, &m.BannerName, &m.ChannelID, &m.MessageID, &m.Version); err != nil {
			return nil, fmt.Errorf("rolemenus store: list: %w", err)
		}
		if err := json.Unmarshal(raw, &m.Spec); err != nil {
			return nil, fmt.Errorf("rolemenus store: menu %d: %w", m.ID, err)
		}
		out = append(out, m)
	}
	return out, rows.Err()
}

func uniqueViolation(err error) bool {
	pe, ok := errors.AsType[*pgconn.PgError](err)
	return ok && pe.Code == "23505"
}

func (s *pgStore) CreateMenu(ctx context.Context, m Menu) (Menu, error) {
	raw, err := json.Marshal(m.Spec)
	if err != nil {
		return m, err
	}
	err = s.pool.QueryRow(ctx, `INSERT INTO rolemenus (guild_id, name, spec) VALUES ($1, $2, $3) RETURNING id, version`,
		m.GuildID, m.Name, raw).Scan(&m.ID, &m.Version)
	if uniqueViolation(err) {
		return m, ErrNameTaken
	}
	if err != nil {
		return m, fmt.Errorf("rolemenus store: create: %w", err)
	}
	return m, nil
}

func (s *pgStore) SaveMenu(ctx context.Context, m Menu) (Menu, error) {
	raw, err := json.Marshal(m.Spec)
	if err != nil {
		return m, err
	}
	err = s.pool.QueryRow(ctx, `UPDATE rolemenus SET name = $3, spec = $4, version = version + 1, updated_at = now()
		WHERE guild_id = $1 AND id = $2 AND version = $5 RETURNING version`,
		m.GuildID, m.ID, m.Name, raw, m.Version).Scan(&m.Version)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return m, ErrConflict
	case uniqueViolation(err):
		return m, ErrNameTaken
	case err != nil:
		return m, fmt.Errorf("rolemenus store: save: %w", err)
	}
	return m, nil
}

func (s *pgStore) SetPosted(ctx context.Context, guildID string, id int64, channelID, messageID string) error {
	if _, err := s.pool.Exec(ctx, `UPDATE rolemenus SET channel_id = $3, message_id = $4 WHERE guild_id = $1 AND id = $2`,
		guildID, id, channelID, messageID); err != nil {
		return fmt.Errorf("rolemenus store: set posted: %w", err)
	}
	return nil
}

func (s *pgStore) DeleteMenu(ctx context.Context, guildID string, id int64) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM rolemenus WHERE guild_id = $1 AND id = $2`, guildID, id); err != nil {
		return fmt.Errorf("rolemenus store: delete: %w", err)
	}
	return nil
}

func (s *pgStore) Banner(ctx context.Context, guildID string, id int64) ([]byte, string, error) {
	var data []byte
	var name string
	err := s.pool.QueryRow(ctx, `SELECT banner, banner_name FROM rolemenus WHERE guild_id = $1 AND id = $2`, guildID, id).Scan(&data, &name)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, "", fmt.Errorf("rolemenus store: banner: %w", err)
	}
	return data, name, nil
}

func (s *pgStore) SetBanner(ctx context.Context, guildID string, id int64, data []byte, name string) error {
	if data == nil {
		name = ""
	}
	if _, err := s.pool.Exec(ctx, `UPDATE rolemenus SET banner = $3, banner_name = $4 WHERE guild_id = $1 AND id = $2`,
		guildID, id, data, name); err != nil {
		return fmt.Errorf("rolemenus store: set banner: %w", err)
	}
	return nil
}

func (s *pgStore) Pick(ctx context.Context, menuID int64, userID string) (Pick, bool, error) {
	p := Pick{MenuID: menuID, UserID: userID}
	err := s.pool.QueryRow(ctx, `SELECT option_key, picked_at, adopted FROM rolemenu_picks WHERE menu_id = $1 AND user_id = $2`,
		menuID, userID).Scan(&p.OptionKey, &p.PickedAt, &p.Adopted)
	if errors.Is(err, pgx.ErrNoRows) {
		return p, false, nil
	}
	if err != nil {
		return p, false, fmt.Errorf("rolemenus store: pick: %w", err)
	}
	return p, true, nil
}

func (s *pgStore) SetPick(ctx context.Context, guildID string, p Pick) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO rolemenu_picks (menu_id, guild_id, user_id, option_key, picked_at, adopted)
		VALUES ($1, $2, $3, $4, $5, $6)
		ON CONFLICT (menu_id, user_id) DO UPDATE SET option_key = $4, picked_at = $5, adopted = $6`,
		p.MenuID, guildID, p.UserID, p.OptionKey, p.PickedAt, p.Adopted); err != nil {
		return fmt.Errorf("rolemenus store: set pick: %w", err)
	}
	return nil
}

func (s *pgStore) Picks(ctx context.Context, menuID int64) ([]Pick, error) {
	rows, err := s.pool.Query(ctx, `SELECT menu_id, user_id, option_key, picked_at, adopted FROM rolemenu_picks WHERE menu_id = $1`, menuID)
	if err != nil {
		return nil, fmt.Errorf("rolemenus store: picks: %w", err)
	}
	out, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (Pick, error) {
		var p Pick
		err := r.Scan(&p.MenuID, &p.UserID, &p.OptionKey, &p.PickedAt, &p.Adopted)
		return p, err
	})
	if err != nil {
		return nil, fmt.Errorf("rolemenus store: picks: %w", err)
	}
	return out, nil
}

func (s *pgStore) AdoptPicks(ctx context.Context, guildID string, menuID int64, picks map[string]string, at time.Time) (int, error) {
	if len(picks) == 0 {
		return 0, nil
	}
	users, keys := make([]string, 0, len(picks)), make([]string, 0, len(picks))
	for u, k := range picks {
		users, keys = append(users, u), append(keys, k)
	}
	tag, err := s.pool.Exec(ctx, `INSERT INTO rolemenu_picks (menu_id, guild_id, user_id, option_key, picked_at, adopted)
		SELECT $1, $2, u, k, $5, true FROM unnest($3::text[], $4::text[]) AS t(u, k)
		ON CONFLICT (menu_id, user_id) DO NOTHING`, menuID, guildID, users, keys, at)
	if err != nil {
		return 0, fmt.Errorf("rolemenus store: adopt: %w", err)
	}
	return int(tag.RowsAffected()), nil
}

func (s *pgStore) DeletePick(ctx context.Context, menuID int64, userID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM rolemenu_picks WHERE menu_id = $1 AND user_id = $2`, menuID, userID); err != nil {
		return fmt.Errorf("rolemenus store: delete pick: %w", err)
	}
	return nil
}

func (s *pgStore) Welcome(ctx context.Context, guildID string) (Welcome, bool, error) {
	var w Welcome
	err := s.pool.QueryRow(ctx, `SELECT menu_id, channel_id FROM rolemenu_welcome WHERE guild_id = $1`, guildID).Scan(&w.MenuID, &w.ChannelID)
	if errors.Is(err, pgx.ErrNoRows) {
		return w, false, nil
	}
	if err != nil {
		return w, false, fmt.Errorf("rolemenus store: welcome: %w", err)
	}
	return w, true, nil
}

func (s *pgStore) SetWelcome(ctx context.Context, guildID string, w Welcome) error {
	var err error
	if w.MenuID == 0 {
		_, err = s.pool.Exec(ctx, `DELETE FROM rolemenu_welcome WHERE guild_id = $1`, guildID)
	} else {
		_, err = s.pool.Exec(ctx, `INSERT INTO rolemenu_welcome (guild_id, menu_id, channel_id) VALUES ($1, $2, $3)
			ON CONFLICT (guild_id) DO UPDATE SET menu_id = $2, channel_id = $3`, guildID, w.MenuID, w.ChannelID)
	}
	if err != nil {
		return fmt.Errorf("rolemenus store: set welcome: %w", err)
	}
	return nil
}
