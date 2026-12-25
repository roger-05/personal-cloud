# Troubleshooting

First look: `./pc status` and `./pc logs`.

| Problem | Fix |
|---|---|
| Installer says Docker is not running or permission denied | Start Docker. On Linux add yourself to the `docker` group (`sudo usermod -aG docker $USER`) and log in again. |
| Page does not open | `./pc status`: all services should be `healthy`. Use `./pc url` for the right address. |
| `403 origin_not_allowed` or "request blocked" | The address in the browser differs from `APP_ORIGIN`. Fix `APP_ORIGIN` or add the address to `APP_ALLOWED_ORIGINS` in `.env`, then `docker compose up -d`. |
| Sign-in works then you are signed out again (home network, `http://`) | `COOKIE_SECURE` must be `false` for plain HTTP, `true` for HTTPS. |
| Port 3000 already in use | Set `FRONTEND_PORT=3001` in `.env` and update `APP_ORIGIN`; `docker compose up -d`. |
| Backend keeps restarting: password authentication failed | `POSTGRES_PASSWORD` in `.env` no longer matches the existing database. Restore the original `.env`. Do not run `docker compose down -v`; that deletes the database. |
| Backend will not start: encryption key | `ENCRYPTION_KEY_FILE` is set but `secrets/encryption.key` is missing or not mode 600. Put the original key back; `chmod 600`. |
| Permission denied on the storage folder | Check the folder is on a normal disk and that `PC_UID`/`PC_GID` in `.env` match `id -u` and `id -g`. |
| Upload refused: storage limit | The user reached their limit. Admin page, raise it. |
| Disk full | Free space or move `STORAGE_PATH`. Empty trash; lower `VERSION_RETENTION_COUNT`. |
| Forgot password | Choose **Forgot password?** on the sign-in page, then ask your administrator for a temporary password. Only administrator? Run `./pc temp-password you@example.com` on the server. |
| Cannot reach it from another device | Re-run setup choosing network access, check the computer's firewall allows TCP 3000, and that `FRONTEND_BIND` is not `127.0.0.1`. |
| Update failed | Nothing was changed if the backup failed. If the new version misbehaves: `./pc restore backups/<newest>`. |

## Desktop client

| Message | Fix |
|---|---|
| `this device is not set up` | Run `pcsync login`. |
| Certificate error | Private HTTPS: `pcsync login --ca-cert ca.pem`. |
| Refuses `http://` address | Plain HTTP outside localhost needs `--allow-insecure`. |
| File listed in `pcsync conflicts` | `pcsync resolve ID keep-local\|keep-remote\|keep-both`. |
| Device was removed by the admin | `pcsync logout --purge`, then log in again. |

## Check data health

```bash
docker compose exec backend pcctl fsck          # quick
docker compose exec backend pcctl fsck -deep    # re-reads and verifies every file
```

## Still stuck ?

Open an issue with the output of `./pc status` and the last lines of `./pc logs` (remove any private data first).
