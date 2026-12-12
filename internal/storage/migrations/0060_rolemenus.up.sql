-- Role menus (internal/plugins/rolemenus): cards members pick their own
-- roles from, with buttons, a dropdown or reactions.
--
-- A menu's whole definition (text, style, mode, limits, options) is one
-- JSONB document, edited whole from the panel and saved under an optimistic
-- version check, so two admins editing at once cannot interleave half of
-- each other's change. The banner is kept apart from it: it is the one large
-- value, needed only to post or redraw the card, never on a click.
CREATE TABLE IF NOT EXISTS rolemenus (
    id          BIGSERIAL   PRIMARY KEY,
    guild_id    TEXT        NOT NULL,
    name        TEXT        NOT NULL,
    spec        JSONB       NOT NULL,
    banner      BYTEA,
    banner_name TEXT        NOT NULL DEFAULT '',
    channel_id  TEXT        NOT NULL DEFAULT '',
    message_id  TEXT        NOT NULL DEFAULT '',
    version     INTEGER     NOT NULL DEFAULT 1,
    updated_at  TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (guild_id, name)
);

-- Who picked what on a one-of menu (a faction): spec.MD section 7's record
-- of membership, independent of Discord's role list, the cooldown's clock
-- and what /rolemenus restore rebuilds from. option_key is '' once a member
-- has left every option; the row stays so leaving cannot reset the clock.
-- adopted marks a row recorded from roles a member already held, which no
-- cooldown applies to.
CREATE TABLE IF NOT EXISTS rolemenu_picks (
    menu_id    BIGINT      NOT NULL REFERENCES rolemenus(id) ON DELETE CASCADE,
    guild_id   TEXT        NOT NULL,
    user_id    TEXT        NOT NULL,
    option_key TEXT        NOT NULL DEFAULT '',
    picked_at  TIMESTAMPTZ NOT NULL,
    adopted    BOOLEAN     NOT NULL DEFAULT false,
    PRIMARY KEY (menu_id, user_id)
);

-- The menu a new member is pointed at, and where, when their DMs are shut.
CREATE TABLE IF NOT EXISTS rolemenu_welcome (
    guild_id   TEXT   PRIMARY KEY,
    menu_id    BIGINT NOT NULL REFERENCES rolemenus(id) ON DELETE CASCADE,
    channel_id TEXT   NOT NULL DEFAULT ''
);
