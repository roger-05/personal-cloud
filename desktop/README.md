# pcsync

Desktop sync client for Personal Cloud (Linux, Windows). User guide: [docs/desktop.md](../docs/desktop.md).

```bash
make dist        # from the repository root; needs a C compiler (SQLite via cgo)
make test-e2e    # runs the client against a real server (needs TEST_DATABASE_URL)
```
