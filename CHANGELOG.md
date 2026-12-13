# Changelog

## 1.1.0

- Change your own password in Settings. Other browsers are signed out; desktop devices stay connected.
- Settings page: name, password, storage, theme, your desktop devices (sign out a lost one), and server details for administrators.
- Audio and video preview in the browser, including on share links, with seeking.
- PDFs now work on mobile devices (bundled pdf.js viewer; desktop keeps the browser's own viewer).
- WireGuard option in the installer, and a new remote access guide for Tailscale and WireGuard.

## 1.0.0

First public release.

- Web app: files, folders, search, trash, versions, previews, share links, resumable uploads.
- Desktop sync client for Linux (x86-64, ARM64) and Windows (x86-64).
- Per-user storage limits, admin page, audit log, optional encryption of files on disk.
- One-command install with a setup wizard (`./install.sh`), `./pc` helper, automatic database setup and upgrades, backup and restore.
- First-run administrator setup in the browser; administrators can add users. Public sign-up is closed by default.
- Dependency license audit, security and upgrade tests, CI and release workflows.
- License: AGPL-3.0.
