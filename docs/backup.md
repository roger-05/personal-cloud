# Backup and recovery

## What a backup contains

| Part | Included | Note |
|---|---|---|
| Database (accounts, names, folders, versions, shares) | yes | |
| File contents | yes | |
| Settings (`.env`) and encryption key | only in an encrypted backup | |
| Sharing-key secret (`sharing-secret.key` in the data folder) | no | Without it, users cannot re-read their sharing key after a restore and should generate a new one. Copy it yourself if you prefer. |

You need the database and the files together; either alone cannot be restored.

## Back up

```bash
./pc backup                                         # to ./backups
./pc backup --out /mnt/other-disk/pc --keep 14      # another disk, keep 14
./pc backup --passphrase-file ~/.pc-pass            # encrypted, includes .env and key
```

- Keep backups on a **different disk**, ideally another machine.
- The backend pauses for a few seconds to minutes so the copy is consistent. `--live` skips the pause (small risk of a missing file if one is uploaded and deleted during the copy).
- Without `--passphrase-file`, `.env` and the encryption key are **not** included. If you use encryption, copy `secrets/encryption.key` yourself.
- Store the passphrase separately (a password manager). Without it an encrypted backup is unreadable.

Schedule it (Linux, nightly at 03:15):

```
15 3 * * *  cd /path/to/personal-cloud && ./pc backup --passphrase-file /root/.pc-pass --out /mnt/other-disk/pc --keep 14
```

`./pc update` makes a backup automatically before updating.

## Restore

```bash
./pc restore backups/pc-backup-<date>               # or the .tar.gpg file (add --passphrase-file)
```

It checks the backup's checksums first, replaces the database and files, applies any database upgrades, and starts the server. Old data is set aside, not deleted. Then sign in, open a few files, and run:

```bash
docker compose exec backend pcctl fsck -deep
```

## New machine / disaster

1. Install Docker and get the project folder (`git clone` or release zip).
2. Put your `.env` and `secrets/` back (they are inside an encrypted backup; restore with `--restore-config`), or run `./install.sh --config-only` and answer the same questions. The database password may differ; restore sets it up.
3. `./pc restore <backup>`.

## Test your backups

Restore into a spare machine once a year. A backup you have never restored is a guess.
