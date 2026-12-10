-- The pronouns a member asked recaps to use for them, set by themselves and
-- nobody else (/recap pronouns). Per guild: what somebody goes by in one
-- server is not theirs to find in another. No row means nothing stated, and
-- clearing deletes the row. Never copied to audit_log, which can't forget.
CREATE TABLE recaps_pronouns (
    guild_id TEXT NOT NULL,
    user_id  TEXT NOT NULL,
    pronouns TEXT NOT NULL CHECK (pronouns IN ('he/him', 'she/her', 'they/them', 'name only')),
    PRIMARY KEY (guild_id, user_id)
);
