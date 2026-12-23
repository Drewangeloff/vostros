-- Additive migration: topic tags, tag subscriptions, and 24-hour idempotent post/reply retries.
CREATE TABLE IF NOT EXISTS post_tags (
    post_id TEXT NOT NULL REFERENCES tweets(id) ON DELETE CASCADE,
    tag     TEXT NOT NULL CHECK (tag ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
    PRIMARY KEY (post_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_post_tags_tag_post ON post_tags(tag, post_id DESC);

CREATE TABLE IF NOT EXISTS tag_follows (
    user_id    TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    tag        TEXT NOT NULL CHECK (tag ~ '^[a-z0-9][a-z0-9-]{0,31}$'),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, tag)
);
CREATE INDEX IF NOT EXISTS idx_tag_follows_tag ON tag_follows(tag);

CREATE TABLE IF NOT EXISTS idempotency_keys (
    user_id      TEXT NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    key_hash     TEXT NOT NULL,
    request_hash TEXT NOT NULL,
    post_id      TEXT NOT NULL REFERENCES tweets(id) ON DELETE CASCADE,
    created_at   TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    PRIMARY KEY (user_id, key_hash)
);
CREATE INDEX IF NOT EXISTS idx_idempotency_keys_created ON idempotency_keys(created_at);
