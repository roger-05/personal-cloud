# Desktop client (`pcsync`)

Keeps a folder on your computer in sync with your account, in both directions. Linux (x86-64, ARM64) and Windows (x86-64).

## Get it

Download `pcsync-linux-amd64`, `pcsync-linux-arm64` or `pcsync-windows-amd64.exe` from the Releases page. Check it with `SHA256SUMS`. Linux: `chmod +x pcsync-linux-amd64`. The Linux builds need a reasonably recent distribution (glibc 2.35+, e.g. Ubuntu 22.04 or newer).

Build from source: `make dist` (needs Go and a C compiler; see the Makefile).

## Use

```bash
pcsync login --server http://192.168.1.20:3000 --folder ~/PersonalCloud --email you@example.com
pcsync run          # keep it running
pcsync status       # from another terminal
```

`login` asks for your password once, registers this computer as a device, and stores only a device token. Use the same address you use in the browser. Over plain `http://` outside localhost add `--allow-insecure`; for a private HTTPS certificate add `--ca-cert FILE`.

| Command | Does |
|---|---|
| `pcsync run` | Sync until stopped |
| `pcsync status [--watch]` | Progress and errors |
| `pcsync pause` / `resume` / `stop` | Control a running client |
| `pcsync sync [--deep]` | Sync now (`--deep` re-reads every file) |
| `pcsync conflicts` | List conflicts |
| `pcsync resolve ID keep-local\|keep-remote\|keep-both` | Settle one |
| `pcsync config` | Show settings |
| `pcsync logout [--purge]` | Sign this device out |

If you edit the same file on two devices, both versions are kept and listed as a conflict until you resolve it.

## Settings

`config.json` lives in `$PCSYNC_HOME`, or `~/.config/personal-cloud-sync` (Windows: `%AppData%\personal-cloud-sync`). Extra fields:

- `ignore`: list of file-name patterns not to sync
- `no_watch`: true to poll instead of watching the folder (for network drives)

The password is never stored. For scripts use `--password-stdin` or `PCSYNC_PASSWORD`.

## Run at startup

- Linux: a systemd user service with `ExecStart=/path/to/pcsync run`, then `systemctl --user enable --now`.
- Windows: Task Scheduler, "At log on", running `pcsync.exe run`.

## Limits

Not synced: symlinks, permissions, original modification times. File names Windows cannot hold (`:` `?` reserved names) are reported as errors. `A.txt` and `a.txt` in one folder count as the same name. The Windows build is cross-compiled and was not run on Windows during testing.
