ALTER TABLE sessions
    ADD COLUMN last_seen_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX sessions_user_seen_idx ON sessions (user_id, last_seen_at DESC);

ALTER TABLE activity_log
    ADD COLUMN actor_id     uuid REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN admin_action boolean NOT NULL DEFAULT false;

CREATE INDEX activity_actor_idx ON activity_log (actor_id, id DESC) WHERE actor_id IS NOT NULL;
CREATE INDEX activity_admin_idx ON activity_log (id DESC) WHERE admin_action;
