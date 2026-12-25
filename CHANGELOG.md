# Changelog

## 1.3.0

- Local File access


## 1.2.1

- Forgot password: users send a request, an administrator generates a single-use temporary password (15 minutes), and the user sets a new one.

## 1.2.0

- **Files are now private by default.** Nobody can open another user's files, administrators included. Existing files stay with their owners; anything you relied on seeing from other accounts must now be shared with you.
- New **Share** page: share chosen folders with chosen users (read-only, includes subfolders), see what others shared with you, and revoke at any time.
- **Sharing keys**: a system-generated key that opens all of its owner's folders, read-only, for whoever enters it. Generating a new key ends the old one immediately.
- Administrators can see who shared with whom, revoke or grant access on a user's behalf, and regenerate a user's key. They never see keys or files. All of it is audit-logged, and the activity feed hides other users' file names.
- Removed the "browse everyone's files" view and administrators' ability to change other users' files.
- New optional setting `SHARING_KEY_SECRET_FILE`; by default a secret is created in the data folder on first start (not part of `pc backup`; see the backup guide).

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
