-- Phase 4.1: shared file access and admin user management.
--
-- Design notes (additive only; no existing column or constraint changes)
--  * Ownership model is unchanged. Every file and folder still belongs to
--    exactly one owner and the same-owner foreign keys of 0003 still hold.
--    "Shared access" is a PERMISSION layer in the application: everyone can
--    read, only the owner (or an administrator) can modify.
--  * sessions.last_seen_at is the web heartbeat. A session counts as
--    "connected" only while it is unexpired AND was seen recently; closing a
--    tab, losing the network or killing the browser simply stops the
--    heartbeat, so no cleanup job has to run for status to become correct.
--    Existing sessions start as "seen now" and age out normally.
--  * activity_log.actor_id records WHO acted when that is not the owner of
--    the data (another user downloading a file, an administrator renaming
--    it). NULL keeps the old meaning: the owner acted. admin_action marks
--    entries an administrator made on someone else's data, so the audit
--    trail of administrative actions is one cheap indexed query.
--    ON DELETE SET NULL: removing an actor must not erase the owner's history.

ALTER TABLE sessions
    ADD COLUMN last_seen_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX sessions_user_seen_idx ON sessions (user_id, last_seen_at DESC);

ALTER TABLE activity_log
    ADD COLUMN actor_id     uuid REFERENCES users (id) ON DELETE SET NULL,
    ADD COLUMN admin_action boolean NOT NULL DEFAULT false;

CREATE INDEX activity_actor_idx ON activity_log (actor_id, id DESC) WHERE actor_id IS NOT NULL;
CREATE INDEX activity_admin_idx ON activity_log (id DESC) WHERE admin_action;
