CREATE TABLE link_shares (
    link_id    uuid        NOT NULL REFERENCES links (id) ON DELETE CASCADE,
    grantee_id uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (link_id, grantee_id)
);

CREATE INDEX link_shares_grantee_idx ON link_shares (grantee_id, link_id);
