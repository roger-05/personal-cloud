#!/usr/bin/env bash
# Installer tests.
#   tests/install-test.sh            no Docker needed: config generation and safety checks (fake docker)
#   tests/install-test.sh --docker   real install on a clean machine, upgrade, backup and restore (needs Docker; used in CI)
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
fail() { echo "FAIL: $*" >&2; exit 1; }
pass() { echo "ok   $*"; }
fresh() { # copy the project without build output into a new temp dir
  W="$(mktemp -d)"; (cd "$ROOT" && tar --exclude=node_modules --exclude=.next --exclude=.env --exclude=data --exclude=dist --exclude=.git -cf - .) | tar -xf - -C "$W"; cd "$W"
}
has() { grep -q -- "$1" .env || fail "$2 (missing $1)"; }
hasnt() { ! grep -q -- "$1" .env || fail "$2 (unexpected $1)"; }

if [[ "${1:-}" != "--docker" ]]; then
  fresh
  PC_YES=1 PC_STORAGE="$W/files" ./install.sh --config-only >/dev/null
  has "^APP_ORIGIN=http://localhost:3000" "local origin"; has "^FRONTEND_BIND=127.0.0.1" "local bind"
  has "^ALLOW_REGISTRATION=false" "registration closed by default"; has "^COOKIE_SECURE=true" "secure cookies by default"
  hasnt "ENCRYPTION_KEY_FILE" "no encryption by default"
  [[ "$(stat -c %a .env)" == 600 ]] || fail ".env must be mode 600"
  [[ -d "$W/files" ]] || fail "storage folder not created"
  [[ "$(grep ^POSTGRES_PASSWORD= .env | cut -d= -f2- | wc -c)" -gt 24 ]] || fail "database password too short"
  pass "defaults: local only, closed sign-up, private .env"

  rm .env; PC_YES=1 PC_STORAGE="$W/files" PC_FRONTEND_PORT=43123 PC_BACKEND_PORT=43124 ./install.sh --config-only >/dev/null
  has "^FRONTEND_PORT=43123" "custom frontend port"; has "^BACKEND_PORT=43124" "custom backend port"
  pass "custom bind ports"

  rm .env; PC_YES=1 PC_ACCESS=lan PC_IP=192.168.1.20 PC_QUOTA=500MB PC_OPEN=y ./install.sh --config-only >/dev/null
  has "^FRONTEND_BIND=192.168.1.20" "lan bind"; has "^APP_ORIGIN=http://192.168.1.20:3000" "lan origin"
  has "^COOKIE_SECURE=false" "lan cookie"; has "^USER_QUOTA=500MB" "quota"; has "^ALLOW_REGISTRATION=true" "open registration"
  pass "home network mode"

  rm .env; PC_YES=1 PC_ACCESS=tailscale PC_IP=100.64.1.2 PC_EXTRA_ORIGIN=http://srv.tail.ts.net:3000 PC_ENCRYPT=y ./install.sh --config-only >/dev/null
  has "^APP_ORIGIN=http://100.64.1.2:3000" "tailscale origin"
  has "^APP_ALLOWED_ORIGINS=http://localhost:3000,http://srv.tail.ts.net:3000" "tailscale extra origins"
  has "^ENCRYPTION_KEY_FILE=" "encryption on"; [[ "$(stat -c %a secrets/encryption.key)" == 600 ]] || fail "key must be mode 600"
  [[ "$(tr -d '\n' < secrets/encryption.key | wc -c)" == 64 ]] || fail "key must be 64 hex characters"
  pass "Tailscale mode and encryption key"

  rm .env; PC_YES=1 PC_ACCESS=wireguard PC_IP=10.8.0.1 PC_EXTRA_ORIGIN=http://cloud.home:3000 ./install.sh --config-only >/dev/null
  has "^FRONTEND_BIND=10.8.0.1" "wireguard bind"; has "^APP_ORIGIN=http://10.8.0.1:3000" "wireguard origin"
  has "^APP_ALLOWED_ORIGINS=http://localhost:3000,http://cloud.home:3000" "wireguard extra origins"; has "^COOKIE_SECURE=false" "wireguard cookie"
  pass "WireGuard mode"

  rm .env; PC_YES=1 PC_ACCESS=https PC_DOMAIN=cloud.example.com PC_TLS=me@example.com ./install.sh --config-only >/dev/null
  has "^APP_ORIGIN=https://cloud.example.com" "https origin"; has "^COMPOSE_PROFILES=https" "caddy profile"; has "^PC_TLS=me@example.com" "tls email"
  pass "HTTPS mode"

  for bad in "PC_ACCESS=wireguard PC_IP=10.8.0.1;reboot" "PC_ACCESS=wireguard PC_IP=wg0" "PC_QUOTA=lots" "PC_ACCESS=lan PC_IP=1.2.3.4;reboot" "PC_ACCESS=nonsense" "PC_ACCESS=https" "PC_FRONTEND_PORT=65536"; do
    rm -f .env; if env PC_YES=1 $bad ./install.sh --config-only >/dev/null 2>&1; then fail "accepted bad input: $bad"; fi
  done
  pass "bad answers are rejected"

  rm -f .env; PC_YES=1 ./install.sh --config-only >/dev/null
  if PC_YES=1 ./install.sh --config-only >/dev/null 2>&1; then fail "must not overwrite an existing .env"; fi
  pass "existing .env is never overwritten"

  # Fake docker: install starts the stack; an update whose backup fails must change nothing.
  mkdir bin; LOG="$W/docker.log"; : > "$LOG"
  cat > bin/docker <<F
#!/bin/sh
echo "\$@" >> "$LOG"
case "\$1 \$2" in "compose version"|"compose up") exit 0;; esac
[ "\$1" = info ] && exit 0
exit 1
F
  chmod +x bin/docker; rm -f .env
  PATH="$W/bin:$PATH" PC_YES=1 ./install.sh >/dev/null
  grep -q "compose up -d --build --wait" "$LOG" || fail "install did not start the stack"
  : > "$LOG"
  if PATH="$W/bin:$PATH" ./install.sh >/dev/null 2>&1; then fail "update must stop when the backup fails"; fi
  ! grep -q "compose up" "$LOG" || fail "update rebuilt the stack even though the backup failed"
  pass "update is cancelled (nothing touched) when the pre-update backup fails"
  echo "all install checks passed"; exit 0
fi

command -v docker >/dev/null || fail "--docker needs Docker"
fresh
export PC_YES=1 PC_STORAGE="$W/files"
export COMPOSE_PROJECT_NAME="personal-cloud-install-test-$$"
free_port() {
  python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()'
}
PC_FRONTEND_PORT="$(free_port)"
PC_BACKEND_PORT="$(free_port)"
export PC_FRONTEND_PORT PC_BACKEND_PORT
while [[ "$PC_FRONTEND_PORT" == "$PC_BACKEND_PORT" ]]; do
  PC_BACKEND_PORT="$(free_port)"
  export PC_BACKEND_PORT
done
trap 'docker compose down -v >/dev/null 2>&1 || true' EXIT
./install.sh >/dev/null || { ./pc logs 2>&1 | tail -50; fail "clean install failed"; }
B="http://127.0.0.1:$PC_FRONTEND_PORT"; O="Origin: http://localhost:$PC_FRONTEND_PORT"; J="Content-Type: application/json"
[[ "$(curl -fsS $B/api/v1/setup)" == *'"needs_setup":true'* ]] || fail "fresh server should need setup"
curl -fsS -c jar -H "$O" -H "$J" -d '{"email":"admin@example.com","display_name":"Admin","password":"correct horse battery"}' $B/api/v1/auth/register >/dev/null || fail "admin creation"
echo "important data" > hello.txt
ID=$(curl -fsS -b jar -H "$O" -F "file=@hello.txt" "$B/api/v1/files" | python3 -c 'import sys,json;print(json.load(sys.stdin)["file"]["id"])')
check() { [[ "$(curl -fsS -b jar $B/api/v1/files/$ID/content)" == "important data" ]] || fail "$1: file content differs"; }
check "after install"; pass "clean install, admin created, file stored"

./pc backup || fail "backup"; pass "backup"
./pc update >/dev/null || fail "update"; check "after update"; pass "update keeps data"
docker compose down >/dev/null; ./pc start >/dev/null; curl -fsS -c jar -H "$O" -H "$J" -d '{"email":"admin@example.com","password":"correct horse battery"}' $B/api/v1/auth/login >/dev/null
check "after restart"; pass "restart keeps data"
docker compose down -v >/dev/null; rm -rf "$W/files"; mkdir "$W/files"; docker compose up -d --wait --wait-timeout 180 >/dev/null
./pc restore --yes "$(ls -d backups/* | tail -1)" >/dev/null || fail "restore"
curl -fsS -c jar -H "$O" -H "$J" -d '{"email":"admin@example.com","password":"correct horse battery"}' $B/api/v1/auth/login >/dev/null
check "after restore"; pass "restore into an empty install"
echo "all docker install checks passed"
