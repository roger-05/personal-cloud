# Personal Cloud

Self-hosted file storage you run on your own computer or home server. Your files stay on your disk. No account with anyone, no subscription, no service run by the developers.

- Web app: upload, folders, search, trash, file versions, share links, previews
- Desktop sync client for Linux and Windows
- Per-user storage limits, admin page, audit log
- Optional encryption of files on disk
- Works fully offline on your own network. Remote access is optional.

## Install

You need [Docker](https://docs.docker.com/get-docker/) (on Windows: Docker Desktop with WSL2, then use the Ubuntu terminal).

```bash
git clone https://github.com/roger-05/personal-cloud
cd personal-cloud
./install.sh
```

Answer a few questions, wait a few minutes, open the address it prints, and create the administrator account.

Daily use: `./pc start | stop | status | logs | backup | update`

## Docs

[Install](docs/install.md) · [Administrator](docs/admin.md) · [Users](docs/user.md) · [Desktop client](docs/desktop.md) · [Remote access](docs/remote-access.md) · [Backup and recovery](docs/backup.md) · [Troubleshooting](docs/troubleshooting.md) · [API](docs/api.md) · [Contributing](CONTRIBUTING.md)

## Good to know

- Files are private to their owner, administrators included. Owners can share folders with chosen users or give out a sharing key (read-only access to all their folders). Give accounts only to people you trust.
- Encryption protects files on the disk, not from the server's administrator. There is no end-to-end encryption.
- Back up regularly. See [Backup and recovery](docs/backup.md).

## License

[AGPL-3.0](LICENSE). Third-party licenses: [THIRD_PARTY_LICENSES.md](THIRD_PARTY_LICENSES.md).
