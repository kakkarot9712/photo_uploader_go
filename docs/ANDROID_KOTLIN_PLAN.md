# Photo Vault — Native Android (Kotlin + Jetpack Compose) Plan

This document plans a **new, standalone native Android client** built with **Kotlin + Jetpack Compose** that talks directly to the existing Go backend and Cloudflare R2.

> **Constraint:** The existing `frontend/` app (web/PWA + Capacitor Android) remains **completely untouched and functional**. All new native Android code lives in a separate top-level directory (`android-native/`).

---

## 1. Goals & Why Switch to Native Kotlin

| Area | Current Capacitor App | Native Kotlin + Jetpack Compose |
| --- | --- | --- |
| Gallery scrolling | WebView + JS↔Java bridge + manual thumb cache | Native `LazyVerticalGrid` + **Coil 3** memory/disk cache + `MediaStore` paging at 120Hz |
| Original uploads | Copies `content://` → cache file → WebView `fetch()` → `XMLHttpRequest` | Streams `content://` straight to R2 via **OkHttp** `RequestBody` (zero temp copy, zero OOM risk) |
| Background uploads | Stops/throttles when app is backgrounded or killed | **WorkManager** + foreground service notification; survives screen lock & process death |
| CORS | Requires `https://localhost` in both backend and R2 CORS policies | Native HTTP client — **zero CORS preflights** on backend or R2 |
| EXIF & GPS preservation | Requires manual cache copy with `setRequireOriginal` | Direct `MediaStore.setRequireOriginal(uri)` input stream into OkHttp |
| Auth storage | Capacitor plugin wrapper | **Android Keystore** + encrypted DataStore |

### Non-Goals
- Do **not** modify `frontend/`, `frontend/android/`, or break the embedded web UI served by the Go backend.
- Do **not** add Redis, Postgres, Firebase, Analytics, or ML dependencies.
- Do **not** resize, compress, re-encode, or strip EXIF metadata from photos.
- Do **not** bypass the Go backend or touch Immich internals/PostgreSQL/upload API.

---

## 2. Local Environment Baseline

Confirmed installed on this machine:
- **JDK:** OpenJDK 21 (`/usr/lib/jvm/java-21-openjdk-amd64`)
- **Android SDK:** `ANDROID_HOME=/home/vikalp/Android/Sdk`
  - Platforms installed: `android-35`, `android-37.0`
  - Build-tools installed: `34.0.0`, `35.0.0`, `36.0.0`
  - `cmdline-tools`, `platform-tools`, `ndk`, `cmake` available

### Recommended Gradle Config
- `minSdk = 26` (Android 8.0)
- `compileSdk = 36` / `targetSdk = 36` (or `35` if matching installed `android-35` platform)
- **AGP + Kotlin + Compose BOM** (latest stable Kotlin 2.x with Compose compiler plugin)
- Build cleanly from CLI with `JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew assembleDebug` (no Android Studio required, though compatible with Android Studio).

---

## 3. Repository Layout

```text
photo_uploader_go/
├── cmd/server/                  # Existing Go backend (unchanged)
├── internal/                    # Existing Go packages (unchanged)
├── frontend/                    # Existing Web/PWA + Capacitor app (UNTOUCHED)
├── docs/
│   ├── DEPLOYMENT_TAILSCALE.md
│   └── ANDROID_KOTLIN_PLAN.md   # This plan
└── android-native/              # NEW standalone Kotlin + Jetpack Compose project
    ├── build.gradle.kts
    ├── settings.gradle.kts
    ├── gradle.properties
    ├── gradle/libs.versions.toml
    └── app/
        ├── build.gradle.kts
        └── src/main/
            ├── AndroidManifest.xml
            ├── res/
            └── java/dev/photovault/app/
                ├── PhotoVaultApp.kt              # Application + Coil ImageLoader + NotificationChannel
                ├── MainActivity.kt               # Single-activity Compose host (Edge-to-Edge)
                ├── core/
                │   ├── model/                    # API DTOs & domain models
                │   ├── network/                  # OkHttp, Retrofit/Ktor, auth/CSRF interceptors
                │   ├── storage/                  # Encrypted session & preferences (DataStore + Keystore)
                │   └── db/                       # Room database for persistent upload queue
                ├── data/
                │   ├── AuthRepository.kt
                │   ├── MetaRepository.kt
                │   ├── PhotosRepository.kt
                │   ├── StorageRepository.kt
                │   ├── GallerySyncRepository.kt
                │   └── UploadRepository.kt
                ├── media/
                │   ├── MediaPermissions.kt       # API 26–36+ runtime permissions (incl. limited access)
                │   ├── DeviceMediaRepository.kt  # MediaStore albums & paged photo queries
                │   └── OriginalStreamBody.kt     # OkHttp streaming RequestBody + byte progress
                ├── work/
                │   ├── UploadWorker.kt           # WorkManager CoroutineWorker + foreground notification
                │   └── UploadScheduler.kt        # Enqueue, cancel, retry, observe progress
                └── ui/
                    ├── theme/                    # Material 3 light/dark theme (matches slate/sky palette)
                    ├── navigation/               # Navigation Compose routes + bottom bar
                    ├── components/               # Reusable cards, status badges, folder picker sheet, dialogs
                    ├── login/                    # Login + server URL config
                    ├── dashboard/                # Quota usage, gallery sync status, scan trigger
                    ├── gallerypicker/            # Custom high-FPS in-app MediaStore picker + lightbox
                    ├── upload/                   # Destination browser, per-photo album assignment, queue view
                    ├── photos/                   # Remote R2 browser, folder breadcrumbs, search, download, delete
                    └── settings/                 # Backend URL, Immich URL, concurrency, theme, sign out
```

---

## 4. Tech Stack

| Layer | Library | Reason |
| --- | --- | --- |
| UI | **Jetpack Compose + Material 3** | Declarative UI, edge-to-edge support, smooth animations |
| Navigation | **Navigation Compose** | Type-safe single-activity routes + native Back handling |
| Concurrency | **Kotlin Coroutines + Flow / StateFlow** | Structured async & reactive UI state |
| Image loading | **Coil 3 (`coil-compose`)** | Fast native thumbnail decoding from `content://` with automatic memory + disk caching & request cancellation |
| HTTP | **OkHttp 4** + **kotlinx.serialization** | Lightweight, zero-reflection JSON, direct streaming `PUT` to R2 with exact byte progress, safe logging interceptor |
| Local queue DB | **Room** (KSP) | Persistent upload queue across app restarts / process death |
| Background work | **WorkManager** | Reliable uploads with network constraint, retries, foreground notification |
| Secure prefs | **Jetpack DataStore + Android Keystore (AES-GCM)** | Encrypted `sessionToken` and `csrfToken` without deprecated `EncryptedSharedPreferences` |
| DI | **Manual AppContainer** (or Hilt) | Simple manual `AppContainer` keeps build fast and footprint minimal for a single-module app |
| Testing | **JUnit 4/5, kotlinx-coroutines-test, MockWebServer** | Unit tests for API client, auth/CSRF headers, folder normalization, and upload state machine |

---

## 5. Backend API Contract (Existing Go Server)

No Go backend changes are required. The app consumes the exact routes in [server.go](file:///home/vikalp/workspaces/personal/photo_uploader_go/internal/server/server.go):

| Method | Path | Auth | Notes |
| --- | --- | --- | --- |
| `GET` | `/healthz` | None | Liveness probe |
| `GET` | `/readyz` | None | R2 readiness probe |
| `POST` | `/api/v1/auth/login` | None | Returns `{ authenticated, username, csrfToken, expiresAt, sessionToken }` |
| `GET` | `/api/v1/auth/session` | Bearer | Validates active session & returns fresh `csrfToken` |
| `POST` | `/api/v1/auth/logout` | Bearer + CSRF | Invalidates session server-side |
| `GET` | `/api/v1/meta` | Bearer | `version`, `immichPublicUrl`, `maxUploadSizeBytes`, `maxBatchSize`, `maxStorageBytes`, `allowedMimeTypes`, `presignedUrlTtlSeconds` |
| `POST` | `/api/v1/uploads/batches` | Bearer + CSRF | Accepts `{ files: [{ filename, contentType, size, folder? }] }` (**per-file `folder`**) |
| `GET` | `/api/v1/uploads/batches/{batchId}` | Bearer | Inspect batch & item verification statuses |
| `POST` | `/api/v1/uploads/batches/{batchId}/complete` | Bearer + CSRF | Server-side verification (`HeadObject` + MIME + magic bytes) + triggers rclone/Immich scan & **R2 folder → Immich album sync** |
| `POST` | `/api/v1/uploads/batches/{batchId}/refresh` | Bearer + CSRF | Refreshes expired presigned PUT URLs |
| `DELETE` | `/api/v1/uploads/batches/{batchId}` | Bearer + CSRF | Deletes/cancels pending batch |
| `GET` | `/api/v1/photos` | Bearer | Query params: `limit`, `cursor`, `folder`, `delimiter=true`, `q` |
| `GET` | `/api/v1/photos/{photoId}` | Bearer | Single photo metadata |
| `GET` | `/api/v1/photos/{photoId}/download` | Bearer | Short-lived presigned GET URL |
| `DELETE` | `/api/v1/photos/{photoId}` | Bearer + CSRF | Explicit photo deletion + schedules Immich scan |
| `GET` | `/api/v1/storage/usage` | Bearer | Optional `?refresh=true` |
| `GET` | `/api/v1/gallery/status` | Bearer | Sync worker state, last error, next attempt |
| `POST` | `/api/v1/gallery/scan` | Bearer + CSRF | Manual immediate gallery sync trigger |

### Required Headers
- `Authorization: Bearer <sessionToken>` on all authenticated endpoints.
- `X-CSRF-Token: <csrfToken>` on all state-changing authenticated endpoints (`POST`, `PUT`, `PATCH`, `DELETE`).
- Never send `Authorization` or `X-CSRF-Token` to Cloudflare R2 presigned URLs — send **only** the signed headers returned by the backend (excluding `Host` and `Content-Length`, which OkHttp manages).

---

## 6. Key Feature Designs

### 6.1 High-Performance Native Gallery Picker
- **Permissions (`MediaPermissions.kt`):**
  - API 34+: `READ_MEDIA_IMAGES`, `READ_MEDIA_VISUAL_USER_SELECTED` (handle `limited` state with a "Manage access" button), `ACCESS_MEDIA_LOCATION`.
  - API 33: `READ_MEDIA_IMAGES`, `ACCESS_MEDIA_LOCATION`.
  - API 26–32: `READ_EXTERNAL_STORAGE`, `ACCESS_MEDIA_LOCATION` (on API 29+).
- **Queries (`DeviceMediaRepository.kt`):**
  - Query `MediaStore.Images.Media.EXTERNAL_CONTENT_URI` on `Dispatchers.IO`.
  - Load albums (`BUCKET_ID`, `BUCKET_DISPLAY_NAME`, count) and paged photos sorted newest-first (`QUERY_ARG_LIMIT`/`OFFSET` on API 30+, cursor positioning on API 26–29).
- **Rendering:**
  - `LazyVerticalGrid(GridCells.Fixed(3))` with stable `key = { it.id }`.
  - **Coil 3** loads `content://` URIs directly with automatic `inSampleSize` decoding, cancellation when scrolled off-screen, memory LRU cache, and disk cache.
  - Numbered multi-select badges (state stored in a `SnapshotStateMap` / immutable `Set` with per-item derived props so selecting 1 tile only recomposes that tile).
  - Full-screen preview lightbox with pinch-to-zoom (`HorizontalPager` to swipe between photos) and Select/Deselect toggle.

### 6.2 Destination Folder & Per-Photo Album / R2 Prefix Mapping
- Reuses existing `GET /api/v1/photos?delimiter=true&folder=<rel>` endpoint.
- Interactive **default destination folder browser** (breadcrumbs, nested subfolders, refresh, inline **+ New folder** creator).
- **Per-photo album/prefix override** on every queued item (in both List and Gallery views):
  - Tapping a photo's album chip opens a Material 3 `ModalBottomSheet` with text input, validation (`normalizeFolderPrefix`), quick-pick chips (existing R2 folders, newly created folders, folders used on other queued photos), and **Use default** reset.
  - Changing the default destination updates only queued photos **without** a custom override.
  - Because `POST /api/v1/uploads/batches` accepts `folder` per file and the Go backend mirrors custom prefixes into Immich albums, a single upload batch can route photos to multiple albums automatically.

### 6.3 Streaming Upload Engine + Background WorkManager
- **Queue Persistence (`Room`):** `upload_queue` table storing `id`, `contentUri`, `filename`, `mimeType`, `size`, `folder`, `hasCustomFolder`, `state` (`QUEUED`, `PREPARING`, `UPLOADING`, `VERIFYING`, `COMPLETED`, `FAILED`, `CANCELLED`), `bytesUploaded`, `batchId`, `uploadId`, `presignedUrl` (never logged!), `presignedHeadersJson`, `expiresAt`, `error`, `createdAt`, `updatedAt`.
- **Direct Streaming (`OriginalStreamBody.kt`):**
  - Opens `ContentResolver.openInputStream(MediaStore.setRequireOriginal(uri))` on API 29+ (falling back to plain `uri` if `ACCESS_MEDIA_LOCATION` isn't granted).
  - Streams bytes directly to OkHttp in 32 KB chunks with throttled progress callbacks (every ~150 ms) — **zero temp file copy, zero re-encoding, exact original size & EXIF preserved**.
- **WorkManager (`UploadWorker.kt`):**
  - Chunks queued items by `meta.maxBatchSize`.
  - Runs bounded concurrent uploads (`1..8`, configurable in Settings, default `4`).
  - Automatically refreshes expired presigned URLs via `/refresh` on HTTP `403` expiry.
  - Calls `/complete` per batch chunk to verify uploads server-side and trigger Immich scan + album sync.
  - Shows foreground notification (`Uploading 4/12 photos • 45%`) with **Cancel** action; completes cleanly even if the user locks the phone or leaves the app.

### 6.4 Photos Browser, Dashboard & Settings
- **Dashboard:** Storage usage progress bar, object count, quota remaining, reserved pending bytes, gallery sync status card, **Trigger scan** button, quick actions (Upload, Open Immich).
- **Photos:** Search by filename, toggle folder browsing with breadcrumbs, cursor pagination (`Previous`/`Next`), single & multi-select delete with confirmation dialog, download original via Android `DownloadManager` (or OkHttp stream to `Downloads/PhotoVault`).
- **Settings:** Backend URL (HTTP/HTTPS, validated, cleartext allowed on LAN/Tailscale via `network_security_config.xml`), optional Immich public URL override, upload concurrency slider (`1–8`), theme (`System`/`Light`/`Dark`), cache management (clear Coil thumbnail cache), sign out.

---

## 7. Security & Hard-Rule Checklist

- **Never log secrets:** Custom OkHttp logging strips `Authorization`, `X-CSRF-Token`, request/response auth bodies, and presigned URL query strings (log only host + path without query).
- **Encrypted token storage:** `sessionToken` and `csrfToken` encrypted with an Android Keystore AES-GCM key.
- **Original preservation:** Never decode/re-encode/compress upload bytes; pass raw `content://` streams straight to R2.
- **Server-side verification only:** Show `"Verified"` only after `POST /api/v1/uploads/batches/{batchId}/complete` returns `status: "completed"`.
- **Non-fatal gallery sync:** Never mark a verified R2 upload as failed if `gallerySyncError` is present.
- **Zero Cleartext Leaks in Release (configurable):** Provide `network_security_config.xml` allowing cleartext HTTP only when explicitly desired for local LAN/Tailscale testing.
- **Edge-to-Edge insets:** Use Compose `WindowInsets.safeDrawing` / `Modifier.systemBarsPadding()` / `imePadding()` — no manual CSS hacks.

---

## 8. Phased Implementation Plan

### Phase 0 — Project Scaffold & Build
- Create `android-native/` with Gradle Kotlin DSL (`libs.versions.toml`), Material 3 theme, Edge-to-Edge `MainActivity`, `network_security_config.xml`, app icon, and splash screen.
- Verify `JAVA_HOME=/usr/lib/jvm/java-21-openjdk-amd64 ./gradlew assembleDebug` succeeds cleanly.

### Phase 1 — Core Networking, Auth & Navigation
- Implement encrypted session storage, OkHttp client (auth/CSRF interceptors, safe logging, timeouts), DTOs, and repositories.
- Build **LoginScreen** (with server URL config & validation) + authenticated bottom-bar navigation (`Dashboard`, `Upload`, `Photos`, `Settings`).
- Build **DashboardScreen** (storage usage, gallery status, manual scan trigger, Open Immich via Custom Tabs/Browser Intent).

### Phase 2 — High-FPS Native Gallery Picker
- Implement `MediaPermissions`, `DeviceMediaRepository`, and Coil 3 configuration.
- Build `GalleryPickerScreen` with album chips, `LazyVerticalGrid`, numbered multi-select, Android 14+ limited access banner, and swipeable full-size lightbox preview.
- Verify smooth scrolling on device with hundreds/thousands of photos.

### Phase 3 — Destination Folder Browser & Per-Photo Albums
- Build reusable `FolderBrowserCard` (existing R2 folders, breadcrumbs, refresh, `+ New folder`).
- Build per-photo `AlbumAssignSheet` (`ModalBottomSheet`) preserving custom overrides when default destination changes.
- Support both **List** and **Gallery** queue views.

### Phase 4 — Streaming R2 Upload Engine & WorkManager
- Add Room queue DB, `OriginalStreamBody`, `UploadWorker` with foreground notification, presigned URL refresh, chunked `/complete` verification, cancel/retry individual & all.
- Verify uploads survive locking screen / backgrounding app and preserve EXIF/GPS metadata.

### Phase 5 — Photos Browser & Settings
- Build `PhotosScreen` (search, folder browsing, cursor pagination, bulk delete with confirmation, original download).
- Build `SettingsScreen` (backend URL, Immich URL, concurrency, theme, clear thumbnail cache, sign out).
- Handle Android Back button cleanly across nested routes, sheets, and lightbox.

### Phase 6 — Testing, Polish & Coexistence Check
- Unit tests (`MockWebServer`) for API client (Bearer + CSRF + error envelope), folder normalization, queue state transitions, and expired-URL refresh.
- Confirm `frontend/` has zero modified files (`git status`).
- Build debug & release APKs (`./gradlew assembleDebug` / `assembleRelease`).

---

## 9. Decisions to Confirm Before Phase 0

1. **Directory name:** `android-native/` (recommended — zero clash with `frontend/android/`).
2. **Application ID:** Reuse `dev.photovault.app` (replaces the Capacitor app when installed) or use `dev.photovault.native` (can install side-by-side while testing)?
3. **DI approach:** Lightweight manual `AppContainer` (recommended — fast builds, simple) vs Hilt?
4. **Downloads destination:** Public `Downloads/PhotoVault/` via `MediaStore`/`DownloadManager`?
5. **Upload concurrency default:** `4` simultaneous uploads (matching current app) and configurable `1–8` in Settings?
