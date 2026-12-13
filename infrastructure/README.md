# Infrastructure

- `caddy/Caddyfile`: HTTPS reverse proxy, used when `COMPOSE_PROFILES=https`.
- `scripts/pc-backup.sh`, `pc-restore.sh`, `pc-lib.sh`: used by `./pc backup` and `./pc restore` (see [docs/backup.md](../docs/backup.md)).
- `scripts/check-exposure.sh`: confirms only the intended ports are published.
- `scripts/test-backup-restore.sh`: end-to-end backup and disaster-recovery test.
