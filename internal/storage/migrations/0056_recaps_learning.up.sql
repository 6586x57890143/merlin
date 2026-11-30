-- recaps learn from members (internal/plugins/recaps/improve.go). Notes are
-- model-written guidance about what a good recap for this server is; never
-- member text, and checked for IDs, mentions and links before they are kept.
ALTER TABLE recaps_config
    ADD COLUMN notes            TEXT        NOT NULL DEFAULT '',
    -- A rewrite of notes waiting for its blind tournament.
    ADD COLUMN candidate_notes  TEXT        NOT NULL DEFAULT '',
    ADD COLUMN notes_revised_at TIMESTAMPTZ,
    -- When feedback last proposed a candidate, and when one last competed.
    ADD COLUMN proposed_at      TIMESTAMPTZ,
    ADD COLUMN tournament_at    TIMESTAMPTZ;

-- One member's word on one posted recap: whether it was useful, and which of
-- its highlights (by position) were noise. Keyed by the recap's message.
CREATE TABLE recaps_feedback (
    guild_id   TEXT        NOT NULL,
    message_id TEXT        NOT NULL,
    user_id    TEXT        NOT NULL,
    useful     BOOLEAN,
    noise      INTEGER[]   NOT NULL DEFAULT '{}',
    at         TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (guild_id, message_id, user_id)
);
CREATE INDEX recaps_feedback_guild_at ON recaps_feedback (guild_id, at);
