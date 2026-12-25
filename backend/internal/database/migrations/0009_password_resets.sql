CREATE TABLE password_resets (
    user_id      uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    requested_at timestamptz NOT NULL,
    temp_hash    text,
    expires_at   timestamptz,
    CONSTRAINT password_resets_temp_complete CHECK ((temp_hash IS NULL) = (expires_at IS NULL))
);
