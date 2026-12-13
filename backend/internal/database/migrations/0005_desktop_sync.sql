-- Phase 4: desktop synchronization.
--
-- Design notes
--  * Change feed. Every INSERT/UPDATE/DELETE on files and folders records ONE
--    row per item in sync_changes (the newest change replaces the item's
--    older row), numbered by a per-owner counter. Doing this in triggers means
--    every code path that mutates the tree - REST API, trash, restore, version
--    restore, retention jobs, anything added later - feeds desktop clients
--    without that code knowing sync exists.
--  * Ordering. The sequence number comes from a row in sync_cursors that the
--    trigger UPDATEs. That row lock is held until the writing transaction
--    commits, so two writers of the same owner cannot interleave: sequence
--    numbers become visible in exactly the order they were assigned and a
--    reader that has seen seq N has seen every seq < N. (A plain SEQUENCE
--    would not give this: seq 6 could commit before seq 5.) Gaps are possible
--    because a newer change replaces an item's older row; order never breaks.
--  * The feed stores only "item X changed". Readers join the CURRENT state, so
--    a client always receives the latest truth for an item, never a replayed
--    intermediate state. A purged item has no row any more and is reported as
--    a tombstone; so is a trashed one.
--  * sync_rev is a per-item revision, bumped on every UPDATE. Together with
--    files.current_version it is what clients send for optimistic concurrency
--    ("apply this only if the item is still at the revision/version I saw").
--  * sync_changes / sync_cursors deliberately have no foreign key to users:
--    deleting a user cascades into files, and the trigger must still be able
--    to record those deletions while the user row is already gone.
--  * Device tokens are random 256-bit values; only their SHA-256 is stored.

ALTER TABLE files   ADD COLUMN sync_rev bigint NOT NULL DEFAULT 1;
ALTER TABLE folders ADD COLUMN sync_rev bigint NOT NULL DEFAULT 1;

CREATE TABLE sync_cursors (
    owner_id uuid   PRIMARY KEY,
    last_seq bigint NOT NULL DEFAULT 0,
    -- Changes with seq <= min_seq were pruned; a client whose cursor is older
    -- must re-read the whole tree instead of trusting the feed.
    min_seq  bigint NOT NULL DEFAULT 0,
    CONSTRAINT sync_cursors_nonnegative CHECK (last_seq >= 0 AND min_seq >= 0)
);

CREATE TABLE sync_changes (
    owner_id   uuid        NOT NULL,
    item_id    uuid        NOT NULL,
    kind       text        NOT NULL,
    seq        bigint      NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    PRIMARY KEY (owner_id, item_id),
    CONSTRAINT sync_changes_kind CHECK (kind IN ('file', 'folder'))
);
CREATE UNIQUE INDEX sync_changes_owner_seq_key ON sync_changes (owner_id, seq);
CREATE INDEX sync_changes_created_idx ON sync_changes (created_at);

CREATE FUNCTION sync_bump_revision() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    NEW.sync_rev := OLD.sync_rev + 1;
    RETURN NEW;
END $$;

CREATE FUNCTION sync_record_change() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE
    v_owner uuid;
    v_id    uuid;
    v_seq   bigint;
BEGIN
    IF TG_OP = 'DELETE' THEN
        v_owner := OLD.owner_id;
        v_id    := OLD.id;
    ELSE
        v_owner := NEW.owner_id;
        v_id    := NEW.id;
    END IF;

    INSERT INTO sync_cursors (owner_id, last_seq) VALUES (v_owner, 1)
    ON CONFLICT (owner_id) DO UPDATE SET last_seq = sync_cursors.last_seq + 1
    RETURNING last_seq INTO v_seq;

    INSERT INTO sync_changes (owner_id, item_id, kind, seq) VALUES (v_owner, v_id, TG_ARGV[0], v_seq)
    ON CONFLICT (owner_id, item_id) DO UPDATE SET seq = EXCLUDED.seq, created_at = now();

    -- Delivered when the transaction commits; wakes connected devices.
    PERFORM pg_notify('pc_sync', v_owner::text);
    RETURN NULL;
END $$;

CREATE TRIGGER files_sync_rev BEFORE UPDATE ON files
    FOR EACH ROW EXECUTE FUNCTION sync_bump_revision();
CREATE TRIGGER folders_sync_rev BEFORE UPDATE ON folders
    FOR EACH ROW EXECUTE FUNCTION sync_bump_revision();
CREATE TRIGGER files_sync_change AFTER INSERT OR UPDATE OR DELETE ON files
    FOR EACH ROW EXECUTE FUNCTION sync_record_change('file');
CREATE TRIGGER folders_sync_change AFTER INSERT OR UPDATE OR DELETE ON folders
    FOR EACH ROW EXECUTE FUNCTION sync_record_change('folder');

-- Everything that exists today becomes part of the feed, so a brand new
-- device (cursor 0) receives the complete tree through the normal mechanism.
INSERT INTO sync_changes (owner_id, item_id, kind, seq)
SELECT owner_id, id, kind, row_number() OVER (PARTITION BY owner_id ORDER BY kind DESC, id)
FROM (
    SELECT owner_id, id, 'folder' AS kind FROM folders
    UNION ALL
    SELECT owner_id, id, 'file' AS kind FROM files
) existing;

INSERT INTO sync_cursors (owner_id, last_seq)
SELECT owner_id, max(seq) FROM sync_changes GROUP BY owner_id;

-- ---------- devices ----------
CREATE TABLE sync_devices (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    name           text        NOT NULL,
    platform       text        NOT NULL DEFAULT '',
    client_version text        NOT NULL DEFAULT '',
    token_hash     bytea       NOT NULL,
    created_at     timestamptz NOT NULL DEFAULT now(),
    last_seen_at   timestamptz,
    revoked_at     timestamptz,
    CONSTRAINT sync_devices_token_hash_length CHECK (octet_length(token_hash) = 32),
    CONSTRAINT sync_devices_name_valid CHECK (name <> '' AND char_length(name) <= 100)
);
CREATE UNIQUE INDEX sync_devices_token_key ON sync_devices (token_hash);
CREATE INDEX sync_devices_owner_idx ON sync_devices (owner_id, created_at DESC);
