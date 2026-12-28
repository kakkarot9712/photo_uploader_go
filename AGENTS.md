# AGENTS.md — Photo Vault Go Backend

Concise guidance for AI coding agents working in this repository.

## Project Purpose

**Photo Vault** is a lightweight, single-admin Go backend running on a Raspberry Pi alongside Immich and Jellyfin.

- **Primary storage:** Cloudflare R2 (private bucket, S3-compatible API via AWS SDK Go v2).
- **Direct browser uploads:** Photo bytes never transit the Go backend; browsers upload directly via short-lived presigned PUT URLs.
- **Gallery sync:** Immich reads R2 via a read-only `rclone` mount. This backend invalidates rclone's VFS cache via the private loopback RC API and triggers external library scans via Immich's REST API (`POST /api/libraries/{id}/scan`).
- **Local persistence:** Pure-Go SQLite (`modernc.org/sqlite`) for sessions, upload batches/items, and gallery sync state only. Zero external brokers/databases.

## Hard Rules & Security Invariants

1. **Pure Go & low footprint:** Keep `CGO_ENABLED=0` and `GOOS=linux GOARCH=arm64` compilation working. Do not add Redis, Postgres, Kafka, Node.js, or AI/ML dependencies.
2. **Prefix isolation:** Every R2 operation MUST pass through `storage.ValidateKey(prefix, key)`. Never expose arbitrary bucket or prefix access.
3. **Never leak secrets:** Never log credentials, `SESSION_SECRET`, `IMMICH_API_KEY`, `ADMIN_PASSWORD_HASH`, session cookies, CSRF tokens, or presigned URLs (including query strings).
4. **Preserve originals:** Do not resize, compress, re-encode, or strip EXIF metadata.
5. **Never touch Immich internals:** Never write into Immich managed storage, modify Immich's PostgreSQL DB, or upload originals through Immich's upload API.
6. **Verify uploads server-side:** Never trust client-reported completion. Always verify with `HeadObject`, exact declared size, `Content-Type`, and ranged magic-byte signature reads (`bytes=0-63`).
7. **Do not auto-delete real photos from DB state alone:** Only delete invalid objects immediately after failed upload verification or when explicitly requested via `DELETE /api/v1/photos/{photoId}`.
8. **Gallery failures are non-fatal:** A verified R2 upload must never be reported as failed merely because rclone or Immich is temporarily unavailable.
9. **No P3 scope creep:** Do not implement Telegram bot integration, multi-user accounts, registration, or OAuth unless explicitly requested.

## Important Implementation Details

- **Cloudflare R2 + AWS SDK Go v2:** `internal/storage/r2.go` explicitly sets `RequestChecksumCalculationWhenRequired` and `ResponseChecksumValidationWhenRequired` so the SDK does not inject CRC32 headers that break browser presigned PUT uploads.
- **Browser headers:** `flattenSignedHeaders` strips `Host` because browsers forbid setting `Host` in `fetch()`.
- **SQLite:** Configured with `SetMaxOpenConns(1)`, WAL mode, foreign keys, and `busy_timeout(5000)`.
- **CSRF:** State-changing authenticated endpoints (`POST`, `PUT`, `PATCH`, `DELETE`) require `X-CSRF-Token` matching the server-side session token.
- **Health checks:** `/healthz` makes zero external calls; `/readyz` caches R2 connectivity checks for 2 minutes.

## Standard Commands

```bash
go fmt ./...
go vet ./...
go test ./...
go test -race ./...
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -ldflags="-s -w" -o bin/photo-vault-linux-arm64 ./cmd/server
```

See `.agents/skills/photo-vault-dev/SKILL.md` for full verification and deployment workflows.
