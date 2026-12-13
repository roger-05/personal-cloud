# Administrator guide

The first account is the administrator. Open **Admin** in the web app.

## Users

- **Add user**: name, email, password. Works even when public sign-up is closed. Tell them the password. There is no password change or reset feature yet (see Known limitations).
- **Disable** a user: signs them out everywhere and revokes their desktop devices. You cannot disable yourself or the last administrator.
- **Storage limit** per user, or back to the default (`USER_QUOTA`).
- **Revoke sessions / devices** if a laptop is lost.

Everyone with an account can view and download all files on the server. Only the owner or an administrator can change or delete them. Keep `ALLOW_REGISTRATION=false` unless you really want anyone who can reach the server to read everything.

## Settings (`.env`)

After editing, run `docker compose up -d`.

| Setting | Default | Meaning |
|---|---|---|
| `USER_QUOTA` | 10GiB | Default limit per user |
| `ALLOW_REGISTRATION` | false | Let anyone with access create an account |
| `APP_ORIGIN` / `APP_ALLOWED_ORIGINS` | | Addresses the browser may use |
| `COOKIE_SECURE` | true | Must be false only for plain `http://` on a trusted network |
| `TRASH_RETENTION` | 720h | How long deleted files stay in the trash |
| `VERSION_RETENTION_COUNT` | 20 | Old versions kept per file |
| `SESSION_TTL` | 720h | Sign-in lifetime |
| `SHARE_DEFAULT_EXPIRY` | 168h | Share links expire after this by default |

More in `.env.example`.

## Encryption

Optional, chosen at install. It encrypts file contents on the disk, so a stolen disk or copied storage folder is unreadable without the key. It does not hide files from the server or its administrator, and file names stay readable in the database.

- The key is `secrets/encryption.key`. Copy it somewhere safe and separate. **Lost key = lost files.**
- Turn it on later: create the key (`openssl rand -hex 32 > secrets/encryption.key && chmod 600 secrets/encryption.key`), add `ENCRYPTION_KEY_FILE=/run/pc-secrets/encryption.key` to `.env`, run `docker compose up -d`, then `docker compose exec backend pcctl encrypt-existing`.
- Check everything still reads correctly: `docker compose exec backend pcctl fsck -deep`.

## Security defaults

- The database is never exposed outside Docker; the backend listens on `127.0.0.1` only.
- Passwords are hashed with Argon2id; sign-in attempts are rate limited and audited.
- State-changing requests are accepted only from the configured origins.
- Containers run unprivileged with all extra capabilities dropped.
- For anything beyond your home network use HTTPS (Caddy option) or Tailscale.

## Monitoring

The Admin page shows storage health, activity, and the audit log (sign-ins, blocked requests, admin actions). `./pc logs` shows server logs. `infrastructure/scripts/check-exposure.sh` confirms no extra ports are published.

## Known limitations

- Users cannot change their own password and administrators cannot reset it. A forgotten or leaked password means disabling the account and creating a new one (with a different email address).
- Everyone with an account can read every file (see above). There are no private folders.
- No end-to-end encryption, no two-factor sign-in, no email (so no password-reset mail).
