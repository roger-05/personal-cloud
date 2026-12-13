#!/usr/bin/env bash
# shellcheck disable=SC2046
# Restores a Personal Cloud backup made by pc-backup.sh.
#
#   scripts/pc-restore.sh BACKUP [options]
#
#   BACKUP                   a backup directory or a .tar.gpg file
#   --passphrase-file FILE   passphrase for an encrypted backup
#   --restore-config         also restore the .env (as .env.restored, never over a live .env)
#                            and encryption keys (only files that do not exist yet)
#   --yes                    do not ask for confirmation
#   --no-start               leave the services stopped afterwards
#   --direct                 restore into a local PostgreSQL instead of the docker compose stack
#   --env-file FILE          env file to read (default <project>/.env)
#
# THIS REPLACES the database contents and the stored files. The previous object
# store is kept next to it as objects.before-restore-<time> so a mistake can be undone.
set -euo pipefail
PC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=pc-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/pc-lib.sh"

PC_MODE=docker; BACKUP=""; PASSFILE=""; RESTORE_CONFIG=0; YES=0; START=1; ENVFILE="$PC_ROOT/.env"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --passphrase-file) PASSFILE="$2"; shift 2;;
    --restore-config) RESTORE_CONFIG=1; shift;;
    --yes) YES=1; shift;;
    --no-start) START=0; shift;;
    --direct) PC_MODE=direct; shift;;
    --env-file) ENVFILE="$2"; shift 2;;
    -h|--help) sed -n '2,17p' "${BASH_SOURCE[0]}"; exit 0;;
    -*) die "unknown option: $1";;
    *) [[ -z "$BACKUP" ]] || die "more than one backup given"; BACKUP="$1"; shift;;
  esac
done
[[ -n "$BACKUP" ]] || die "which backup? usage: pc-restore.sh BACKUP [options]"
[[ -e "$BACKUP" ]] || die "$BACKUP does not exist"

if [[ "$PC_MODE" == docker ]]; then
  command -v docker >/dev/null || die "docker not found (use --direct for a non-docker install)"
  PC_DB_USER="$(env_get "$ENVFILE" POSTGRES_USER)"; PC_DB_USER="${PC_DB_USER:-personalcloud}"
  PC_DB_NAME="$(env_get "$ENVFILE" POSTGRES_DB)";   PC_DB_NAME="${PC_DB_NAME:-personalcloud}"
  STORAGE="$(env_get "$ENVFILE" STORAGE_PATH)";     STORAGE="${STORAGE:-./data/storage}"
  [[ "$STORAGE" = /* ]] || STORAGE="$PC_ROOT/${STORAGE#./}"
  SECRETS_DIR="$(env_get "$ENVFILE" SECRETS_PATH)"; SECRETS_DIR="${SECRETS_DIR:-./secrets}"
  [[ "$SECRETS_DIR" = /* ]] || SECRETS_DIR="$PC_ROOT/${SECRETS_DIR#./}"
  PC_UID="$(env_get "$ENVFILE" PC_UID)"; PC_GID="$(env_get "$ENVFILE" PC_GID)"
else
  : "${DATABASE_URL:?direct mode needs DATABASE_URL}"; : "${STORAGE_DIR:?direct mode needs STORAGE_DIR}"
  check_pg_client
  STORAGE="$STORAGE_DIR"; PC_UID=""; PC_GID=""
  # Keys go back to where the server will look for them.
  if [[ -n "${ENCRYPTION_KEY_FILE:-}" ]]; then SECRETS_DIR="$(dirname "$ENCRYPTION_KEY_FILE")"; else SECRETS_DIR=""; fi
fi

umask 077
WORK="$(mktemp -d)"
cleanup() { rm -rf "$WORK"; }
trap cleanup EXIT

# --- 1. open the backup (decrypting if needed)
if [[ -d "$BACKUP" ]]; then
  SET="$BACKUP"
else
  [[ "$BACKUP" == *.gpg ]] || die "$BACKUP is neither a backup directory nor a .tar.gpg file"
  [[ -n "$PASSFILE" && -r "$PASSFILE" ]] || die "this backup is encrypted: pass --passphrase-file FILE"
  info "decrypting"
  gpg $(gpg_pass_args "$PASSFILE") --decrypt "$BACKUP" 2>"$WORK/gpg.err" | tar -C "$WORK" -xf - 2>"$WORK/tar.err" \
    || { cat "$WORK/gpg.err" >&2; die "could not decrypt (wrong passphrase, or the file is damaged)"; }
  SET="$(find "$WORK" -maxdepth 1 -type d -name 'pc-backup-*' | head -n1)"
  [[ -n "$SET" ]] || die "the archive does not contain a backup"
fi

# --- 2. verify integrity before touching anything
info "verifying checksums"
[[ -f "$SET/MANIFEST.sha256" && -f "$SET/db.dump" && -f "$SET/storage.tar" ]] || die "backup is incomplete (missing manifest, database dump or storage archive)"
( cd "$SET" && sha256sum --quiet -c MANIFEST.sha256 ) || die "checksum verification FAILED: the backup is damaged or has been modified. Nothing was changed."
for t in "$SET/storage.tar" "$SET/storage-delta.tar"; do
  [[ -f "$t" ]] || continue
  validate_storage_tar "$t" || die "$(basename "$t") contains entries that are not stored objects. Nothing was changed."
done
if [[ "$PC_MODE" == docker ]]; then
  ( cd "$PC_ROOT" && docker compose run --rm --no-deps -T db pg_restore -l < "$SET/db.dump" ) >/dev/null 2>&1 \
    || die "the database dump is not readable by pg_restore. Nothing was changed."
else
  pg_restore -l "$SET/db.dump" >/dev/null 2>&1 || die "the database dump is not readable by pg_restore. Nothing was changed."
fi
BK_SCHEMA="$(grep -o '"schema_version": *[0-9]*' "$SET/backup.json" | grep -o '[0-9]*$' || echo '?')"
BK_OBJECTS="$(grep -o '"objects": *[0-9]*' "$SET/backup.json" | grep -o '[0-9]*$' || echo '?')"
echo "   backup: schema $BK_SCHEMA, $BK_OBJECTS objects, $(grep -o '"created_at": *"[^"]*"' "$SET/backup.json" | cut -d'"' -f4)"

# --- 3. confirm
if [[ $YES -eq 0 ]]; then
  echo
  echo "This will REPLACE the database and the stored files with the backup."
  read -r -p "Type 'restore' to continue: " ans
  [[ "$ans" == restore ]] || die "cancelled"
fi

# --- 4. stop the application, keep the database
if [[ "$PC_MODE" == docker ]]; then
  info "stopping the application"
  ( cd "$PC_ROOT" && docker compose stop caddy frontend backend >/dev/null 2>&1 || true
    docker compose up -d db >/dev/null
    for _ in $(seq 1 60); do docker compose exec -T db pg_isready -U "$PC_DB_USER" -d "$PC_DB_NAME" >/dev/null 2>&1 && break; sleep 1; done )
elif [[ -n "${PC_STOP_CMD:-}" ]]; then bash -c "$PC_STOP_CMD"; fi

# --- 5. database
info "restoring the database"
pg pg_restore $(pg_target) --clean --if-exists --no-owner --no-privileges --exit-on-error < "$SET/db.dump" \
  || die "database restore failed; the previous object store has not been touched. Fix the problem and run the restore again."

# --- 6. files (previous store is moved aside, never deleted)
info "restoring stored files"
mkdir -p "$STORAGE"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
if [[ -d "$STORAGE/objects" ]]; then mv "$STORAGE/objects" "$STORAGE/objects.before-restore-$STAMP"; fi
mkdir -p "$STORAGE/objects"
for t in "$SET/storage.tar" "$SET/storage-delta.tar"; do
  [[ -f "$t" ]] || continue
  tar -C "$STORAGE" -xf "$t" --no-same-owner --no-same-permissions --no-overwrite-dir
done
chmod -R u+rwX,go-rwx "$STORAGE/objects"
rm -rf "$STORAGE/tmp" "$STORAGE/uploads"; mkdir -p "$STORAGE/tmp"
if [[ -n "${PC_UID:-}" && "$(id -u)" == 0 ]]; then chown -R "$PC_UID:${PC_GID:-$PC_UID}" "$STORAGE"; fi
info "previous object store kept as $STORAGE/objects.before-restore-$STAMP (delete it once you are satisfied)"

# --- 7. configuration and keys
if [[ -d "$SET/config" ]]; then
  if [[ $RESTORE_CONFIG -eq 1 ]]; then
    info "restoring configuration and keys"
    if [[ -f "$SET/config/env" ]]; then cp "$SET/config/env" "${ENVFILE}.restored"; chmod 600 "${ENVFILE}.restored"; echo "   wrote ${ENVFILE}.restored (compare it with your .env)"; fi
    if [[ -d "$SET/config/secrets" && -n "$SECRETS_DIR" ]]; then
      mkdir -p "$SECRETS_DIR"; chmod 700 "$SECRETS_DIR"
      for f in "$SET"/config/secrets/*; do
        [[ -f "$f" ]] || continue
        dest="$SECRETS_DIR/$(basename "$f")"
        if [[ -e "$dest" ]]; then
          cmp -s "$f" "$dest" && continue
          warn "$dest already exists and DIFFERS from the backed-up key; not overwriting. The backed-up copy is in the backup."
        else
          cp "$f" "$dest"; chmod 600 "$dest"; echo "   restored key file $dest"
          if [[ -n "${PC_UID:-}" && "$(id -u)" == 0 ]]; then chown "$PC_UID:${PC_GID:-$PC_UID}" "$dest"; fi
        fi
      done
    fi
  else
    echo "   the backup contains configuration and keys; add --restore-config to restore them"
  fi
fi

# --- 8. bring the application back and verify
RC=0
if [[ $START -eq 1 ]]; then
  info "starting the application and checking the restored data"
  if [[ "$PC_MODE" == docker ]]; then
    ( cd "$PC_ROOT" && docker compose run --rm --no-deps --entrypoint pcctl backend post-restore ) || RC=$?
    ( cd "$PC_ROOT" && docker compose up -d --wait --wait-timeout 180 >/dev/null )
  else
    if [[ -n "${PCCTL:-}" ]]; then "$PCCTL" post-restore || RC=$?; else warn "set PCCTL=/path/to/pcctl to run the post-restore check"; fi
    if [[ -n "${PC_START_CMD:-}" ]]; then bash -c "$PC_START_CMD"; fi
  fi
else
  info "services left stopped (--no-start). Next: pcctl post-restore, then start the stack."
fi
if [[ $RC -ne 0 ]]; then
  warn "post-restore checks reported problems (exit $RC). The server may still start, but some files could be missing."
  exit "$RC"
fi
info "restore complete"
