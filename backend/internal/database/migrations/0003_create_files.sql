-- Phase 2: folders, files, storage quotas.
--
-- Design notes
--  * File contents are NOT in the database. `files.storage_id` is a random
--    identifier that maps to an object on the host filesystem; user-supplied
--    names are metadata only and never become physical paths.
--  * Ownership is enforced by the schema, not just by application code: a
--    child's (parent_id, owner_id) must reference a folder with the same
--    owner, so a row can never point into another user's tree.
--  * Names are unique per folder case-insensitively (so Windows/macOS clients
--    can be supported later). Files and folders share one namespace; that
--    cross-table rule is enforced in the application under a per-owner lock,
--    the per-table rules here are the backstop.

CREATE TABLE folders (
    id         uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id   uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    parent_id  uuid,
    name       text        NOT NULL,
    created_at timestamptz NOT NULL DEFAULT now(),
    updated_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT folders_id_owner_key UNIQUE (id, owner_id),
    -- Same-owner parent. With parent_id NULL (top level) the check is skipped.
    CONSTRAINT folders_parent_fk FOREIGN KEY (parent_id, owner_id)
        REFERENCES folders (id, owner_id) ON DELETE CASCADE,
    CONSTRAINT folders_not_own_parent CHECK (parent_id IS NULL OR parent_id <> id),
    CONSTRAINT folders_name_valid CHECK (
        name <> '' AND octet_length(name) <= 255
        AND name NOT IN ('.', '..')
        AND position('/' IN name) = 0 AND position(E'\\' IN name) = 0
    )
);

-- Listing a folder and the parent-delete cascade both filter on (owner, parent).
CREATE UNIQUE INDEX folders_owner_parent_name_key ON folders (owner_id, parent_id, lower(name))
    WHERE parent_id IS NOT NULL;
CREATE UNIQUE INDEX folders_owner_root_name_key ON folders (owner_id, lower(name))
    WHERE parent_id IS NULL;

CREATE TABLE files (
    id            uuid        PRIMARY KEY DEFAULT gen_random_uuid(),
    owner_id      uuid        NOT NULL REFERENCES users (id) ON DELETE CASCADE,
    folder_id     uuid,
    name          text        NOT NULL,
    mime_type     text        NOT NULL DEFAULT 'application/octet-stream',
    size_bytes    bigint      NOT NULL,
    storage_id    text        NOT NULL,
    checksum_sha256 bytea     NOT NULL,
    created_at    timestamptz NOT NULL DEFAULT now(),
    updated_at    timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT files_folder_fk FOREIGN KEY (folder_id, owner_id)
        REFERENCES folders (id, owner_id) ON DELETE CASCADE,
    CONSTRAINT files_size_nonnegative CHECK (size_bytes >= 0),
    CONSTRAINT files_storage_id_format CHECK (storage_id ~ '^[0-9a-f]{32}$'),
    CONSTRAINT files_checksum_length CHECK (octet_length(checksum_sha256) = 32),
    CONSTRAINT files_name_valid CHECK (
        name <> '' AND octet_length(name) <= 255
        AND name NOT IN ('.', '..')
        AND position('/' IN name) = 0 AND position(E'\\' IN name) = 0
    ),
    CONSTRAINT files_mime_valid CHECK (mime_type ~ '^[^/\s;]+/[^/\s;]+$' AND char_length(mime_type) <= 127)
);

CREATE UNIQUE INDEX files_storage_id_key ON files (storage_id);
CREATE UNIQUE INDEX files_owner_folder_name_key ON files (owner_id, folder_id, lower(name))
    WHERE folder_id IS NOT NULL;
CREATE UNIQUE INDEX files_owner_root_name_key ON files (owner_id, lower(name))
    WHERE folder_id IS NULL;

-- One row per user. limit_bytes NULL means "use the server default"
-- (USER_QUOTA), so changing the default applies to everyone without an
-- individual override. used_bytes is only ever changed in the same transaction
-- as the file row it accounts for.
CREATE TABLE storage_quotas (
    user_id     uuid        PRIMARY KEY REFERENCES users (id) ON DELETE CASCADE,
    used_bytes  bigint      NOT NULL DEFAULT 0,
    limit_bytes bigint,
    updated_at  timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT storage_quotas_used_nonnegative CHECK (used_bytes >= 0),
    CONSTRAINT storage_quotas_limit_nonnegative CHECK (limit_bytes IS NULL OR limit_bytes >= 0)
);

INSERT INTO storage_quotas (user_id) SELECT id FROM users ON CONFLICT DO NOTHING;

-- Transactional outbox for physical deletions. When a file row is deleted the
-- object's id is queued here in the same transaction; the object is removed
-- from disk afterwards and the row cleared. A crash in between cannot leak an
-- object: the next sweep finishes the job.
CREATE TABLE blob_deletions (
    storage_id  text        PRIMARY KEY,
    enqueued_at timestamptz NOT NULL DEFAULT now(),
    CONSTRAINT blob_deletions_storage_id_format CHECK (storage_id ~ '^[0-9a-f]{32}$')
);
