package roles

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ZipConfig is one guild's zip script settings (migration 0057). The zips
// themselves are role_jails rows whose marker is CopyRoleID.
type ZipConfig struct {
	SourceRoleID string
	CopyRoleID   string
	// PrevCopyRoleID is a bag that was replaced while rows may still name
	// it; cleared once they have all moved to CopyRoleID.
	PrevCopyRoleID string
	InactiveDays   int
	// FirstRunAt is the earliest rezippening that may run, set a day ahead
	// whenever the script is turned on, so nobody is bagged without warning.
	FirstRunAt *time.Time
	LastRunAt  *time.Time
	LastZipped int
}

// ZipStore is the zip script's own persistence, separate from Store so
// nothing that never zips has to know it exists.
type ZipStore interface {
	// ZipConfig is the guild's settings, defaults when none are stored.
	ZipConfig(ctx context.Context, guildID string) (ZipConfig, error)
	SetZipSource(ctx context.Context, guildID, roleID string) error
	// SetZipCopy names the bag and the retired bag (prev, "" for none) in
	// one write.
	SetZipCopy(ctx context.Context, guildID, roleID, prev string) error
	SetZipDays(ctx context.Context, guildID string, days int) error
	SetZipFirstRun(ctx context.Context, guildID string, at time.Time) error
	// FinishRezip records a rezippening that bagged zipped members.
	FinishRezip(ctx context.Context, guildID string, at time.Time, zipped int) error
	// MarkUnzipped records that userID let themselves out at at.
	MarkUnzipped(ctx context.Context, guildID, userID string, at time.Time) error
	// UnzippedSince is everyone who let themselves out since since.
	UnzippedSince(ctx context.Context, guildID string, since time.Time) (map[string]bool, error)
	// Zipped reports whether any member's row is on marker.
	Zipped(ctx context.Context, guildID, marker string) (bool, error)
	// PruneUnzipped drops what no window can still read.
	PruneUnzipped(ctx context.Context, before time.Time) error
}

// defaultInactiveDays is how long a member may be silent before the
// rezippening bags them, until an admin picks otherwise.
const defaultInactiveDays = 7

type pgZipStore struct{ pool *pgxpool.Pool }

// NewPostgresZipStore backs ZipStore with roles_zip_config and
// roles_zip_unzipped.
func NewPostgresZipStore(pool *pgxpool.Pool) ZipStore { return &pgZipStore{pool: pool} }

func (s *pgZipStore) ZipConfig(ctx context.Context, guildID string) (ZipConfig, error) {
	c := ZipConfig{InactiveDays: defaultInactiveDays}
	err := s.pool.QueryRow(ctx, `SELECT source_role_id, copy_role_id, prev_copy_role_id, inactive_days, first_run_at, last_run_at, last_zipped FROM roles_zip_config WHERE guild_id = $1`, guildID).
		Scan(&c.SourceRoleID, &c.CopyRoleID, &c.PrevCopyRoleID, &c.InactiveDays, &c.FirstRunAt, &c.LastRunAt, &c.LastZipped)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return c, fmt.Errorf("roles store: read zip config: %w", err)
	}
	return c, nil
}

func (s *pgZipStore) set(ctx context.Context, guildID, column string, value any) error {
	// column is one of a fixed set below, never input.
	if _, err := s.pool.Exec(ctx, `INSERT INTO roles_zip_config (guild_id, `+column+`) VALUES ($1, $2)
		ON CONFLICT (guild_id) DO UPDATE SET `+column+` = EXCLUDED.`+column, guildID, value); err != nil {
		return fmt.Errorf("roles store: set zip %s: %w", column, err)
	}
	return nil
}

func (s *pgZipStore) SetZipSource(ctx context.Context, guildID, roleID string) error {
	return s.set(ctx, guildID, "source_role_id", roleID)
}

func (s *pgZipStore) SetZipCopy(ctx context.Context, guildID, roleID, prev string) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO roles_zip_config (guild_id, copy_role_id, prev_copy_role_id) VALUES ($1, $2, $3)
		ON CONFLICT (guild_id) DO UPDATE SET copy_role_id = $2, prev_copy_role_id = $3`, guildID, roleID, prev); err != nil {
		return fmt.Errorf("roles store: set zip copy: %w", err)
	}
	return nil
}

func (s *pgZipStore) SetZipDays(ctx context.Context, guildID string, days int) error {
	return s.set(ctx, guildID, "inactive_days", days)
}

func (s *pgZipStore) SetZipFirstRun(ctx context.Context, guildID string, at time.Time) error {
	return s.set(ctx, guildID, "first_run_at", at)
}

func (s *pgZipStore) FinishRezip(ctx context.Context, guildID string, at time.Time, zipped int) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO roles_zip_config (guild_id, last_run_at, last_zipped) VALUES ($1, $2, $3)
		ON CONFLICT (guild_id) DO UPDATE SET last_run_at = $2, last_zipped = $3`, guildID, at, zipped); err != nil {
		return fmt.Errorf("roles store: finish rezip: %w", err)
	}
	return nil
}

func (s *pgZipStore) MarkUnzipped(ctx context.Context, guildID, userID string, at time.Time) error {
	if _, err := s.pool.Exec(ctx, `INSERT INTO roles_zip_unzipped (guild_id, user_id, unzipped_at) VALUES ($1, $2, $3)
		ON CONFLICT (guild_id, user_id) DO UPDATE SET unzipped_at = $3`, guildID, userID, at); err != nil {
		return fmt.Errorf("roles store: mark unzipped: %w", err)
	}
	return nil
}

func (s *pgZipStore) UnzippedSince(ctx context.Context, guildID string, since time.Time) (map[string]bool, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id FROM roles_zip_unzipped WHERE guild_id = $1 AND unzipped_at >= $2`, guildID, since)
	if err != nil {
		return nil, fmt.Errorf("roles store: read unzipped: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("roles store: read unzipped: %w", err)
	}
	out := make(map[string]bool, len(ids))
	for _, id := range ids {
		out[id] = true
	}
	return out, nil
}

func (s *pgZipStore) Zipped(ctx context.Context, guildID, marker string) (bool, error) {
	var held bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM role_jails WHERE guild_id = $1 AND jail_role_id = $2)`, guildID, marker).Scan(&held); err != nil {
		return false, fmt.Errorf("roles store: read zipped: %w", err)
	}
	return held, nil
}

func (s *pgZipStore) PruneUnzipped(ctx context.Context, before time.Time) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM roles_zip_unzipped WHERE unzipped_at < $1`, before); err != nil {
		return fmt.Errorf("roles store: prune unzipped: %w", err)
	}
	return nil
}
