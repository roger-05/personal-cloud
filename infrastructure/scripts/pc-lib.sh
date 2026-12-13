# Shared helpers for pc-backup.sh / pc-restore.sh. Source it; do not run it.
# shellcheck shell=bash

pc_root() { cd "$(dirname "${BASH_SOURCE[1]}")/../.." && pwd; }

die()  { echo "error: $*" >&2; exit 1; }
warn() { echo "warning: $*" >&2; }
info() { echo "==> $*"; }

# env_get FILE KEY  -> value of KEY=value in an env file (no shell evaluation, so
# a hostile or sloppy .env cannot run code).
env_get() {
  local value
  local file="$1" key="$2"
  [[ -f "$file" ]] || return 0
  value="$(awk -v prefix="${key}=" 'index($0, prefix) == 1 { value = substr($0, length(prefix) + 1); found = 1 } END { if (found) print value }' "$file")" || return $?
  printf '%s\n' "$value" | sed -e 's/^"\(.*\)"$/\1/' -e "s/^'\(.*\)'\$/\1/"
}

# Runs a PostgreSQL client tool either inside the db container (docker mode,
# where the database is deliberately not published) or locally (direct mode).
#   pg TOOL ARGS...      stdin/stdout are passed through
pg() {
  local tool="$1"; shift
  if [[ "$PC_MODE" == docker ]]; then
    ( cd "$PC_ROOT" && docker compose exec -T db "$tool" -U "$PC_DB_USER" "$@" )
  else
    "$tool" "$@"
  fi
}

# Direct mode uses the tools on this computer. A dump made by newer tools may not restore on an
# older server, so the major versions must match. (Docker mode uses the db container's own tools.)
check_pg_client() {
  [[ "$PC_MODE" == direct ]] || return 0
  local c s
  c="$(pg_dump --version | grep -oE '[0-9]+' | head -n1)"
  s="$(psql "$DATABASE_URL" -Atc 'SHOW server_version_num' 2>/dev/null | tr -d '[:space:]')"
  [[ -n "$c" && -n "$s" ]] || die "cannot work out the PostgreSQL versions (is DATABASE_URL reachable?)"
  (( s / 10000 == c )) || die "pg_dump/pg_restore are version $c but the server is version $((s / 10000)). Install postgresql-client-$((s / 10000)) and put it first in PATH. Nothing was changed."
}

# pg_dump/pg_restore/psql need the database name in docker mode, a URL in direct mode.
pg_target() { if [[ "$PC_MODE" == docker ]]; then echo "-d $PC_DB_NAME"; else echo "-d $DATABASE_URL"; fi; }

sha256_file() { sha256sum "$1" | cut -d' ' -f1; }

# Only objects/<2 hex>/<2 hex>/<32 hex> regular files and the directories above
# them may ever be extracted from a storage archive. Anything else (absolute
# paths, "..", symlinks, hard links, devices, odd names) means the archive is
# damaged or hostile and nothing is extracted.
validate_storage_tar() {
  local tarfile="$1" bad
  bad="$(tar -tvf "$tarfile" 2>&1 | awk '
    {
      type = substr($1, 1, 1)
      name = $NF
      if (type == "-") {
        if (name !~ /^objects\/[0-9a-f][0-9a-f]\/[0-9a-f][0-9a-f]\/[0-9a-f]{32}$/) print "unexpected file name: " name
      } else if (type == "d") {
        if (name !~ /^objects(\/[0-9a-f][0-9a-f]){0,2}\/?$/) print "unexpected directory: " name
      } else {
        print "forbidden entry type \"" type "\": " name
      }
    }' | head -n 5)"
  if [[ -n "$bad" ]]; then
    echo "$bad" >&2
    return 1
  fi
}

gpg_pass_args() { printf '%s\n' --batch --yes --pinentry-mode loopback --passphrase-file "$1"; }
