# Administrator guide

The first account is the administrator. Open **Admin** in the web app.

## Linked folders

Administrators can link files and folders that stay on the server, read-only and unencrypted. A link is private to the administrator who created it until they explicitly grant access to selected users from **Local → Access**. Recipients can view and download its contents, but cannot change the source files.

Set `LINK_PATH` in `.env` to the existing server folder the picker may browse; this does not move files. The account in `PC_UID` needs read access. Run `docker compose up -d backend`, then open **Local → Add folder or files**. Linked items appear under **Local** in the sidebar.

Hidden files, symlinks and this install folder are skipped. Linked files are served through the same preview player as Cloud. `./pc backup` does **not** include linked files.

## Users

- **Add user**: name, email, password. Works even when public sign-up is closed.
- **Disable** a user: signs them out everywhere and revokes their desktop devices. You cannot disable yourself or the last administrator.
- **Storage limit** per user, or back to the default (`USER_QUOTA`).
- **Revoke sessions / devices** if a laptop is lost.

Files are private to their owner. Administrators have the same file access as everyone else: you can create, change and delete accounts, set limits and revoke access, but you cannot open, download, change or delete another user's files. Keep `ALLOW_REGISTRATION=false` unless you want anyone who can reach the server to be able to create an account.

## Sharing

Open **Share → Admin view**. It lists who has opened what to whom (folder, owner, person, how). You can revoke any entry, grant access to all of one user's folders on their behalf, and regenerate a user's sharing key. You cannot grant yourself access to another user's files, and no screen or API shows sharing keys. Every change is recorded in the audit log (`admin.share_granted`, `admin.share_revoked`, `admin.key_regenerated`).

Sharing keys are stored encrypted with a secret kept in `sharing-secret.key` inside the data folder (or the file named by `SHARING_KEY_SECRET_FILE`). `pc backup` does not include this file. If it is lost (for example after restoring onto a new machine) keys already handed out keep working, but their owners can no longer read them and should generate a new one. Copy the file along with your backup if you want to avoid that.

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
- For anything beyond your home network use HTTPS (Caddy option), Tailscale or WireGuard (see [Remote access](remote-access.md)).

## Monitoring

The Admin page shows storage health, activity, and the audit log (sign-ins, blocked requests, admin actions). `./pc logs` shows server logs. `infrastructure/scripts/check-exposure.sh` confirms no extra ports are published.

## Known limitations / Future Updates

- Administrators can reset another user's password (see below), so an administrator could take over an account. It is audit-logged and the owner's old password stops working, but it cannot be prevented.
- Files are private by default; anyone with a sharing key can read all of that user's folders (read-only) until the key is regenerated.
- The server (and so whoever administers the machine) can still read files on disk; there is no end-to-end encryption.
- No end-to-end encryption, no two-factor sign-in, no email (temporary passwords are handed over by you) (MIGHT ADD)

## Password resets

Requests appear under **Admin > Audit log > Password requests**. Confirm who is asking, choose **Generate password**, and give it to them in person or over a trusted channel. It is shown once, lasts 15 minutes and works once. The old password keeps working until the temporary one is used. Using it signs the user out of all browsers and desktop devices.

If you are the only administrator and forgot your own password, run this on the server, then sign in with the printed password:

```bash
./pc temp-password you@example.com
```

It works for any account, needs no sign-in, and is audit-logged. Anyone who can run commands on the server can use it.
