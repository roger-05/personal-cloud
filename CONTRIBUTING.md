# Contributing

Bug reports, fixes and docs improvements are welcome.

## Before you start

- Small fixes: open a pull request directly.
- New features or big changes: open an issue first so we can agree on the approach.
- Security problems: do not open an issue. See [SECURITY.md](SECURITY.md).

## Project layout

```
backend/    Go server (API, storage, migrations)
frontend/   Next.js web app
desktop/    Go sync client (pcsync)
docs/       User and admin documentation, openapi.yaml
tests/      Installer, license and API-spec checks
infrastructure/  Backup, restore and exposure scripts, Caddyfile
```

## Run the tests

You need Go, Node 22, a C compiler, and a PostgreSQL the tests may create schemas in.

```bash
export TEST_DATABASE_URL='postgres://postgres:test@127.0.0.1:5432/postgres?sslmode=disable'
make test               # backend, desktop, frontend
make test-integration   # backend against PostgreSQL, with the race detector
make test-e2e           # desktop client against a real server
make test-install       # installer checks (no Docker needed)
make licenses           # dependency license audit
python3 tests/api-spec-check.py
```

## Pull requests

- One change per pull request, with tests for behaviour you change.
- Run `gofmt`, `make test` and `npm run typecheck` first. CI runs them too.
- Changing an API route: update `docs/openapi.yaml` (CI compares it with the server).
- Changing the database: add a new numbered file in `backend/internal/database/migrations/`. Never edit an existing one; people already ran it. Add an upgrade test case.
- New dependency: it must use a license compatible with AGPL-3.0 (MIT, BSD, Apache-2.0, ISC, MPL-2.0). `make licenses` checks.
- Keep code short and comments rare: explain why, not what.
- Do not add anything that requires a paid service, an external cloud, or a server run by the developers. Remote access must stay optional.

## License

By contributing you agree that your contribution is licensed under AGPL-3.0, like the rest of the project.
