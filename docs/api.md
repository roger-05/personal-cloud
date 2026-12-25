# API

Full reference: [`openapi.yaml`](openapi.yaml) (OpenAPI 3, 111 endpoints). Open it in any OpenAPI viewer, for example the Swagger editor. A test keeps it identical to the routes the server actually serves.

Base path: `/api/v1`. JSON in, JSON out.

## Sign in

Browser clients use a session cookie set by `POST /auth/login`. Because cookies are used, every request that changes data must carry an `Origin` header matching `APP_ORIGIN` or `APP_ALLOWED_ORIGINS`; browsers add it automatically, scripts must add it.

```bash
curl -c jar -H 'Origin: http://localhost:3000' -H 'Content-Type: application/json' \
  -d '{"email":"you@example.com","password":"..."}' http://localhost:3000/api/v1/auth/login

curl -b jar http://localhost:3000/api/v1/auth/me
curl -b jar -H 'Origin: http://localhost:3000' -F file=@photo.jpg http://localhost:3000/api/v1/files
```

Desktop devices use `Authorization: Bearer pcd_...` on `/sync/*` only. A device token cannot reach the web or admin API.

## Errors

```json
{"error": {"code": "registration_closed", "message": "…"}}
```

Use the HTTP status first and `code` for details. Typical statuses: 400 bad input, 401 not signed in, 403 not allowed, 404 not found, 409 name or state conflict, 413/422 limits (size, storage limit), 429 too many attempts.

## Large uploads

`POST /files` takes a whole file. For big files use the resumable upload endpoints (`/uploads`): create a session, send ranges with `PATCH /uploads/{id}?offset=N`, and resume from the offset the server reports.

## Groups

| Group | Endpoints | First |
|---|---|---|
| Health | 2 | `GET /health`, … |
| Auth | 5 | `GET /setup`, … |
| Admin | 11 | `GET /admin/users`, … |
| Folders | 5 | `GET /folders/root`, … |
| Files | 6 | `POST /files`, … |
| Previews | 2 | `GET /files/{id}/preview`, … |
| Versions | 5 | `GET /files/{id}/versions`, … |
| Search | 2 | `GET /search`, … |
| Trash | 4 | `GET /trash`, … |
| Sharing | 6 | `POST /files/{id}/shares`, … |
| Activity | 2 | `GET /activity`, … |
| Public links | 5 | `GET /public/shares/{token}`, … |
| Linked folders | 12 | `GET /links`, … |
| Desktop sync | 16 | `POST /sync/devices`, … |
| Storage | 1 | `GET /storage/usage` |
| Uploads | 6 | `POST /uploads`, … |

Health checks for monitoring: `GET /health` (alive) and `GET /health/ready` (database and storage usable).
