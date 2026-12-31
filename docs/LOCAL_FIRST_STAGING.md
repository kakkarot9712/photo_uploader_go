# Local-First Image Processing for Immich (mergerfs)

This guide documents host setup, safe Docker volume migration, Immich API limitations, failure handling, and the 3-photo end-to-end verification procedure.

> **Do not apply host changes blindly.** The backend code ships with `LOCAL_STAGING_ENABLED=false` by default so existing deployments continue working unchanged until mergerfs is mounted and verified.

---

## 1. Filesystem & Mount Architecture

```text
/mnt/photo-staging-tmp/  In-progress uploads (HIDDEN from mergerfs; MUST be same filesystem as staging)
/mnt/photo-staging/      Completed local originals (first branch, highest priority)
/mnt/immich-r2/          Read-only rclone mount of Cloudflare R2 bucket `galleries` (fallback branch)
/mnt/immich-union/       Unified read-only mergerfs mount -> bind-mounted into Immich as /external/photos:ro
```

**Startup order:**

```text
network-online.target
    ↓
rclone-mount.service (/mnt/immich-r2)
    ↓
immich-union.service (/mnt/immich-union)
    ↓
Immich Docker container (/mnt/immich-union:/external/photos:ro)
    ↓
photo-vault.service (writes directly to /mnt/photo-staging-tmp & /mnt/photo-staging)
```

---

## 2. Validating mergerfs Configuration

Example systemd unit: [`deployments/immich-union.service`](../deployments/immich-union.service).

Check your installed version first:

```bash
mergerfs -V
```

Key mount options:

- `ro` — Immich never writes to originals on either branch.
- `allow_other` — Allows the Immich Docker container UID/GID to read the FUSE mount (ensure `user_allow_other` is enabled in `/etc/fuse.conf`).
- `category.search=ff` — First-found search policy ensures `/mnt/photo-staging` takes precedence over `/mnt/immich-r2` for both `stat`/`readdir` **and** `open`/`read`.
- `use_ino,inodecalc=path-hash` — Gives stable inode numbers derived from relative path so Immich sees consistent inodes across branch transitions (check `mergerfs -V` >= 2.28 for `inodecalc`).
- **Avoid aggressive attribute/page caching** (`cache.files=full`, long `attr_timeout`) because Immich must see newly published staged files immediately and transition cleanly to R2 after local cleanup. Default short/zero caching (`attr_timeout=1`, `entry_timeout=1`, `cache.files=off` if needed on your kernel) is safest.

Verify precedence on **actual file reads** (not just `ls`):

```bash
mkdir -p /mnt/photo-staging/_probe
echo "LOCAL_STAGING_BRANCH" > /mnt/photo-staging/_probe/test.txt
# (If a different file exists at the same relative path in /mnt/immich-r2/_probe/test.txt,
#  cat below MUST return LOCAL_STAGING_BRANCH.)
cat /mnt/immich-union/_probe/test.txt
rm -rf /mnt/photo-staging/_probe
```

Also verify `/mnt/photo-staging` and `/mnt/photo-staging-tmp` share the same filesystem device (`stat -c '%d' /mnt/photo-staging /mnt/photo-staging-tmp` must match).

---

## 3. Safe Zero-Downtime Immich Docker Volume Migration

The container-side path `/external/photos` **must remain identical** so existing Immich asset rows, albums, thumbnails, and metadata stay intact.

1. **Back up** Immich's PostgreSQL dump and `docker-compose.yml` before editing.
2. Start and verify `immich-union.service`:
   ```bash
   sudo cp deployments/immich-union.service /etc/systemd/system/
   sudo systemctl daemon-reload
   sudo systemctl enable --now immich-union.service
   mountpoint /mnt/immich-union
   ```
3. Verify the unified mount shows the **same** top-level folders and file counts as `/mnt/immich-r2`:
   ```bash
   ls -la /mnt/immich-r2
   ls -la /mnt/immich-union
   ```
4. Update **only** the host-side bind source in Immich's `docker-compose.yml`:
   ```yaml
   volumes:
     - /mnt/immich-union:/external/photos:ro,rslave
   ```
   Using `rslave` mount propagation prevents stale bind mounts inside Docker if `immich-union` or `rclone-mount` restarts later.
5. Recreate only the Immich server container (`docker compose up -d --force-recreate immich-server`). **Do not** delete volumes, drop tables, or recreate the external library.
6. Confirm inside Immich container that existing files are readable:
   ```bash
   docker exec immich_server ls -la /external/photos
   ```
7. Update `deployments/photo-vault.service` (`ReadWritePaths=/var/lib/photo-vault /mnt/photo-staging /mnt/photo-staging-tmp`) and `.env` (`LOCAL_STAGING_ENABLED=true`, `MERGERFS_MOUNT_PATH=/mnt/immich-union`).

### Handling FUSE Mount Failures & Stale Bind Mounts

- If `rclone-mount.service` restarts, restart `immich-union.service` and confirm `docker exec immich_server ls /external/photos` does not return `Transport endpoint is not connected` (`ENOTCONN`).
- The Go backend verifies `/proc/self/mountinfo` + bounded `os.Stat` + `ReadDir(1)` + non-empty sanity check on both `RCLONE_MOUNT_PATH` and `MERGERFS_MOUNT_PATH` before triggering any Immich library scan.

---

## 4. Upload Modes & Backward Compatibility

| Flow | Endpoint | Lifecycle |
|------|----------|-----------|
| **Remote-only (existing presigned R2 direct)** | `POST /api/v1/uploads/batches` (`uploadMode` omitted or `"remote"`) → browser `PUT` to R2 → `POST .../complete` | Preserved unchanged. Tagged `uploadMode: "remote"`. |
| **Local-first (new)** | `POST /api/v1/uploads/batches` (`uploadMode: "local"`) → client `PUT /api/v1/uploads/batches/{batchId}/items/{uploadId}/content` | Streams to `/mnt/photo-staging-tmp`, verifies size + magic bytes + SHA-256, atomically renames into `/mnt/photo-staging/<objectKey>`, runs background R2 upload, verification, targeted `vfs/refresh`, Immich scan, per-asset processing check, and safe local cleanup. |

When `LOCAL_STAGING_ENABLED=true`, `GET /api/v1/meta` returns `"localStagingEnabled": true` and `GET /api/v1/storage/staging` returns disk usage + lifecycle counts.

---

## 5. Immich API Limitations (Per-Asset Completion Detection)

Immich's REST API does **not** expose a guaranteed per-asset "thumbnail & preview worker job finished" boolean. To avoid premature deletion of staged files, the backend conservatively requires **all** of the following before deleting a local staged copy:

1. `POST /api/search/metadata` resolves the exact asset under `IMMICH_EXTERNAL_LIBRARY_PATH` / `<objectKey>`.
2. `GET /api/assets/{id}` confirms `isOffline: false`, `isTrashed: false`, `hasMetadata: true`, and non-empty `thumbhash`.
3. `HEAD` (or 1-byte `GET` fallback) on `/api/assets/{id}/thumbnail?size=thumbnail` returns HTTP 200.
4. `HEAD` (or 1-byte `GET` fallback) on `/api/assets/{id}/thumbnail?size=preview` returns HTTP 200.
5. `R2` `HeadObject` passes size + Content-Type + SHA-256 metadata verification (without assuming multipart ETags are MD5 and without re-downloading the file from R2).
6. Reading 1 byte directly from `/mnt/immich-r2/<objectKey>` succeeds with matching size.
7. Grace period (`STAGING_CLEANUP_GRACE_PERIOD`, default `2m`) has elapsed.

If any check is unsupported (HTTP 401/403/501), returns 404, reports offline/trashed, or hits `IMMICH_PROCESSING_TIMEOUT`, **the staged local file is retained** (`localCleanupStatus: "retained"`) and retried later—never deleted automatically.

---

## 6. End-to-End Test & Benchmark Procedure (3 New Photos)

1. Prepare 3 distinct unuploaded photos (e.g., `probe_1.jpg`, `probe_2.jpg`, `probe_3.jpg`, ~3–8 MB each).
2. **Baseline (remote-only):**
   - Upload 3 photos via existing presigned R2 direct mode (`uploadMode: "remote"`).
   - Record wall-clock time from upload completion to thumbnail/preview availability in Immich.
   - Monitor rclone transfer bytes via `curl -s http://127.0.0.1:5572/core/stats -X POST` before and after Immich finishes processing (expect ~total bytes of the 3 photos read back from R2).
3. **Local-first (`LOCAL_STAGING_ENABLED=true`):**
   - Reset `core/stats` counters or record baseline `bytes` from `http://127.0.0.1:5572/core/stats`.
   - Create a batch with `uploadMode: "local"` and `PUT` the 3 files to their `localUploadUrl` endpoints.
   - Verify files appear immediately under `/mnt/photo-staging/<objectKey>` and `/mnt/immich-union/<objectKey>`.
   - Poll `GET /api/v1/uploads/batches/{batchId}` and `GET /api/v1/storage/staging` to observe transitions:
     `STAGED_LOCALLY` → `UPLOADING_TO_R2` → `UPLOADED_TO_R2` → `R2_VERIFIED` → `CACHE_REFRESHED` → `IMMICH_SCAN_QUEUED` → `IMMICH_PROCESSING` → `LOCAL_CLEANUP_PENDING` → `COMPLETED`.
   - Confirm in Immich logs / rclone `core/stats` that Immich generated thumbnails & previews while reading locally from `/mnt/photo-staging` (minimal or zero R2 download bytes during thumbnail generation).
   - After grace period and cleanup:
     - Confirm `/mnt/photo-staging/<objectKey>` is removed.
     - Confirm `/mnt/immich-r2/<objectKey>` and `/mnt/immich-union/<objectKey>` remain readable with identical size.
     - Confirm Immich still displays all 3 assets without marking them offline or re-importing them as duplicates.
4. Compare total processing time and R2 download bytes between baseline and local-first runs.
