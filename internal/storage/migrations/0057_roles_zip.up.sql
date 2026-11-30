-- The zip script (internal/plugins/roles/script_zip.go): members who have
-- gone quiet are bagged at the weekly rezippening and let themselves back
-- out with /unzip.
--
-- A zip is an ordinary role_jails row whose marker is copy_role_id, so the
-- snapshot of what a member held lives where every other snapshot does.
-- This table holds only the guild's choices and merlin's copy of the bag:
-- source_role_id is the guild's own ziploc role (kept for whoever staff bag
-- by hand, for good), copy_role_id is the one merlin made from it and is
-- the only role a zip ever uses, so /unzip can never open the other.
CREATE TABLE IF NOT EXISTS roles_zip_config (
    guild_id       TEXT        PRIMARY KEY,
    source_role_id TEXT        NOT NULL DEFAULT '',
    copy_role_id   TEXT        NOT NULL DEFAULT '',
    -- A bag merlin replaced (somebody deleted it) whose rows may not all
    -- have moved yet; cleared once they have. Rows on it still read as zips.
    prev_copy_role_id TEXT     NOT NULL DEFAULT '',
    inactive_days  INTEGER     NOT NULL DEFAULT 7 CHECK (inactive_days BETWEEN 1 AND 60),
    -- The earliest rezippening that may run: a day after the script was
    -- last turned on, so turning it on never bags anyone without warning.
    first_run_at   TIMESTAMPTZ,
    last_run_at    TIMESTAMPTZ,
    last_zipped    INTEGER     NOT NULL DEFAULT 0
);

-- When a member last let themselves out. Unzipping is the member saying
-- they are back, so it counts as activity: without it somebody who unzips
-- on Sunday night is bagged again at 05:30 for the quiet week before. No
-- content, one timestamp per member, and rows older than the longest
-- window are dropped at every rezippening.
CREATE TABLE IF NOT EXISTS roles_zip_unzipped (
    guild_id    TEXT        NOT NULL,
    user_id     TEXT        NOT NULL,
    unzipped_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (guild_id, user_id)
);
