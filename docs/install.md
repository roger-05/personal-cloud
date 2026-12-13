# Install

## Requirements

- Docker with Compose v2 (Linux, macOS, or Windows with Docker Desktop + WSL2)
- About 2 GB of free memory, plus disk space for your files
- Windows: install WSL2 (`wsl --install` in PowerShell) and run everything below in the Ubuntu terminal

## Install

```bash
git clone https://github.com/roger-05/personal-cloud
cd personal-cloud
./install.sh
```

No git? Download the source from the Releases page, unzip it, and run `./install.sh` inside.

The first run builds the app and takes a few minutes. Startup waits up to three minutes for services to become healthy; if it fails, run `./pc logs` to see why. When it finishes, open the printed address and create the administrator account.

## Questions the installer asks

| Question | Default | Notes |
|---|---|---|
| Folder for your files | `./data/storage` | Put it on the disk with the most space |
| Storage limit per user | 10GiB | Changeable per user later |
| Who can reach it | Only this computer | See below |
| Anyone can create an account | No | You add people from the Admin page |
| Encrypt files on disk | No | Back up `secrets/encryption.key`; without it files are unreadable |

Answers are saved in `.env`. Every option is listed in `.env.example`.
To use different host ports, set `PC_FRONTEND_PORT` and/or `PC_BACKEND_PORT` before running the installer (defaults: 3000 and 8080).

## Who can reach it

1. **Only this computer**: `http://localhost:3000`.
2. **Devices on my home network**: binds to this computer's network address. Plain HTTP, so use only on a network you trust. Give the computer a fixed address in your router.
3. **Tailscale**: install [Tailscale](https://tailscale.com) on the server and your devices; the installer uses the server's Tailscale address. Free, nothing is exposed to the internet. To also use a name such as `http://myserver.tailnet.ts.net:3000`, add it to `APP_ALLOWED_ORIGINS` in `.env`.
4. **WireGuard**: no account needed, but you set up the tunnel first and forward one UDP port on your router. The installer uses the server's WireGuard address.
5. **HTTPS with a domain**: needs a domain pointing at this machine and ports 80/443 open. Caddy gets the certificate. Enter an email for Let's Encrypt, or `internal` for a private certificate.

`APP_ORIGIN` must be exactly what you type in the browser. If you reach the server another way, add that address to `APP_ALLOWED_ORIGINS`, then run `docker compose up -d`.

Step-by-step setup for options 3 and 4 is in [Remote access](remote-access.md).

## Everyday commands

```
./pc start      ./pc stop       ./pc status     ./pc logs
./pc url        ./pc backup     ./pc restore BACKUP     ./pc update
```

Containers restart on their own after a reboot or crash. The database and files are kept in Docker volume `pgdata` and your storage folder, so stopping or rebuilding never deletes them.

## Update

Get the new version (`git pull`, or unzip a new release over the folder), then:

```bash
./pc update
```

This backs up first, rebuilds, and applies database changes automatically. If the backup fails nothing is changed. To go back, restore the backup: `./pc restore backups/<newest>`.

## Uninstall

`./pc stop` keeps your data. To delete everything: `docker compose down -v`, then delete the project folder and your storage folder.
