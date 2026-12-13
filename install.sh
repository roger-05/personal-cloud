#!/usr/bin/env bash
# Personal Cloud installer. Safe to run again: on an existing install it updates instead.
#   ./install.sh                 ask a few questions, then install and start
#   PC_YES=1 ./install.sh        accept every default (override with PC_STORAGE, PC_QUOTA, PC_ACCESS, ...)
#   ./install.sh --config-only   write .env and create folders, do not start anything
set -euo pipefail
cd "$(dirname "${BASH_SOURCE[0]}")"

CONFIG_ONLY=0; [[ "${1:-}" == "--config-only" ]] && CONFIG_ONLY=1
die() { echo "error: $*" >&2; exit 1; }

ask() { # ask VAR "Question" default  (a preset VAR or PC_YES skips the prompt)
  [[ -n "${!1:-}" ]] && return
  if [[ -n "${PC_YES:-}" || ! -t 0 ]]; then printf -v "$1" '%s' "$3"; return; fi
  local r; read -r -p "$2 [$3]: " r || true; printf -v "$1" '%s' "${r:-$3}"
}
yes() { case "${!1:-}" in y|Y|yes|1|true) return 0;; esac; return 1; }
ask_yn() { # ask_yn VAR "Question" (default no)
  [[ -n "${!1:-}" ]] && return
  if [[ -n "${PC_YES:-}" || ! -t 0 ]]; then printf -v "$1" n; return; fi
  local r; read -r -p "$2 [y/N]: " r || true; printf -v "$1" '%s' "${r:-n}"
}
lan_ip() {
  ip -4 route get 1.1.1.1 2>/dev/null | awk '{for(i=1;i<=NF;i++) if($i=="src"){print $(i+1);exit}}' ||
    ipconfig getifaddr en0 2>/dev/null || hostname -I 2>/dev/null | awk '{print $1}'
}
wg_ip() { # address of the first WireGuard interface on this computer (needs no root)
  ip -4 -o addr show type wireguard 2>/dev/null | awk '{sub(/\/.*/, "", $4); print $4; exit}'
}
rand() { openssl rand -hex "$1" 2>/dev/null || head -c "$1" /dev/urandom | od -An -tx1 | tr -d ' \n'; }

if [[ $CONFIG_ONLY -eq 0 ]]; then
  command -v docker >/dev/null || die "Docker is not installed. Get it from https://docs.docker.com/get-docker/ and run this again."
  docker compose version >/dev/null 2>&1 || die "Docker Compose is missing. Update Docker (https://docs.docker.com/compose/install/)."
  docker info >/dev/null 2>&1 || die "Docker is installed but not running, or you lack permission (Linux: add yourself to the 'docker' group, then log in again)."
fi

if [[ -f .env && $CONFIG_ONLY -eq 0 ]]; then
  echo "Existing install found: updating (your files and settings are kept)."
  exec ./pc update
fi
[[ -f .env ]] && die ".env already exists. Delete it to run the setup questions again."

echo "Personal Cloud setup. Press Enter to accept the value in [brackets]."
echo

ask PC_STORAGE "Folder for your files" "$PWD/data/storage"
ask PC_QUOTA "Storage limit per user (e.g. 500MB, 10GiB, 2TiB)" "10GiB"
[[ "$PC_QUOTA" =~ ^[0-9]+(\.[0-9]+)?[[:space:]]?([KMGT]i?B|B)?$ ]] || die "Storage limit '$PC_QUOTA' is not a size like 10GiB."
[[ "$PC_STORAGE" == /* ]] || PC_STORAGE="$PWD/$PC_STORAGE"

if [[ -z "${PC_ACCESS:-}" && -z "${PC_YES:-}" && -t 0 ]]; then
  echo
  echo "Who should be able to reach it?"
  echo "  1) Only this computer"
  echo "  2) Devices on my home network"
  echo "  3) My devices anywhere, using Tailscale (free account, easiest; needs Tailscale installed)"
  echo "  4) My devices anywhere, using WireGuard (no account; you set up the tunnel first, see docs/remote-access.md)"
  echo "  5) A web address with HTTPS (needs a domain name pointing here)"
  PC_CHOICE=""; ask PC_CHOICE "Choose" 1
  case "$PC_CHOICE" in 1) PC_ACCESS=local;; 2) PC_ACCESS=lan;; 3) PC_ACCESS=tailscale;; 4) PC_ACCESS=wireguard;; 5) PC_ACCESS=https;; *) die "choose 1-5";; esac
fi
PC_ACCESS="${PC_ACCESS:-local}"
PORT="${PC_FRONTEND_PORT:-3000}"; BACKEND_PORT="${PC_BACKEND_PORT:-8080}"
[[ "$PORT" =~ ^[1-9][0-9]{0,4}$ ]] && (( PORT <= 65535 )) || die "PC_FRONTEND_PORT must be a port number from 1 to 65535."
[[ "$BACKEND_PORT" =~ ^[1-9][0-9]{0,4}$ ]] && (( BACKEND_PORT <= 65535 )) || die "PC_BACKEND_PORT must be a port number from 1 to 65535."
BIND=127.0.0.1; ORIGIN="http://localhost:$PORT"; SECURE=true; EXTRA=""; PROFILE=""; DOMAIN=""; TLS=internal

case "$PC_ACCESS" in
  local) ;;
  lan)
    ip="$(lan_ip)"; ask PC_IP "This computer's network address" "$ip"
    [[ "$PC_IP" =~ ^[0-9a-fA-F:.]+$ ]] || die "'$PC_IP' is not an IP address."
    BIND="$PC_IP"; ORIGIN="http://$PC_IP:$PORT"; SECURE=false; EXTRA="http://localhost:$PORT"
    echo "Note: plain HTTP. Use it only on a network you trust." ;;
  tailscale)
    ip="$(tailscale ip -4 2>/dev/null | head -n1 || true)"; ask PC_IP "Tailscale address of this computer" "${ip:-100.x.y.z}"
    [[ "$PC_IP" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "'$PC_IP' is not a Tailscale IP (run: tailscale ip -4)."
    BIND="$PC_IP"; ORIGIN="http://$PC_IP:$PORT"; SECURE=false; EXTRA="http://localhost:$PORT"
    ask PC_EXTRA_ORIGIN "Another address you will type (e.g. http://myserver.tailnet.ts.net:3000), or blank" ""
    [[ -z "$PC_EXTRA_ORIGIN" ]] || EXTRA="$EXTRA,$PC_EXTRA_ORIGIN" ;;
  wireguard)
    ip="$(wg_ip || true)"; ask PC_IP "WireGuard address of this computer (the tunnel must be set up and running)" "${ip:-10.8.0.1}"
    [[ "$PC_IP" =~ ^[0-9]+\.[0-9]+\.[0-9]+\.[0-9]+$ ]] || die "'$PC_IP' is not a WireGuard IP (run: ip -4 addr show type wireguard)."
    BIND="$PC_IP"; ORIGIN="http://$PC_IP:$PORT"; SECURE=false; EXTRA="http://localhost:$PORT"
    ask PC_EXTRA_ORIGIN "Another address you will type (e.g. http://cloud.home:3000), or blank" ""
    [[ -z "$PC_EXTRA_ORIGIN" ]] || EXTRA="$EXTRA,$PC_EXTRA_ORIGIN"
    echo "Note: plain HTTP, protected by the WireGuard tunnel. Only devices in the tunnel can reach it." ;;
  https)
    ask PC_DOMAIN "Domain name (e.g. cloud.example.com)" ""; [[ -n "$PC_DOMAIN" ]] || die "A domain name is required."
    ask PC_TLS "Email for Let's Encrypt certificates (or 'internal' for a private certificate)" "internal"
    DOMAIN="$PC_DOMAIN"; TLS="$PC_TLS"; ORIGIN="https://$DOMAIN"; PROFILE=https ;;
  *) die "PC_ACCESS must be local, lan, tailscale, wireguard or https." ;;
esac

echo; echo "Everyone with an account can view and download all files here (only owners and admins can change them)."
ask_yn PC_OPEN "Let anyone who can reach the server create an account? (No: you add people yourself)"
ask_yn PC_ENCRYPT "Encrypt files on disk? (You must back up the key; without it the files are unreadable)"

umask 077
mkdir -p "$PC_STORAGE" secrets
KEYLINE=""
if yes PC_ENCRYPT; then
  [[ -f secrets/encryption.key ]] || { rand 32 > secrets/encryption.key; chmod 600 secrets/encryption.key; }
  KEYLINE="ENCRYPTION_KEY_FILE=/run/pc-secrets/encryption.key"
fi

{
  echo "POSTGRES_PASSWORD=$(rand 24)"
  echo "PC_UID=$(id -u)"; echo "PC_GID=$(id -g)"
  echo "STORAGE_PATH=$PC_STORAGE"; echo "USER_QUOTA=$PC_QUOTA"
  echo "BACKEND_PORT=$BACKEND_PORT"
  echo "APP_ENV=production"
  echo "FRONTEND_BIND=$BIND"; echo "FRONTEND_PORT=$PORT"; echo "APP_ORIGIN=$ORIGIN"
  echo "APP_ALLOWED_ORIGINS=$EXTRA"; echo "COOKIE_SECURE=$SECURE"
  if yes PC_OPEN; then echo "ALLOW_REGISTRATION=true"; else echo "ALLOW_REGISTRATION=false"; fi
  [[ -z "$KEYLINE" ]] || echo "$KEYLINE"
  if [[ -n "$PROFILE" ]]; then echo "COMPOSE_PROFILES=https"; echo "PC_DOMAIN=$DOMAIN"; echo "PC_TLS=$TLS"; fi
} > .env
chmod 600 .env
echo; echo "Settings saved to .env"
[[ $CONFIG_ONLY -eq 1 ]] && exit 0

echo "Building and starting (the first run takes a few minutes)..."
docker compose up -d --build --wait --wait-timeout 180 || die "Start-up failed. Run './pc logs' to see why."

echo
echo "Done. Open $ORIGIN and create the administrator account."
echo "Manage it with ./pc (start, stop, status, logs, backup, restore, update)."
yes PC_ENCRYPT && echo "IMPORTANT: copy secrets/encryption.key somewhere safe. Without it your files cannot be recovered."
echo "Make your first backup soon: ./pc backup"
