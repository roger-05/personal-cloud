-- Phase 3: trash, version history, activity log, share links.
--
-- Design notes
--  * Soft delete: files and folders get deleted_at. EVERY row in a trashed
--    subtree is flagged with the same deleted_at/trash_id, so "live" is always
--    a plain `deleted_at IS NULL` test (no ancestor walks). trash_root marks
--    the one row the user actually deleted; that is what the Trash page lists.
--  * Name uniqueness only applies to live rows, so a trashed name is free to
--    reuse. Restoring renames on conflict.
--  * Versions: file_versions owns the objects. files.storage_id/size/checksum
--    remain a denormalised copy of the CURRENT version so Phase 2 code paths
--    keep working. Every version has its own object (restore copies), which
--    keeps "one row <-> one object <-> its quota charge" exact.
--  * Quota (storage_quotas.used_bytes) charges every retained version and
--    every trashed item; it is refunded only when a version is purged.
--  * activity_log has no foreign key to files/folders on purpose: history
--    must outlive the item (a deletion record that vanishes with the item
--    would be useless).
--  * Share tokens are random 256-bit values. They are stored (not hashed) so
--    the owner can copy a link again later; see docs/architecture.md.

ALTER TABLE files
    ADD COLUMN deleted_at      timestamptz,
    ADD COLUMN trash_id        uuid,
    ADD COLUMN trash_root      boolean NOT NULL DEFAULT false,
    ADD COLUMN current_version integer NOT NULL DEFAULT 1,
    ADD CONSTRAINT files_id_owner_key UNIQUE (id, owner_id),
    ADD CONSTRAINT files_trash_consistent CHECK (
        (deleted_at IS NULL AND trash_id IS NULL AND NOT trash_root)
        OR (deleted_at IS NOT NULL AND trash_id IS NOT NULL)
    );

ALTER TABLE folders
    ADD COLUMN deleted_at timestamptz,
    ADD COLUMN trash_id   uuid,
    ADD COLUMN trash_root boolean NOT NULL DEFAULT false,
    ADD CONSTRAINT folders_trash_consistent CHECK (
        (deleted_at IS NULL AND trash_id IS NULL AND NOT trash_root)
        OR (deleted_at IS NOT NULL AND trash_id IS NOT NULL)
    );

DROP INDEX folders_owner_parent_name_key;
DROP INDEX folders_owner_root_name_key;
DROP INDEX files_owner_folder_name_key;
DROP INDEX files_owner_root_name_key;
CREATE UNIQUE INDEX folders_owner_parent_name_key ON folders (owner_id, parent_id, lower(name))
    WHERE parent_id IS NOT NULL AND deleted_at IS NULL;
CREATE UNIQUE INDEX folders_owner_root_name_key ON folders (owner_id, lower(name))
    WHERE parent_id IS NULL AND deleted_at IS NULL;
CREATE UNIQUE INDEX files_owner_folder_name_key ON files (owner_id, folder_id, lower(name))
    WHERE folder_id IS NOT NULL AND deleted_at IS NULL;
CREATE UNIQUE INDEX files_owner_root_name_key ON files (owner_id, lower(name))
    WHERE folder_id IS NULL AND deleted_at IS NULL;

CREATE INDEX files_owner_modified_idx ON files (owner_id, updated_at DESC) WHERE deleted_at IS NULL;
CREATE INDEX files_trash_idx   ON files   (owner_id, deleted_at) WHERE trash_root;
CREATE INDEX folders_trash_idx ON folders (owner_id, deleted_at) WHERE trash_root;
CREATE INDEX files_trash_batch_idx   ON files   (trash_id) WHERE trash_id IS NOT NULL;
CREATE INDEX folders_trash_batch_idx ON folders (trash_id) WHERE trash_id IS NOT NULL;

-- ---------- versions ----------
CREATE TABLE file_versions (
    id              uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    file_id         uuid        NOT NULL,
    owner_id        uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    version_number  integer     NOT NULL,
    storage_id      text        NOT NULL,
    size_bytes      bigint      NOT NULL,
    checksum_sha256 bytea       NOT NULL,
    mime_type       text        NOT NULL,
    created_at      timestamptz NOT NULL DEFAULT now(),
    restored_from   integer,
    CONSTRAINT file_versions_file_fk FOREIGN KEY (file_id, owner_id)
        REFERENCES files (id, owner_id) ON DELETE CASCADE,
    CONSTRAINT file_versions_number_positive CHECK (version_number >= 1),
    CONSTRAINT file_versions_size_nonnegative CHECK (size_bytes >= 0),
    CONSTRAINT file_versions_storage_id_format CHECK (storage_id ~ '^[0-9a-f]{32}$'),
    CONSTRAINT file_versions_checksum_length CHECK (octet_length(checksum_sha256) = 32)
);
CREATE UNIQUE INDEX file_versions_file_number_key ON file_versions (file_id, version_number);
CREATE UNIQUE INDEX file_versions_storage_id_key  ON file_versions (storage_id);
CREATE INDEX file_versions_owner_created_idx ON file_versions (owner_id, created_at);

-- Every existing file becomes version 1 of itself.
INSERT INTO file_versions (file_id, owner_id, version_number, storage_id, size_bytes, checksum_sha256, mime_type, created_at)
SELECT id, owner_id, 1, storage_id, size_bytes, checksum_sha256, mime_type, created_at FROM files;

-- ---------- activity ----------
CREATE TABLE activity_log (
    id         bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    owner_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    event      text        NOT NULL,
    file_id    uuid,
    folder_id  uuid,
    share_id   uuid,
    item_name  text        NOT NULL DEFAULT '',
    detail     jsonb       NOT NULL DEFAULT '{}'::jsonb,
    created_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT activity_event_format CHECK (event ~ '^[a-z_]+\.[a-z_]+$')
);
CREATE INDEX activity_owner_idx ON activity_log (owner_id, id DESC);
CREATE INDEX activity_file_idx  ON activity_log (owner_id, file_id, id DESC) WHERE file_id IS NOT NULL;
CREATE INDEX activity_share_idx ON activity_log (owner_id, share_id, id DESC) WHERE share_id IS NOT NULL;
CREATE INDEX activity_created_idx ON activity_log (created_at);

-- ---------- sharing ----------
CREATE TABLE shares (
    id               uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id         uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    file_id          uuid        NOT NULL,
    token            text        NOT NULL,
    password_hash    text,
    allow_download   boolean     NOT NULL DEFAULT true,
    expires_at       timestamptz,
    revoked_at       timestamptz,
    created_at       timestamptz NOT NULL DEFAULT now(),
    updated_at       timestamptz NOT NULL DEFAULT now(),
    access_count     bigint      NOT NULL DEFAULT 0,
    download_count   bigint      NOT NULL DEFAULT 0,
    last_accessed_at timestamptz,
    failed_attempts  integer     NOT NULL DEFAULT 0,
    locked_until     timestamptz,
    CONSTRAINT shares_file_fk FOREIGN KEY (file_id, owner_id)
        REFERENCES files (id, owner_id) ON DELETE CASCADE,
    CONSTRAINT shares_token_format CHECK (token ~ '^[A-Za-z0-9_-]{43}$')
);
CREATE UNIQUE INDEX shares_token_key ON shares (token);
CREATE INDEX shares_owner_idx ON shares (owner_id, created_at DESC);
CREATE INDEX shares_file_idx  ON shares (file_id);

-- Unlock sessions for password-protected links. Only a hash of the cookie
-- value is stored, and a session is valid for exactly one share.
CREATE TABLE share_sessions (
    token_hash bytea       PRIMARY KEY,
    share_id   uuid        NOT NULL REFERENCES shares (id) ON DELETE CASCADE,
    expires_at timestamptz NOT NULL
);
CREATE INDEX share_sessions_share_idx ON share_sessions (share_id);
CREATE INDEX share_sessions_expiry_idx ON share_sessions (expires_at);
