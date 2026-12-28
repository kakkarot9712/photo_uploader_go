# Photo Vault — Go Backend

Lightweight, single-admin Go backend for self-hosted direct-to-Cloudflare-R2 photo uploads, storage management, and Immich external library synchronization on a Raspberry Pi.

## Architecture

```text
Browser Upload Website
        |
        | Auth / Presigned URL / Completion
        v
    Go Backend (net/http + pure-Go SQLite)
        |
        | S3 API (presign, HeadObject, ranged GET, list, delete)
        v
   Cloudflare R2 (private bucket) <------ Direct browser PUT upload
        |
        | Read-only rclone mount (invalidated via loopback RC API)
        v
      Immich (external library scan via REST API)
```

- Original photo bytes never pass through the Raspberry Pi during browser uploads.
- Originals are preserved untouched (no resizing, compression, re-encoding, or EXIF stripping).
- No Redis, PostgreSQL, message broker, Node.js runtime, or CGO required.

## Project Structure

```text
.
├── cmd/server/main.go             # Entrypoint, CLI `hash-password`, graceful shutdown
├── internal/
│   ├── config/                    # Env & .env loading, strict validation, secret redaction
│   ├── store/                     # Pure-Go SQLite (modernc.org/sqlite) persistence
│   ├── auth/                      # Argon2id/bcrypt auth, SQLite sessions, CSRF, rate limiter
│   ├── storage/                   # Prefix isolation, sanitization, magic bytes, R2 SDK v2
│   ├── gallery/                   # rclone RC client, Immich API client, debounced sync worker
│   ├── upload/                    # Batch lifecycle, quota reservation, verification, usage cache
│   ├── middleware/                # Recovery, logging, security headers, body limit, auth/CSRF
│   ├── handler/                   # Versioned JSON REST handlers & cached health probes
│   └── server/                    # http.ServeMux routing & embedded static assets
├── web/                           # embed.FS placeholder for future vanilla HTML/CSS/JS UI
├── deployments/
│   └── photo-vault.service        # Hardened systemd unit (Raspberry Pi resource limits)
├── .agents/skills/photo-vault-dev/SKILL.md
├── AGENTS.md
├── .env.example
├── Dockerfile                     # Multi-stage static ARM64 build
└── Makefile
```

## Configuration

Copy `.env.example` to `.env` (or pass environment variables directly in systemd/Docker):

```bash
cp .env.example .env
```

Generate a session secret and administrator password hash:

```bash
# Session secret (at least 32 characters)
openssl rand -base64 32

# Admin password hash (Argon2id tuned for Raspberry Pi: 32 MiB, 2 iterations, 1 thread)
go run ./cmd/server hash-password
```

Both **Argon2id** (`$argon2id$...`) and **bcrypt** (`$2a$`/`$2b$`/`$2y$`) hashes are accepted in `ADMIN_PASSWORD_HASH`.

> **Local HTTP development:** Set `COOKIE_SECURE=false` in `.env` when accessing the API over plain `http://localhost:8080`. Keep `COOKIE_SECURE=true` behind HTTPS in production.

### Optional variables

| Variable | Default | Notes |
| --- | --- | --- |
| `R2_REGION` | `auto` | Required by AWS SDK v2; Cloudflare R2 uses `auto`. |
| `R2_PREFIX` | `galleries/personal/` | All R2 operations are strictly bounded to this prefix. |
| `RCLONE_MOUNT_PATH` | *(empty)* | Optional local path of the read-only rclone mount to confirm object visibility/absence on disk before triggering Immich scans. |
| `ALLOWED_MIME_TYPES` | 8 image formats | Comma-separated allow-list (`jpeg,png,webp,heic,heif,gif,avif,tiff`). |
| `STORAGE_USAGE_CACHE_TTL` | `5m` | Caches R2 `ListObjectsV2` totals to minimize API usage. |
| `TRUST_PROXY_HEADERS` | `false` | Set `true` only behind a trusted reverse proxy so login rate limiting uses `X-Forwarded-For` / `X-Real-IP`. |

## Cloudflare R2 CORS Policy

Direct browser `PUT` uploads require a CORS policy on the private R2 bucket. Cloudflare R2 does **not** allow wildcard `"*"` in `AllowedHeaders`, so explicitly list `content-type` (and any other signed headers):

```json
[
  {
    "AllowedOrigins": ["https://photos.example.com"],
    "AllowedMethods": ["PUT", "GET", "HEAD"],
    "AllowedHeaders": ["content-type"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3600
  }
]
```

Add `http://localhost:8080` to `AllowedOrigins` only during local development.

## REST API

All authenticated state-changing requests (`POST`, `PUT`, `PATCH`, `DELETE`) require the `X-CSRF-Token` header returned by login and session endpoints.

### Health

- `GET /healthz` — Liveness probe (no external calls).
- `GET /readyz` — Readiness probe (checks SQLite; caches R2 connectivity for 2 minutes).

### Authentication

- `POST /api/v1/auth/login` — Body: `{"username":"admin","password":"..."}`. Sets `pv_session` HttpOnly cookie and returns `{"authenticated":true,"username":"admin","csrfToken":"...","expiresAt":"..."}`. Rate-limited to 5 failures / 15m per IP.
- `GET /api/v1/auth/session` — Returns active session metadata and CSRF token.
- `POST /api/v1/auth/logout` — Requires session + `X-CSRF-Token`. Revokes session immediately and clears cookie.

### Upload Management

- `POST /api/v1/uploads/batches` — Validate filenames, MIME types, sizes, batch size, and storage quota (including active pending reservations). Returns presigned PUT URLs and required browser headers (excluding `Host`).
- `GET /api/v1/uploads/batches/{batchId}` — Fetch batch and per-item status.
- `POST /api/v1/uploads/batches/{batchId}/complete` — Optional body `{"uploadIds":[...]}` (empty body verifies all items). Idempotently verifies objects via `HeadObject`, exact declared size, `Content-Type`, and ranged magic-byte signature check (`bytes=0-63`). Invalid uploads are deleted from R2 and marked `failed`. Schedules a debounced gallery refresh on newly verified uploads.
- `DELETE /api/v1/uploads/batches/{batchId}` — Cancels pending/unverified items and removes their objects from R2. Already-completed photos are preserved and must be deleted via `/api/v1/photos/{photoId}`.

### Photo Management

- `GET /api/v1/photos?limit=50&cursor=<token>` — Paginated listing under `R2_PREFIX`. Photos uploaded manually via `rclone` are automatically discoverable.
- `GET /api/v1/photos/{photoId}` — Metadata for a single photo.
- `GET /api/v1/photos/{photoId}/download` — Short-lived presigned GET URL with `attachment` disposition.
- `DELETE /api/v1/photos/{photoId}` — Deletes object under `R2_PREFIX`, invalidates usage cache, and schedules gallery refresh.

### Storage & Gallery

- `GET /api/v1/storage/usage` (optional `?refresh=true`) — Returns `totalBytes`, `objectCount`, `quotaBytes`, `remainingBytes`, `reservedBytes`, `cachedAt`.
- `POST /api/v1/gallery/scan` — Queues an immediate rclone cache refresh + Immich library scan (`202 Accepted`).
- `GET /api/v1/gallery/status` — Returns pending state, last requested/completed timestamps, error message, retry count, and next retry timestamp.

## Build & Deployment

### Native Linux ARM64 (Recommended)

```bash
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 \
  go build -trimpath -ldflags="-s -w" \
  -o bin/photo-vault-linux-arm64 ./cmd/server
```

Deploy with systemd:

```bash
sudo useradd --system --no-create-home --shell /usr/sbin/nologin photovault
sudo mkdir -p /opt/photo-vault /etc/photo-vault /var/lib/photo-vault
sudo cp bin/photo-vault-linux-arm64 /opt/photo-vault/photo-vault
sudo chmod 755 /opt/photo-vault/photo-vault
sudo chown -R photovault:photovault /var/lib/photo-vault
sudo cp deployments/photo-vault.service /etc/systemd/system/photo-vault.service
# Create /etc/photo-vault/photo-vault.env with DATA_DIR=/var/lib/photo-vault and COOKIE_SECURE=true
sudo chmod 600 /etc/photo-vault/photo-vault.env
sudo systemctl daemon-reload
sudo systemctl enable --now photo-vault
```

### Docker (ARM64)

```bash
docker buildx build --platform linux/arm64 -t photo-vault:latest .
```

### Verification

```bash
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
```

## API & Security Notes / Known Limitations

1. **Presigned PUT enforcement:** Cloudflare R2 S3 presigned PUT URLs do not strictly enforce exact `Content-Length` bounds or file magic bytes during the upload itself. This backend compensates with quota reservations, server-side `HeadObject` + ranged signature verification (`bytes=0-63`), and immediate deletion of invalid uploads on completion. Truly abandoned uploads that sit in R2 without `/complete` being called are not automatically deleted solely from DB records to prevent accidental data loss; they can be pruned manually or with an R2 lifecycle rule if desired.
2. **Immich overlap detection:** `POST /api/libraries/{id}/scan` is the stable official endpoint (`x-api-key` auth, requires `library.update`). For preventing overlapping scans, the client performs a best-effort check against `GET /api/jobs`, which is marked legacy/deprecated in newer Immich API docs. If your Immich version returns `403`/`404`/`405` or a changed schema, the worker gracefully proceeds to call `POST /api/libraries/{id}/scan`.
3. **rclone VFS cache invalidation:** When `RCLONE_MOUNT_PATH` is not configured, the backend confirms availability via `/rc/noop` and `/mount/listmounts` (when supported) and runs `/vfs/forget` + `/vfs/refresh`, skipping direct filesystem `stat()` checks.
4. **Future frontend:** `web/index.html` is a minimal embedded placeholder prepared for a future vanilla HTML/CSS/JS UI using Go `embed.FS`.
5. **Out of scope:** Telegram bot integration (P3) is intentionally not implemented.
