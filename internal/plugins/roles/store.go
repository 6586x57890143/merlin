// Package roles implements temporary role management (spec.MD §4 design
// principles): "jail" a member (snapshot and strip their current roles,
// restoring them later, automatically or on demand) and single-role timed
// grants. Mirrors internal/plugins/rotation's shape end to end: a
// plugin-owned Postgres store for runtime state (pending reversals aren't
// guild configuration, so they don't belong in internal/settings.Store;
// see rotation.ArchiveStore for the precedent), a per-guild Scheduler sweep
// job that finds due work and re-derives idempotency from live Discord
// state rather than trusting stored assumptions, and full audit logging.
package roles

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// ErrAlreadyJailed reports that a jail record for this member already
// existed, so this attempt wrote nothing. It means the caller lost a race
// with a concurrent jail, and must not go on to strip the member's roles:
// the winning call already did, and the snapshot on record is the one taken
// before that happened.
var ErrAlreadyJailed = errors.New("roles: member is already jailed")

// ErrNotJailed reports that there was no jail record to update. Only
// SetJailRelease returns it, and only in the narrow window where a member was
// released between a jail attempt losing to ErrAlreadyJailed and the re-date
// that follows it: the sentence being moved no longer exists.
var ErrNotJailed = errors.New("roles: member is not jailed")

// JailRecord tracks one member currently jailed in a guild: the roles they
// held before being stripped (so release can restore exactly what was
// removed), and the marker role applied in their place.
type JailRecord struct {
	GuildID         string
	UserID          string
	SnapshotRoleIDs []string
	JailRoleID      string
	JailedAt        time.Time
	ReleaseAt       *time.Time // nil = indefinite, never auto-released
	JailedBy        string
	Reason          string
}

// GrantRecord tracks one role merlin herself granted to a member, optionally
// with an expiry. A member can hold several independent tracked grants at
// once (unlike a jail, which is one all-or-nothing state per member).
type GrantRecord struct {
	ID        int64
	GuildID   string
	UserID    string
	RoleID    string
	GrantedAt time.Time
	ExpiresAt *time.Time // nil = permanent, never auto-removed
	GrantedBy string
	Reason    string
}

// Store is the narrow persistence seam for this plugin's own runtime
// state, mirroring rotation.ArchiveStore's role: pending future actions
// tracked here, not in internal/settings (guild configuration only).
type Store interface {
	// InsertJail returns ErrAlreadyJailed if the member already has a jail
	// record: the caller lost a race with a concurrent jail, and must not
	// treat that as success.
	InsertJail(ctx context.Context, rec JailRecord) error
	// SetJailRelease moves an existing jail's release_at and touches nothing
	// else. Re-jailing a member mid-sentence moves the end of their sentence
	// rather than being refused, but snapshot_role_ids holds their real
	// pre-jail roles and is the only copy, so this must never rewrite it with
	// what they hold now (the marker alone). Same reasoning as InsertJail's
	// ON CONFLICT DO NOTHING, for the same column.
	//
	// Returns ErrNotJailed if no record exists rather than reporting success
	// for an update that changed nothing.
	SetJailRelease(ctx context.Context, guildID, userID string, releaseAt *time.Time) error
	// TransferJail moves an existing jail onto a different marker role (jail
	// to vacation or back, script_vacation.go) and re-dates it, touching
	// nothing else: the snapshot is the member's real pre-jail roles and the
	// only copy, exactly as for SetJailRelease. Returns ErrNotJailed if no
	// record exists.
	TransferJail(ctx context.Context, guildID, userID, jailRoleID string, releaseAt *time.Time) error
	// MarkJailApplied moves jailed_at to at, recording that the marker was
	// just put back on a member who joined mid-sentence. jailed_at is read
	// by nothing but rejoinedSinceJail, and what it has to answer is "did
	// they join after merlin last put the marker on", not "after the
	// sentence began". Returns ErrNotJailed if no record exists.
	MarkJailApplied(ctx context.Context, guildID, userID string, at time.Time) error
	GetJail(ctx context.Context, guildID, userID string) (JailRecord, bool, error)
	DeleteJail(ctx context.Context, guildID, userID string) error
	DueJails(ctx context.Context, guildID string, now time.Time) ([]JailRecord, error)
	// ActiveJails returns jails still in force (not yet due, or indefinite):
	// the ones a member could still be trying to escape by leaving and
	// rejoining. Bounded; see maxActiveJailChecks. Rows on the markers in
	// except are left out: the zip script's bags hold hundreds of
	// indefinite rows that would otherwise crowd real jails off the end of
	// the bound.
	ActiveJails(ctx context.Context, guildID string, now time.Time, except ...string) ([]JailRecord, error)
	// RetargetJails moves every row on marker from to marker to, in one
	// statement and unbounded, returning whose rows moved. Only the zip
	// script uses it, when its bag is remade (script_zip.go).
	RetargetJails(ctx context.Context, guildID, from, to string) ([]string, error)
	// JailUsers is everyone whose row is on marker, unbounded.
	JailUsers(ctx context.Context, guildID, marker string) ([]string, error)
	// RestampJail rewrites who, why and when of an existing row, leaving
	// the snapshot: a jail that starts from the zip script's bag is a fresh
	// sentence and must not carry the bag's "merlin, rezippening, last
	// Monday". Returns ErrNotJailed if no record exists.
	RestampJail(ctx context.Context, guildID, userID, jailedBy, reason string, at time.Time) error

	InsertGrant(ctx context.Context, rec GrantRecord) error
	GetGrant(ctx context.Context, guildID, userID, roleID string) (GrantRecord, bool, error)
	DeleteGrant(ctx context.Context, guildID, userID, roleID string) error
	DueGrants(ctx context.Context, guildID string, now time.Time) ([]GrantRecord, error)
	ListGrants(ctx context.Context, guildID, userID string) ([]GrantRecord, error)

	// The eternal-role script's definitions (script_eternalrole.go): one row
	// per member+role, holding the copy. Put is an upsert: the capture on add
	// and every retarget after a recreate write the whole row.
	ListEternalRoles(ctx context.Context, guildID string) ([]EternalRoleRecord, error)
	PutEternalRole(ctx context.Context, rec EternalRoleRecord) error
	DeleteEternalRole(ctx context.Context, guildID, userID, originRoleID string) error

	// ClaimSupporterReminder records that userID is being reminded of the
	// backing that ends at until, and reports whether this call was first.
	ClaimSupporterReminder(ctx context.Context, userID string, until time.Time) (bool, error)
}

// EternalRoleRecord is one eternal role: the member, and the stored copy of
// the role kept on them (everything Discord lets a role be created with,
// plus the icon bytes themselves so a deleted role comes back with its
// picture). OriginRoleID is the role named when it was added; RoleID is
// whichever role currently stands in for it, moved only by merlin's own
// recreate.
type EternalRoleRecord struct {
	GuildID      string
	UserID       string
	OriginRoleID string
	RoleID       string
	Name         string
	Color        int
	Hoist        bool
	Mentionable  bool
	Permissions  int64
	UnicodeEmoji string
	IconHash     string
	Icon         []byte
	CapturedAt   time.Time
}

type pgStore struct {
	pool *pgxpool.Pool
}

// NewPostgresStore backs Store with the role_jails/role_grants tables
// (migration 0011).
func NewPostgresStore(pool *pgxpool.Pool) Store {
	return &pgStore{pool: pool}
}

func (s *pgStore) InsertJail(ctx context.Context, rec JailRecord) error {
	if rec.SnapshotRoleIDs == nil {
		rec.SnapshotRoleIDs = []string{}
	}
	// DO NOTHING, not DO UPDATE. handleJail checks for an existing jail
	// first, but that check and this write are not atomic, and the gap is
	// destructive: two concurrent /roles jail calls on the same member both
	// pass the check, the first strips the member down to the marker role,
	// and the second then overwrites snapshot_role_ids with what it read:
	// the marker alone. The member's original roles are gone from the only
	// place they were recorded, and releasing them restores nothing.
	//
	// Losing the race is reported rather than swallowed so the second caller
	// is told the member is already jailed instead of believing it succeeded.
	tag, err := s.pool.Exec(ctx, `
		INSERT INTO role_jails (guild_id, user_id, snapshot_role_ids, jail_role_id, jailed_at, release_at, jailed_by, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8)
		ON CONFLICT (guild_id, user_id) DO NOTHING
	`, rec.GuildID, rec.UserID, rec.SnapshotRoleIDs, rec.JailRoleID, rec.JailedAt, rec.ReleaseAt, rec.JailedBy, rec.Reason)
	if err != nil {
		return fmt.Errorf("roles store: insert jail: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("roles store: insert jail for %s: %w", rec.UserID, ErrAlreadyJailed)
	}
	return nil
}

func (s *pgStore) SetJailRelease(ctx context.Context, guildID, userID string, releaseAt *time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE role_jails SET release_at = $3 WHERE guild_id = $1 AND user_id = $2
	`, guildID, userID, releaseAt)
	if err != nil {
		return fmt.Errorf("roles store: set jail release: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("roles store: set jail release for %s: %w", userID, ErrNotJailed)
	}
	return nil
}

func (s *pgStore) TransferJail(ctx context.Context, guildID, userID, jailRoleID string, releaseAt *time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE role_jails SET jail_role_id = $3, release_at = $4 WHERE guild_id = $1 AND user_id = $2
	`, guildID, userID, jailRoleID, releaseAt)
	if err != nil {
		return fmt.Errorf("roles store: transfer jail: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("roles store: transfer jail for %s: %w", userID, ErrNotJailed)
	}
	return nil
}

func (s *pgStore) MarkJailApplied(ctx context.Context, guildID, userID string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		UPDATE role_jails SET jailed_at = $3 WHERE guild_id = $1 AND user_id = $2
	`, guildID, userID, at)
	if err != nil {
		return fmt.Errorf("roles store: mark jail applied: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("roles store: mark jail applied for %s: %w", userID, ErrNotJailed)
	}
	return nil
}

func (s *pgStore) GetJail(ctx context.Context, guildID, userID string) (JailRecord, bool, error) {
	rec := JailRecord{GuildID: guildID, UserID: userID}
	err := s.pool.QueryRow(ctx, `
		SELECT snapshot_role_ids, jail_role_id, jailed_at, release_at, jailed_by, reason
		FROM role_jails WHERE guild_id = $1 AND user_id = $2
	`, guildID, userID).Scan(&rec.SnapshotRoleIDs, &rec.JailRoleID, &rec.JailedAt, &rec.ReleaseAt, &rec.JailedBy, &rec.Reason)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return JailRecord{}, false, nil
		}
		return JailRecord{}, false, fmt.Errorf("roles store: get jail: %w", err)
	}
	return rec, true, nil
}

func (s *pgStore) DeleteJail(ctx context.Context, guildID, userID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM role_jails WHERE guild_id = $1 AND user_id = $2`, guildID, userID); err != nil {
		return fmt.Errorf("roles store: delete jail: %w", err)
	}
	return nil
}

func (s *pgStore) DueJails(ctx context.Context, guildID string, now time.Time) ([]JailRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT user_id, snapshot_role_ids, jail_role_id, jailed_at, release_at, jailed_by, reason
		FROM role_jails WHERE guild_id = $1 AND release_at IS NOT NULL AND release_at <= $2
	`, guildID, now)
	if err != nil {
		return nil, fmt.Errorf("roles store: due jails: %w", err)
	}
	defer rows.Close()

	var out []JailRecord
	for rows.Next() {
		rec := JailRecord{GuildID: guildID}
		if err := rows.Scan(&rec.UserID, &rec.SnapshotRoleIDs, &rec.JailRoleID, &rec.JailedAt, &rec.ReleaseAt, &rec.JailedBy, &rec.Reason); err != nil {
			return nil, fmt.Errorf("roles store: scan due jail: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("roles store: iterate due jails: %w", err)
	}
	return out, nil
}

// maxActiveJailChecks bounds how many jails one evasion pass examines, since
// each costs a REST member fetch. Ordered newest-first because a jail handed
// out minutes ago is the one someone is plausibly trying to duck; a jail from
// three days ago whose subject already left is not coming back mid-sentence.
// A guild with more simultaneous jails than this has a raid on its hands and
// a bigger problem than the tail of the list.
const maxActiveJailChecks = 200

func (s *pgStore) RestampJail(ctx context.Context, guildID, userID, jailedBy, reason string, at time.Time) error {
	tag, err := s.pool.Exec(ctx, `UPDATE role_jails SET jailed_by = $3, reason = $4, jailed_at = $5 WHERE guild_id = $1 AND user_id = $2`,
		guildID, userID, jailedBy, reason, at)
	if err != nil {
		return fmt.Errorf("roles store: restamp jail: %w", err)
	}
	if tag.RowsAffected() == 0 {
		return ErrNotJailed
	}
	return nil
}

func (s *pgStore) JailUsers(ctx context.Context, guildID, marker string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `SELECT user_id FROM role_jails WHERE guild_id = $1 AND jail_role_id = $2`, guildID, marker)
	if err != nil {
		return nil, fmt.Errorf("roles store: jail users: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("roles store: jail users: %w", err)
	}
	return ids, nil
}

func (s *pgStore) RetargetJails(ctx context.Context, guildID, from, to string) ([]string, error) {
	rows, err := s.pool.Query(ctx, `UPDATE role_jails SET jail_role_id = $3 WHERE guild_id = $1 AND jail_role_id = $2 RETURNING user_id`, guildID, from, to)
	if err != nil {
		return nil, fmt.Errorf("roles store: retarget jails: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("roles store: retarget jails: %w", err)
	}
	return ids, nil
}

func (s *pgStore) ActiveJails(ctx context.Context, guildID string, now time.Time, except ...string) ([]JailRecord, error) {
	if except == nil {
		except = []string{}
	}
	rows, err := s.pool.Query(ctx, `
		SELECT user_id, snapshot_role_ids, jail_role_id, jailed_at, release_at, jailed_by, reason
		FROM role_jails
		WHERE guild_id = $1 AND (release_at IS NULL OR release_at > $2) AND jail_role_id <> ALL($4)
		ORDER BY jailed_at DESC
		LIMIT $3
	`, guildID, now, maxActiveJailChecks, except)
	if err != nil {
		return nil, fmt.Errorf("roles store: active jails: %w", err)
	}
	defer rows.Close()

	var out []JailRecord
	for rows.Next() {
		rec := JailRecord{GuildID: guildID}
		if err := rows.Scan(&rec.UserID, &rec.SnapshotRoleIDs, &rec.JailRoleID, &rec.JailedAt, &rec.ReleaseAt, &rec.JailedBy, &rec.Reason); err != nil {
			return nil, fmt.Errorf("roles store: scan active jail: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("roles store: iterate active jails: %w", err)
	}
	return out, nil
}

func (s *pgStore) InsertGrant(ctx context.Context, rec GrantRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO role_grants (guild_id, user_id, role_id, granted_at, expires_at, granted_by, reason)
		VALUES ($1,$2,$3,$4,$5,$6,$7)
		ON CONFLICT (guild_id, user_id, role_id) DO UPDATE SET
			granted_at = $4, expires_at = $5, granted_by = $6, reason = $7
	`, rec.GuildID, rec.UserID, rec.RoleID, rec.GrantedAt, rec.ExpiresAt, rec.GrantedBy, rec.Reason)
	if err != nil {
		return fmt.Errorf("roles store: insert grant: %w", err)
	}
	return nil
}

func (s *pgStore) GetGrant(ctx context.Context, guildID, userID, roleID string) (GrantRecord, bool, error) {
	rec := GrantRecord{GuildID: guildID, UserID: userID, RoleID: roleID}
	err := s.pool.QueryRow(ctx, `
		SELECT id, granted_at, expires_at, granted_by, reason
		FROM role_grants WHERE guild_id = $1 AND user_id = $2 AND role_id = $3
	`, guildID, userID, roleID).Scan(&rec.ID, &rec.GrantedAt, &rec.ExpiresAt, &rec.GrantedBy, &rec.Reason)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return GrantRecord{}, false, nil
		}
		return GrantRecord{}, false, fmt.Errorf("roles store: get grant: %w", err)
	}
	return rec, true, nil
}

func (s *pgStore) DeleteGrant(ctx context.Context, guildID, userID, roleID string) error {
	// Forgetting a grant also revokes its suspended copy. Otherwise release
	// resurrects an expired or manually revoked role from the jail snapshot.
	if _, err := s.pool.Exec(ctx, `
		WITH revoked_snapshot AS (
			UPDATE role_jails SET snapshot_role_ids = array_remove(snapshot_role_ids, $3)
			WHERE guild_id = $1 AND user_id = $2
		)
		DELETE FROM role_grants WHERE guild_id = $1 AND user_id = $2 AND role_id = $3`,
		guildID, userID, roleID); err != nil {
		return fmt.Errorf("roles store: delete grant: %w", err)
	}
	return nil
}

func (s *pgStore) DueGrants(ctx context.Context, guildID string, now time.Time) ([]GrantRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, user_id, role_id, granted_at, expires_at, granted_by, reason
		FROM role_grants WHERE guild_id = $1 AND expires_at IS NOT NULL AND expires_at <= $2
	`, guildID, now)
	if err != nil {
		return nil, fmt.Errorf("roles store: due grants: %w", err)
	}
	defer rows.Close()

	var out []GrantRecord
	for rows.Next() {
		rec := GrantRecord{GuildID: guildID}
		if err := rows.Scan(&rec.ID, &rec.UserID, &rec.RoleID, &rec.GrantedAt, &rec.ExpiresAt, &rec.GrantedBy, &rec.Reason); err != nil {
			return nil, fmt.Errorf("roles store: scan due grant: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("roles store: iterate due grants: %w", err)
	}
	return out, nil
}

func (s *pgStore) ListGrants(ctx context.Context, guildID, userID string) ([]GrantRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, role_id, granted_at, expires_at, granted_by, reason
		FROM role_grants WHERE guild_id = $1 AND user_id = $2
	`, guildID, userID)
	if err != nil {
		return nil, fmt.Errorf("roles store: list grants: %w", err)
	}
	defer rows.Close()

	var out []GrantRecord
	for rows.Next() {
		rec := GrantRecord{GuildID: guildID, UserID: userID}
		if err := rows.Scan(&rec.ID, &rec.RoleID, &rec.GrantedAt, &rec.ExpiresAt, &rec.GrantedBy, &rec.Reason); err != nil {
			return nil, fmt.Errorf("roles store: scan grant: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("roles store: iterate grants: %w", err)
	}
	return out, nil
}

func (s *pgStore) ListEternalRoles(ctx context.Context, guildID string) ([]EternalRoleRecord, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT user_id, origin_role_id, role_id, name, color, hoist, mentionable, permissions, unicode_emoji, icon_hash, icon, captured_at
		FROM script_eternal_roles WHERE guild_id = $1 ORDER BY captured_at
	`, guildID)
	if err != nil {
		return nil, fmt.Errorf("roles store: list eternal roles: %w", err)
	}
	defer rows.Close()

	var out []EternalRoleRecord
	for rows.Next() {
		rec := EternalRoleRecord{GuildID: guildID}
		if err := rows.Scan(&rec.UserID, &rec.OriginRoleID, &rec.RoleID, &rec.Name, &rec.Color, &rec.Hoist, &rec.Mentionable,
			&rec.Permissions, &rec.UnicodeEmoji, &rec.IconHash, &rec.Icon, &rec.CapturedAt); err != nil {
			return nil, fmt.Errorf("roles store: scan eternal role: %w", err)
		}
		out = append(out, rec)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("roles store: iterate eternal roles: %w", err)
	}
	return out, nil
}

func (s *pgStore) PutEternalRole(ctx context.Context, rec EternalRoleRecord) error {
	_, err := s.pool.Exec(ctx, `
		INSERT INTO script_eternal_roles (guild_id, user_id, origin_role_id, role_id, name, color, hoist, mentionable, permissions, unicode_emoji, icon_hash, icon, captured_at)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)
		ON CONFLICT (guild_id, user_id, origin_role_id) DO UPDATE SET
			role_id = $4, name = $5, color = $6, hoist = $7, mentionable = $8, permissions = $9,
			unicode_emoji = $10, icon_hash = $11, icon = $12, captured_at = $13
	`, rec.GuildID, rec.UserID, rec.OriginRoleID, rec.RoleID, rec.Name, rec.Color, rec.Hoist, rec.Mentionable,
		rec.Permissions, rec.UnicodeEmoji, rec.IconHash, rec.Icon, rec.CapturedAt)
	if err != nil {
		return fmt.Errorf("roles store: put eternal role: %w", err)
	}
	return nil
}

func (s *pgStore) ClaimSupporterReminder(ctx context.Context, userID string, until time.Time) (bool, error) {
	tag, err := s.pool.Exec(ctx, `INSERT INTO supporter_reminders (user_id, until) VALUES ($1, $2) ON CONFLICT DO NOTHING`, userID, until)
	if err != nil {
		return false, fmt.Errorf("roles store: claim supporter reminder: %w", err)
	}
	return tag.RowsAffected() == 1, nil
}

func (s *pgStore) DeleteEternalRole(ctx context.Context, guildID, userID, originRoleID string) error {
	if _, err := s.pool.Exec(ctx, `DELETE FROM script_eternal_roles WHERE guild_id = $1 AND user_id = $2 AND origin_role_id = $3`,
		guildID, userID, originRoleID); err != nil {
		return fmt.Errorf("roles store: delete eternal role: %w", err)
	}
	return nil
}
