-- Phase 5: content-addressed deduplication, resumable uploads, security audit log.
--
-- Design notes (additive only: no existing table, column or constraint is changed)
--  * Deduplication is an INDIRECTION layer. files.storage_id and
--    file_versions.storage_id keep their meaning and their UNIQUE indexes: each
--    is a *logical* object id, one per version row. blob_refs maps every logical
--    id to a physical object in blob_objects. Several logical ids may point at
--    one physical object when their content (plaintext SHA-256 + size) is
--    identical.
--  * Reference counts are DERIVED (count of blob_refs rows per physical object),
--    never a stored counter, so a retried or duplicated deletion cannot drive a
--    count negative or leak an object. A physical object is unlinked from disk
--    only when it has zero refs, checked under a per-content advisory lock.
--  * Objects written before this migration are backfilled with
--    physical_id = storage_id, so they keep working untouched and unencrypted.
--  * blob_objects.encrypted is authoritative for how to read the object; the
--    file content is never sniffed to decide.
--  * upload_sessions tracks chunked uploads. Chunk bytes live on disk; only the
--    committed byte count is authoritative here.
--  * audit_log is for security events that have no file owner (failed logins,
--    rate limiting, administrative actions). activity_log keeps its role.

CREATE TABLE blob_objects (
    physical_id   text        PRIMARY KEY,
    sha256        bytea       NOT NULL,
    size_bytes    bigint      NOT NULL,
    encrypted     boolean     NOT NULL DEFAULT false,
    key_id        text,
    state         text        NOT NULL DEFAULT 'active',
    garbage_since timestamptz,
    created_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT blob_objects_id_format CHECK (physical_id ~ '^[0-9a-f]{32}$'),
    CONSTRAINT blob_objects_sha_length CHECK (octet_length(sha256) = 32),
    CONSTRAINT blob_objects_size_nonnegative CHECK (size_bytes >= 0),
    CONSTRAINT blob_objects_state CHECK (state IN ('active', 'garbage')),
    CONSTRAINT blob_objects_garbage_consistent CHECK ((state = 'garbage') = (garbage_since IS NOT NULL))
);
CREATE INDEX blob_objects_content_idx ON blob_objects (sha256, size_bytes);
CREATE INDEX blob_objects_garbage_idx ON blob_objects (garbage_since) WHERE state = 'garbage';

CREATE TABLE blob_refs (
    storage_id  text        PRIMARY KEY,
    physical_id text        NOT NULL REFERENCES blob_objects (physical_id),
    created_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT blob_refs_id_format CHECK (storage_id ~ '^[0-9a-f]{32}$')
);
CREATE INDEX blob_refs_physical_idx ON blob_refs (physical_id);

-- Existing objects: one physical object and one reference each.
INSERT INTO blob_objects (physical_id, sha256, size_bytes)
SELECT DISTINCT ON (storage_id) storage_id, checksum_sha256, size_bytes FROM file_versions
ON CONFLICT DO NOTHING;
INSERT INTO blob_objects (physical_id, sha256, size_bytes)
SELECT DISTINCT ON (storage_id) storage_id, checksum_sha256, size_bytes FROM files
ON CONFLICT DO NOTHING;
INSERT INTO blob_refs (storage_id, physical_id) SELECT physical_id, physical_id FROM blob_objects
ON CONFLICT DO NOTHING;

-- ---------- resumable uploads ----------
CREATE TABLE upload_sessions (
    id             uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    actor_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    owner_id       uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    kind           text        NOT NULL,
    folder_id      uuid,
    file_id        uuid,
    name           text        NOT NULL DEFAULT '',
    conflict       text        NOT NULL DEFAULT 'reject',
    size_bytes     bigint      NOT NULL,
    sha256         bytea,
    received_bytes bigint      NOT NULL DEFAULT 0,
    status         text        NOT NULL DEFAULT 'active',
    result_file_id uuid,
    last_error     text        NOT NULL DEFAULT '',
    created_at     timestamptz NOT NULL DEFAULT now(),
    updated_at     timestamptz NOT NULL DEFAULT now(),
    expires_at     timestamptz NOT NULL,
    CONSTRAINT upload_sessions_kind CHECK (kind IN ('file', 'version')),
    CONSTRAINT upload_sessions_status CHECK (status IN ('active', 'completing', 'completed', 'aborted', 'failed')),
    CONSTRAINT upload_sessions_conflict CHECK (conflict IN ('reject', 'rename')),
    CONSTRAINT upload_sessions_size CHECK (size_bytes >= 0 AND received_bytes >= 0 AND received_bytes <= size_bytes),
    CONSTRAINT upload_sessions_sha_length CHECK (sha256 IS NULL OR octet_length(sha256) = 32),
    CONSTRAINT upload_sessions_target CHECK (
        (kind = 'file' AND file_id IS NULL) OR (kind = 'version' AND file_id IS NOT NULL))
);
CREATE INDEX upload_sessions_actor_idx   ON upload_sessions (actor_id, created_at DESC);
CREATE INDEX upload_sessions_expiry_idx  ON upload_sessions (expires_at);
CREATE INDEX upload_sessions_status_idx  ON upload_sessions (status, updated_at);

-- ---------- security audit log ----------
CREATE TABLE audit_log (
    id             bigint      GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    at             timestamptz NOT NULL DEFAULT now(),
    event          text        NOT NULL,
    success        boolean     NOT NULL DEFAULT true,
    actor_id       uuid        REFERENCES users (id) ON DELETE SET NULL,
    actor_label    text        NOT NULL DEFAULT '',
    target_user_id uuid        REFERENCES users (id) ON DELETE SET NULL,
    ip             text        NOT NULL DEFAULT '',
    detail         jsonb       NOT NULL DEFAULT '{}'::jsonb,
    CONSTRAINT audit_event_format CHECK (event ~ '^[a-z_]+\.[a-z_]+$')
);
CREATE INDEX audit_at_idx      ON audit_log (at DESC);
CREATE INDEX audit_event_idx   ON audit_log (event, id DESC);
CREATE INDEX audit_actor_idx   ON audit_log (actor_id, id DESC) WHERE actor_id IS NOT NULL;
