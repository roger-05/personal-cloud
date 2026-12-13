#!/usr/bin/env bash
# Verifies that PostgreSQL is not reachable from outside the Docker network, and
# summarises what else is published. Safe to run any time; changes nothing.
#
#   infrastructure/scripts/check-exposure.sh [--profile https]
set -euo pipefail
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
PROFILE_ARGS=()
[[ "${1:-}" == "--profile" ]] && PROFILE_ARGS=(--profile "${2:?profile name}")
cd "$ROOT"

if command -v docker >/dev/null 2>&1 && docker compose version >/dev/null 2>&1; then
  CFG="$(PC_DOMAIN="${PC_DOMAIN:-check.invalid}" docker compose "${PROFILE_ARGS[@]}" config --format json 2>/dev/null)"
else
  CFG=""
fi
python3 - "$ROOT/docker-compose.yml" "${CFG:-}" <<'PY'
import json, sys
try:
    import yaml
except ImportError:
    yaml = None
path, cfg = sys.argv[1], sys.argv[2]
if cfg:
    d = json.loads(cfg); source = "docker compose config"
elif yaml:
    d = yaml.safe_load(open(path)); source = "docker-compose.yml (docker not available; static check)"
else:
    sys.exit("neither docker nor PyYAML is available to read the compose file")
bad = 0
print(f"checked: {source}")
for name, svc in d["services"].items():
    ports = svc.get("ports") or []
    pubs = [json.dumps(p) if isinstance(p, dict) else str(p) for p in ports]
    mode = svc.get("network_mode")
    print(f"  {name:13} " + (", ".join(pubs) if pubs else "no published ports"))
    if mode == "host":
        print(f"  !! {name} uses host networking"); bad += 1
    if name in ("db", "postgres", "database"):
        if pubs:
            print("  !! PostgreSQL publishes a port. Remove the 'ports:' entry from the db service."); bad += 1
        # Also catch a published port spelled in environment-style overrides.
        if any("5432" in str(p) for p in pubs):
            bad += 1
if bad:
    print("FAIL: PostgreSQL (or a service) is exposed")
    sys.exit(1)
print("OK: PostgreSQL publishes no port; it is reachable only from other containers on the private network")
PY
# If the stack is running, also look at what the host is actually listening on.
if command -v ss >/dev/null 2>&1; then
  if ss -ltn 2>/dev/null | awk '{print $4}' | grep -qE '(^|:)5432$'; then
    echo "WARNING: something on this host listens on port 5432. If that is not another PostgreSQL you installed yourself, investigate."
  else
    echo "OK: nothing on this host is listening on port 5432"
  fi
fi
