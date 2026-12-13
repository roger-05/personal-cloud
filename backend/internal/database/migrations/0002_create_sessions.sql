-- Sessions. Only the SHA-256 hash of the session token is stored, so a leaked
-- database dump cannot be replayed as valid session cookies.
CREATE TABLE sessions (
    id          uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    user_id     uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    token_hash  bytea       NOT NULL,
    created_at  timestamptz NOT NULL DEFAULT now(),
    expires_at  timestamptz NOT NULL,
    user_agent  text        NOT NULL DEFAULT '',
    ip_address  text        NOT NULL DEFAULT '',

    CONSTRAINT sessions_token_hash_length CHECK (octet_length(token_hash) = 32)
);

-- Every authenticated request looks a session up by token hash.
CREATE UNIQUE INDEX sessions_token_hash_key ON sessions (token_hash);
-- Listing / revoking all sessions of a user.
CREATE INDEX sessions_user_id_idx ON sessions (user_id);
-- Periodic cleanup of expired sessions.
CREATE INDEX sessions_expires_at_idx ON sessions (expires_at);
