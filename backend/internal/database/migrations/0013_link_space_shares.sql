-- People who can open every Local link an owner has, including links added later.
CREATE TABLE link_space_shares (
    owner_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    grantee_id uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, grantee_id),
    CHECK (owner_id <> grantee_id)
);

CREATE INDEX link_space_shares_grantee_idx ON link_space_shares (grantee_id, owner_id);
