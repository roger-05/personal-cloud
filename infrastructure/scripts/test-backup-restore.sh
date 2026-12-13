#!/usr/bin/env bash
# End-to-end test of backup and disaster recovery with a REAL server process,
# encrypted files and a real PostgreSQL. It needs: go, psql, pg_dump, pg_restore,
# gpg, curl, python3 on PATH and TEST_DATABASE_URL pointing at a scratch
# PostgreSQL (a throw-away database is created and dropped).
#
#   TEST_DATABASE_URL=postgres://postgres@127.0.0.1:5432/postgres?sslmode=disable \
#     infrastructure/scripts/test-backup-restore.sh
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
: "${TEST_DATABASE_URL:?set TEST_DATABASE_URL}"
T="$(mktemp -d)"; PORT="${PORT:-18080}"; DB="pc_e2e_$$"
PASS=0; FAIL=0
ok()   { echo "  ok   $*"; PASS=$((PASS+1)); }
bad()  { echo "  FAIL $*"; FAIL=$((FAIL+1)); }
check() { local name="$1"; shift; if "$@" >/dev/null 2>&1; then ok "$name"; else bad "$name"; fi; }
refuse() { local name="$1"; shift; if "$@" >/dev/null 2>&1; then bad "$name (was accepted)"; else ok "$name"; fi; }

SERVER_PID=""
stop_server() { [[ -n "$SERVER_PID" ]] && kill "$SERVER_PID" 2>/dev/null && wait "$SERVER_PID" 2>/dev/null || true; SERVER_PID=""; }
cleanup() { stop_server; psql "$TEST_DATABASE_URL" -qc "DROP DATABASE IF EXISTS $DB WITH (FORCE)" >/dev/null 2>&1 || true; rm -rf "$T"; }
trap cleanup EXIT

dburl() { python3 - "$TEST_DATABASE_URL" "$1" <<'PY'
import sys, urllib.parse as u
p = u.urlsplit(sys.argv[1]); print(u.urlunsplit(p._replace(path="/" + sys.argv[2])))
PY
}
export DATABASE_URL; DATABASE_URL="$(dburl "$DB")"
export STORAGE_DIR="$T/storage" ENCRYPTION_KEY_FILE="$T/secrets/encryption.key"
mkdir -p "$STORAGE_DIR" "$T/secrets"
psql "$TEST_DATABASE_URL" -qc "CREATE DATABASE $DB" >/dev/null

echo "building"
( cd "$ROOT/backend" && go build -o "$T/server" ./cmd/server && go build -o "$T/pcctl" ./cmd/pcctl )
export PCCTL="$T/pcctl"
"$PCCTL" keygen -out "$ENCRYPTION_KEY_FILE" >/dev/null

BASE="http://127.0.0.1:$PORT/api/v1"; ORIGIN="http://localhost:3000"
start_server() {
  APP_ENV=development COOKIE_SECURE=false APP_ORIGIN="$ORIGIN" HTTP_ADDR="127.0.0.1:$PORT" LOG_LEVEL=warn \
    ARGON2_MEMORY_KIB=19456 ARGON2_ITERATIONS=2 "$T/server" >"$T/server.log" 2>&1 &
  SERVER_PID=$!
  for _ in $(seq 1 60); do curl -fs "$BASE/health/ready" >/dev/null 2>&1 && return 0; kill -0 "$SERVER_PID" 2>/dev/null || return 1; sleep 0.5; done
  return 1
}
api() { curl -s -H "Origin: $ORIGIN" -b "$T/jar" -c "$T/jar" "$@"; }
jget() { python3 -c "import sys,json; d=json.load(sys.stdin); print(eval(sys.argv[1]))" "$1"; }

echo "== setting up a server with encrypted storage"
start_server || { cat "$T/server.log"; exit 1; }
api -X POST -H 'Content-Type: application/json' -d '{"email":"owner@example.com","display_name":"Owner","password":"correct horse battery staple"}' "$BASE/auth/register" >/dev/null
head -c 3000000 /dev/urandom > "$T/big.bin"
printf 'DISASTER-RECOVERY-MARKER %.0s' $(seq 1 2000) > "$T/note.txt"
cp "$T/note.txt" "$T/note-copy.txt"   # identical content: deduplicated
FID1="$(api -F "file=@$T/big.bin" "$BASE/files" | jget "d['file']['id']")"
FID2="$(api -F "file=@$T/note.txt" "$BASE/files" | jget "d['file']['id']")"
FID3="$(api -F "file=@$T/note-copy.txt" "$BASE/files" | jget "d['file']['id']")"
api -X POST -H 'Content-Type: application/json' -d '{"name":"unfinished.bin","size":5000000}' "$BASE/uploads" >/dev/null   # a half-done upload
SUM1="$(sha256sum "$T/big.bin" | cut -d' ' -f1)"
OBJS="$(find "$STORAGE_DIR/objects" -type f | wc -l)"
check "dedup: 3 files, 2 stored objects" test "$OBJS" -eq 2
check "no plaintext marker on disk" bash -c "! grep -rq DISASTER-RECOVERY-MARKER '$STORAGE_DIR'"
stop_server

echo "== a PostgreSQL client newer than the server is refused up front"
mkdir -p "$T/fakebin"; printf '#!/bin/sh\necho "pg_dump (PostgreSQL) 99.0"\n' > "$T/fakebin/pg_dump"; chmod +x "$T/fakebin/pg_dump"
if PATH="$T/fakebin:$PATH" "$ROOT/infrastructure/scripts/pc-backup.sh" --direct --out "$T/mismatch" >"$T/mismatch.log" 2>&1; then bad "mismatched client accepted"; else
  grep -q "Install postgresql-client" "$T/mismatch.log" && ok "mismatched client refused with a clear message" || bad "refusal message missing"
fi
echo "== backup (encrypted archive, includes keys)"
echo "a long backup passphrase for the test" > "$T/pass"; chmod 600 "$T/pass"
"$ROOT/infrastructure/scripts/pc-backup.sh" --direct --env-file "$T/.env" --out "$T/backups" --passphrase-file "$T/pass" >"$T/backup.log" 2>&1 || { cat "$T/backup.log"; bad "backup failed"; }
BK="$(ls "$T/backups"/pc-backup-*.tar.gpg 2>/dev/null | head -n1)"
check "backup file created" test -f "$BK"
check "backup is not readable as a tar" bash -c "! tar -tf '$BK'"
check "no plaintext marker inside the encrypted backup" bash -c "! gpg --batch --pinentry-mode loopback --passphrase-file '$T/pass' -d '$BK' 2>/dev/null | grep -aq DISASTER-RECOVERY-MARKER"
check "no loose work files left in the backup directory" bash -c "[ -z \"\$(ls -A '$T/backups' | grep -v '^pc-backup-')\" ]"

echo "== disaster: database, files and key are all gone"
psql "$TEST_DATABASE_URL" -qc "DROP DATABASE $DB WITH (FORCE)" >/dev/null
psql "$TEST_DATABASE_URL" -qc "CREATE DATABASE $DB" >/dev/null
rm -rf "$STORAGE_DIR" "$T/secrets"; mkdir -p "$STORAGE_DIR"

echo "== restore with a WRONG passphrase is refused and changes nothing"
echo "not the passphrase" > "$T/wrong"
refuse "wrong passphrase" "$ROOT/infrastructure/scripts/pc-restore.sh" "$BK" --direct --yes --passphrase-file "$T/wrong"
check "nothing restored after refusal" test ! -d "$STORAGE_DIR/objects"

echo "== a tampered backup is refused"
mkdir -p "$T/tamper"; gpg --batch --pinentry-mode loopback --passphrase-file "$T/pass" -d "$BK" 2>/dev/null | tar -C "$T/tamper" -xf -
SETDIR="$(ls -d "$T/tamper"/pc-backup-*)"
cp -r "$SETDIR" "$T/tamper-set"
printf 'X' | dd of="$T/tamper-set/storage.tar" bs=1 seek=2000 conv=notrunc 2>/dev/null
refuse "modified storage archive" "$ROOT/infrastructure/scripts/pc-restore.sh" "$T/tamper-set" --direct --yes
check "nothing restored after tamper refusal" test ! -d "$STORAGE_DIR/objects"

echo "== a hostile archive (symlink / path escape) is refused even with a valid manifest"
rm -rf "$T/evil"; cp -r "$SETDIR" "$T/evil"
mkdir -p "$T/evilsrc/objects"; ln -s /etc/passwd "$T/evilsrc/objects/link"; echo pwned > "$T/evilsrc/objects/../escape.txt"
tar -C "$T/evilsrc" -cf "$T/evil/storage.tar" objects
rm -f "$T/evil/storage-delta.tar"; ( cd "$T/evil" && find . -type f ! -name MANIFEST.sha256 -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > MANIFEST.sha256 )
refuse "symlink in storage archive" "$ROOT/infrastructure/scripts/pc-restore.sh" "$T/evil" --direct --yes
rm -rf "$T/evil2"; cp -r "$SETDIR" "$T/evil2"; mkdir -p "$T/evil2src"; echo x > "$T/evil2src/escape"
tar -C "$T/evil2src" -cf "$T/evil2/storage.tar" --transform 's#^#../#' escape 2>/dev/null || tar -C "$T/evil2src" -cPf "$T/evil2/storage.tar" ../evil2src/escape 2>/dev/null || true
( cd "$T/evil2" && find . -type f ! -name MANIFEST.sha256 -print0 | LC_ALL=C sort -z | xargs -0 sha256sum > MANIFEST.sha256 )
refuse "path escape in storage archive" "$ROOT/infrastructure/scripts/pc-restore.sh" "$T/evil2" --direct --yes
check "nothing outside the storage dir was written" test ! -e "$T/escape.txt" -a ! -e "$T/escape"

echo "== real restore, including the encryption key"
"$ROOT/infrastructure/scripts/pc-restore.sh" "$BK" --direct --yes --passphrase-file "$T/pass" --restore-config --env-file "$T/.env" >"$T/restore.log" 2>&1 && ok "restore + post-restore checks succeeded" || { cat "$T/restore.log"; bad "restore failed"; }
check "key file restored with mode 600" test "$(stat -c %a "$ENCRYPTION_KEY_FILE")" = 600
check "unfinished upload session discarded" bash -c "[ \"\$(psql '$DATABASE_URL' -Atc 'SELECT count(*) FROM upload_sessions')\" = 0 ]"
"$PCCTL" fsck >/dev/null && ok "fsck: every object present" || bad "fsck after restore"
"$PCCTL" fsck -deep >/dev/null && ok "fsck -deep: every object decrypts and matches its SHA-256" || bad "deep fsck after restore"

echo "== the restored server serves the original bytes"
start_server && ok "server starts on restored data" || { cat "$T/server.log"; bad "server did not start"; }
rm -f "$T/jar"
api -X POST -H 'Content-Type: application/json' -d '{"email":"owner@example.com","password":"correct horse battery staple"}' "$BASE/auth/login" | grep -q '"owner@example.com"' && ok "original account can sign in" || bad "login after restore"
api "$BASE/files/$FID1/content" -o "$T/got.bin"
check "large file identical after restore" test "$(sha256sum "$T/got.bin" | cut -d' ' -f1)" = "$SUM1"
api "$BASE/files/$FID2/content" | cmp -s - "$T/note.txt" && ok "deduplicated file 1 identical" || bad "file 2 differs"
api "$BASE/files/$FID3/content" | cmp -s - "$T/note-copy.txt" && ok "deduplicated file 2 identical" || bad "file 3 differs"
api -H 'Range: bytes=1000-1999' "$BASE/files/$FID1/content" | cmp -s - <(tail -c +1001 "$T/big.bin" | head -c 1000) && ok "range request on restored encrypted file" || bad "range request"
stop_server

echo "== losing the key makes the server refuse to start rather than serve garbage"
mv "$ENCRYPTION_KEY_FILE" "$T/key.hidden"
if start_server; then bad "server started with a missing key file"; else grep -qi "encryption key file" "$T/server.log" && ok "key file configured but missing: refuses to start and says why" || bad "refusal message missing: $(tail -2 "$T/server.log")"; fi
stop_server
if ENCRYPTION_KEY_FILE="" start_server; then bad "server started with encryption unconfigured over encrypted data"; else grep -qi "lists encrypted files" "$T/server.log" && ok "encryption unconfigured over encrypted data: refuses to start and says why" || bad "refusal message missing: $(tail -2 "$T/server.log")"; fi
stop_server; mv "$T/key.hidden" "$ENCRYPTION_KEY_FILE"
start_server && ok "server starts again once the key is back" || bad "server did not recover"
stop_server

echo "== retention"
for _ in 1 2 3; do sleep 1; "$ROOT/infrastructure/scripts/pc-backup.sh" --direct --out "$T/ret" --keep 2 --live >/dev/null 2>&1; done
check "only the 2 newest backups are kept" test "$(ls "$T/ret" | wc -l)" -eq 2

echo
echo "passed: $PASS  failed: $FAIL"
[[ $FAIL -eq 0 ]]
