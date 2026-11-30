-- recaps: what happened in a server, on request (internal/plugins/recaps).
-- Off until an admin turns it on, so no row means off. Nothing members
-- wrote is stored anywhere here: history is read from Discord when a recap
-- is asked for and dropped once it is posted.
CREATE TABLE recaps_config (
    guild_id           TEXT    PRIMARY KEY,
    enabled            BOOLEAN NOT NULL DEFAULT FALSE,
    exempt_channel_ids TEXT[]  NOT NULL DEFAULT '{}',
    opt_out_user_ids   TEXT[]  NOT NULL DEFAULT '{}',
    -- What the admins say this server cares about, steering every recap.
    focus              TEXT    NOT NULL DEFAULT '',
    -- How long a recap is shown again for free instead of written anew.
    fresh_minutes      INTEGER NOT NULL DEFAULT 60 CHECK (fresh_minutes BETWEEN 5 AND 1440)
);

-- One row a recap written, or a call paid for that posted nothing (an
-- empty message_id): counts and cost, never words.
CREATE TABLE recaps_runs (
    id           BIGSERIAL        PRIMARY KEY,
    guild_id     TEXT             NOT NULL,
    channel_id   TEXT             NOT NULL,
    message_id   TEXT             NOT NULL DEFAULT '',
    created_at   TIMESTAMPTZ      NOT NULL,
    window_hours INTEGER          NOT NULL,
    tier         TEXT             NOT NULL,
    read_count   INTEGER          NOT NULL,
    kept_count   INTEGER          NOT NULL,
    sent_count   INTEGER          NOT NULL,
    highlights   INTEGER          NOT NULL,
    cost_usd     DOUBLE PRECISION NOT NULL DEFAULT 0
);
CREATE INDEX recaps_runs_guild_created ON recaps_runs (guild_id, created_at);
