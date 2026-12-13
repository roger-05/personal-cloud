#!/usr/bin/env bash
# shellcheck disable=SC2046
# Backs up a Personal Cloud server: the PostgreSQL database, the stored files
# and (optionally, encrypted) the configuration and encryption keys.
#
#   scripts/pc-backup.sh [options]
#
#   --out DIR                where backups go (default ./backups)
#   --keep N                 keep only the N newest backups there (default: keep all)
#   --passphrase-file FILE   encrypt the whole backup with this passphrase (gpg, AES-256).
#                            Required to include .env and encryption keys.
#   --include-secrets        include .env and key files WITHOUT encrypting the backup
#                            (not recommended: anyone holding the backup holds the keys)
#   --live                   do not stop the backend while copying (see docs/backup.md)
#   --direct                 run against a local PostgreSQL instead of the docker compose stack
#   --env-file FILE          env file to read (default <project>/.env)
#
# Direct mode reads DATABASE_URL, STORAGE_DIR and optionally ENCRYPTION_KEY_FILE
# from the environment, and runs PC_STOP_CMD / PC_START_CMD around the copy if set.
set -euo pipefail
PC_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
# shellcheck source=pc-lib.sh
source "$(dirname "${BASH_SOURCE[0]}")/pc-lib.sh"

PC_MODE=docker; OUT="$PC_ROOT/backups"; KEEP=0; PASSFILE=""; INCLUDE_SECRETS=0; LIVE=0; ENVFILE="$PC_ROOT/.env"
while [[ $# -gt 0 ]]; do
  case "$1" in
    --out) OUT="$2"; shift 2;;
    --keep) KEEP="$2"; shift 2;;
    --passphrase-file) PASSFILE="$2"; shift 2;;
    --include-secrets) INCLUDE_SECRETS=1; shift;;
    --live) LIVE=1; shift;;
    --direct) PC_MODE=direct; shift;;
    --env-file) ENVFILE="$2"; shift 2;;
    -h|--help) sed -n '2,19p' "${BASH_SOURCE[0]}"; exit 0;;
    *) die "unknown option: $1";;
  esac
done
[[ "$KEEP" =~ ^[0-9]+$ ]] || die "--keep must be a number"
[[ -z "$PASSFILE" || -r "$PASSFILE" ]] || die "cannot read passphrase file $PASSFILE"
[[ -z "$PASSFILE" ]] || command -v gpg >/dev/null || die "gpg is required for --passphrase-file"
if [[ -n "$PASSFILE" && ! -s "$PASSFILE" ]]; then die "passphrase file is empty"; fi

if [[ "$PC_MODE" == docker ]]; then
  command -v docker >/dev/null || die "docker not found (use --direct for a non-docker install)"
  PC_DB_USER="$(env_get "$ENVFILE" POSTGRES_USER)"; PC_DB_USER="${PC_DB_USER:-personalcloud}"
  PC_DB_NAME="$(env_get "$ENVFILE" POSTGRES_DB)";   PC_DB_NAME="${PC_DB_NAME:-personalcloud}"
  STORAGE="$(env_get "$ENVFILE" STORAGE_PATH)";     STORAGE="${STORAGE:-./data/storage}"
  [[ "$STORAGE" = /* ]] || STORAGE="$PC_ROOT/${STORAGE#./}"
  SECRETS_DIR="$(env_get "$ENVFILE" SECRETS_PATH)"; SECRETS_DIR="${SECRETS_DIR:-./secrets}"
  [[ "$SECRETS_DIR" = /* ]] || SECRETS_DIR="$PC_ROOT/${SECRETS_DIR#./}"
else
  : "${DATABASE_URL:?direct mode needs DATABASE_URL}"; : "${STORAGE_DIR:?direct mode needs STORAGE_DIR}"
  check_pg_client
  STORAGE="$STORAGE_DIR"; SECRETS_DIR=""   # direct mode backs up the one key file named by ENCRYPTION_KEY_FILE
fi
[[ -d "$STORAGE/objects" ]] || die "no object store at $STORAGE/objects"

if [[ -z "$PASSFILE" && $INCLUDE_SECRETS -eq 0 ]]; then
  warn "no --passphrase-file: this backup will NOT contain your .env or encryption keys."
  warn "The database dump itself still holds password hashes, share tokens and file names: store it somewhere you trust."
fi
if [[ -z "$PASSFILE" && $INCLUDE_SECRETS -eq 1 ]]; then
  warn "including secrets in an unencrypted backup: whoever can read it can read your encrypted files too."
fi

umask 077
mkdir -p "$OUT"
STAMP="$(date -u +%Y%m%dT%H%M%SZ)"
NAME="pc-backup-$STAMP"
WORK="$(mktemp -d "$OUT/.work-XXXXXX")"
SET="$WORK/$NAME"; mkdir -p "$SET"

STOPPED=0
cleanup() {
  local rc=$?
  if [[ $STOPPED -eq 1 ]]; then
    info "restarting the server"
    if [[ "$PC_MODE" == docker ]]; then ( cd "$PC_ROOT" && docker compose start backend >/dev/null ) || warn "could not restart the backend: run 'docker compose start backend'"
    elif [[ -n "${PC_START_CMD:-}" ]]; then bash -c "$PC_START_CMD" || warn "PC_START_CMD failed"; fi
  fi
  rm -rf "$WORK"
  exit $rc
}
trap cleanup EXIT

# --- quiesce: with the backend stopped nothing can change between the database
# dump and the file copy, so the two are exactly consistent.
if [[ $LIVE -eq 0 ]]; then
  if [[ "$PC_MODE" == docker ]]; then
    info "stopping the backend for a consistent snapshot (use --live to skip)"
    ( cd "$PC_ROOT" && docker compose stop backend >/dev/null ); STOPPED=1
  elif [[ -n "${PC_STOP_CMD:-}" ]]; then
    info "running PC_STOP_CMD"; bash -c "$PC_STOP_CMD"; STOPPED=1
  fi
fi

cd "$WORK"
MARK="$WORK/.marker"; : > "$MARK"
# --- pass 1 of the file copy (live mode only needs two passes; harmless otherwise)
info "copying stored files"
tar -C "$STORAGE" -cf "$SET/storage.tar" objects

info "dumping the database"
pg pg_dump $(pg_target) --format=custom --no-owner --no-privileges > "$SET/db.dump"
[[ -s "$SET/db.dump" ]] || die "database dump is empty"
SCHEMA="$(pg psql $(pg_target) -Atc 'SELECT max(version) FROM schema_migrations' | tr -d '[:space:]')"

if [[ $LIVE -eq 1 ]]; then
  # Objects created while the dump was running are referenced by it but were not in
  # the first archive: add them. (Objects created AND deleted inside the window
  # cannot be captured; only the default stopped-backend mode rules that out.)
  info "live mode: adding files stored during the dump"
  ( cd "$STORAGE" && find objects -type f -newer "$MARK" -print0 ) | tar -C "$STORAGE" --null -T - -cf "$SET/storage-delta.tar" 2>/dev/null || true
  # (the marker predates pass 1, so the delta is a superset of what is new: fine)
fi

if [[ -n "$PASSFILE" || $INCLUDE_SECRETS -eq 1 ]]; then
  info "including configuration and keys"
  mkdir -p "$SET/config"
  [[ -f "$ENVFILE" ]] && cp "$ENVFILE" "$SET/config/env"
  if [[ -n "$SECRETS_DIR" && -d "$SECRETS_DIR" ]]; then
    mkdir -p "$SET/config/secrets"
    find "$SECRETS_DIR" -maxdepth 1 -type f ! -name .gitkeep -exec cp {} "$SET/config/secrets/" \;
  elif [[ -n "${ENCRYPTION_KEY_FILE:-}" && -f "${ENCRYPTION_KEY_FILE}" ]]; then
    mkdir -p "$SET/config/secrets"; cp "$ENCRYPTION_KEY_FILE" "$SET/config/secrets/"
  fi
fi

OBJECTS="$(tar -tf "$SET/storage.tar" | grep -c -E '[0-9a-f]{32}$' || true)"
cat > "$SET/backup.json" <<JSON
{
  "format": 1,
  "created_at": "$(date -u +%Y-%m-%dT%H:%M:%SZ)",
  "schema_version": ${SCHEMA:-0},
  "objects": $OBJECTS,
  "live": $([[ $LIVE -eq 1 ]] && echo true || echo false),
  "contains_secrets": $([[ -d "$SET/config" ]] && echo true || echo false),
  "encrypted_archive": $([[ -n "$PASSFILE" ]] && echo true || echo false),
  "mode": "$PC_MODE"
}
JSON
( cd "$SET" && find . -type f ! -name MANIFEST.sha256 -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > MANIFEST.sha256 )

if [[ -n "$PASSFILE" ]]; then
  info "encrypting the backup (gpg, AES-256)"
  tar -C "$WORK" -cf - "$NAME" | gpg $(gpg_pass_args "$PASSFILE") --symmetric --cipher-algo AES256 -o "$OUT/$NAME.tar.gpg"
  RESULT="$OUT/$NAME.tar.gpg"
else
  mv "$SET" "$OUT/$NAME"
  RESULT="$OUT/$NAME"
fi
chmod -R go-rwx "$RESULT"

if [[ "$KEEP" -gt 0 ]]; then
  # Names sort chronologically. Only our own pattern is ever touched.
  mapfile -t old < <(find "$OUT" -maxdepth 1 -name 'pc-backup-*' -printf '%f\n' | LC_ALL=C sort -r | tail -n +"$((KEEP+1))")
  for o in "${old[@]:-}"; do
    [[ -n "$o" && "$o" =~ ^pc-backup-[0-9]{8}T[0-9]{6}Z(\.tar\.gpg)?$ ]] || continue
    info "retention: removing $o"; rm -rf -- "${OUT:?}/$o"
  done
fi

info "backup complete: $RESULT"
echo "   $OBJECTS stored objects, schema version ${SCHEMA:-?}"
if [[ -z "$PASSFILE" && $INCLUDE_SECRETS -eq 0 ]]; then
  echo "   encryption keys are NOT in this backup - keep your key file somewhere separate and safe"
fi
