# Photo Vault — Tailscale Serve, Static Hosting & Mobile Deployment Guide

## Security Principles

- Use **Tailscale Serve** (private tailnet HTTPS), **not** Tailscale Funnel (public internet).
- Bind Photo Vault to `HOST=127.0.0.1` in production on the Raspberry Pi so it is reachable only through Tailscale Serve.
- Never expose `rclone` RC (`:5572`), SQLite database files, or administrative API keys.
- Photo bytes travel **directly** from clients to Cloudflare R2 via short-lived presigned PUT URLs — never through Tailscale or the Raspberry Pi.

---

## Mode 1 — Self-Hosted Single Binary (Recommended)

The React PWA compiles into static files embedded into a single Linux ARM64 Go binary. No Node.js runtime is needed on the Raspberry Pi.

### 1. Build the single ARM64 binary (on your dev machine)

```bash
make build-arm64-all
```

Output: `bin/photo-vault-linux-arm64`

### 2. Install Tailscale on Raspberry Pi

```bash
curl -fsSL https://tailscale.com/install.sh | sh
sudo tailscale up
```

### 3. Enable MagicDNS and HTTPS certificates

In the Tailscale Admin Console (`DNS` tab):
- Enable **MagicDNS**.
- Enable **HTTPS Certificates**.

### 4. Configure `/etc/photo-vault/photo-vault.env`

```dotenv
APP_ENV=production
HOST=127.0.0.1
PORT=8080
TRUST_PROXY_HEADERS=true
DATA_DIR=/var/lib/photo-vault

# Optional private Immich gallery URL shown in the frontend UI
IMMICH_PUBLIC_URL=https://<pi-hostname>.<tailnet-name>.ts.net:8443

# Leave empty in Mode 1 (same-origin)
CORS_ALLOWED_ORIGINS=
```

### 5. Start the Go backend on localhost:8080

```bash
sudo cp bin/photo-vault-linux-arm64 /opt/photo-vault/photo-vault
sudo chmod 755 /opt/photo-vault/photo-vault
sudo systemctl daemon-reload
sudo systemctl enable --now photo-vault
```

### 6. Expose Photo Vault privately via Tailscale Serve

```bash
tailscale serve --bg 8080
```

Verify the generated HTTPS hostname:

```bash
tailscale serve status
```

Your app will be available privately at: `https://<pi-hostname>.<tailnet-name>.ts.net`

### 7. Serve Immich privately on a separate HTTPS port

```bash
tailscale serve --bg --https=8443 2283
```

Verify with `tailscale serve status`. Both Photo Vault (`:443`) and Immich (`:8443`) stay strictly inside your tailnet.

### 8. Configure Cloudflare R2 CORS Policy

Add your exact origins (Cloudflare R2 does **not** allow `"*"` in `AllowedHeaders`):

```json
[
  {
    "AllowedOrigins": [
      "https://<pi-hostname>.<tailnet-name>.ts.net",
      "https://localhost",
      "capacitor://localhost"
    ],
    "AllowedMethods": ["PUT", "GET", "HEAD"],
    "AllowedHeaders": ["content-type"],
    "ExposeHeaders": ["ETag"],
    "MaxAgeSeconds": 3600
  }
]
```

Include any Mode 2 static hosting origin (e.g., `https://photo-vault.pages.dev`) if you use Mode 2.

### 9. Verify from another Tailscale-connected device

1. Ensure Tailscale is connected on the phone/laptop.
2. Open `https://<pi-hostname>.<tailnet-name>.ts.net`.
3. Sign in, check Dashboard storage stats, upload a test JPEG, verify Immich scan triggers.
4. Install the PWA via browser menu ("Add to Home Screen" / "Install app").

---

## Mode 2 — External Static Hosting (Cloudflare Pages / Netlify / Vercel)

No server-side proxy is used; the client talks directly to your Raspberry Pi over Tailscale HTTPS.

### Build-time frontend variables

```dotenv
VITE_API_BASE_URL=https://<pi-hostname>.<tailnet-name>.ts.net
VITE_IMMICH_URL=https://<pi-hostname>.<tailnet-name>.ts.net:8443
```

### Backend `.env` requirements for Mode 2

```dotenv
CORS_ALLOWED_ORIGINS=https://your-site.pages.dev
```

### Hosting configs included in `deployments/`

- **Cloudflare Pages:** Output directory `frontend/dist`, copy `deployments/cloudflare-pages/_headers` and `_redirects` into `frontend/public/` before building (or configure build command `pnpm --dir frontend build`).
- **Netlify:** Use `deployments/netlify.toml`.
- **Vercel:** Use `deployments/vercel.json`.

### Browser limitations for Mode 2

- **Private Network Access / Local Network Access:** Some Chromium versions prompt or restrict public-origin pages making requests to private/CGNAT (`100.64.0.0/10`) Tailscale IPs. Users must approve the prompt or use Mode 1.
- **Tailscale requirement:** Every client device must have the official Tailscale app connected.

---

## Mode 3 — Native Apps (Capacitor Android & iOS)

Native apps connect directly to the Raspberry Pi's Tailscale HTTPS hostname using **Bearer session auth** stored in OS secure storage (Android Keystore / iOS Keychain) — never `localStorage` — while keeping `X-CSRF-Token` enforced on all mutations.

### Configure backend CORS for native apps

```dotenv
# Explicit origins (recommended for production):
CORS_ALLOWED_ORIGINS=https://localhost,http://localhost,capacitor://localhost
# Or allow any origin during mobile/LAN development (Bearer-only auth):
# CORS_ALLOWED_ORIGINS=*
```

> **Development HTTP note:** Cleartext `http://` traffic is enabled in `capacitor.config.ts` (`cleartext: true`, `android.allowMixedContent: true`), `AndroidManifest.xml` (`android:usesCleartextTraffic="true"`), and `Info.plist` (`NSAllowsArbitraryLoads`). Run `make cap-sync` to propagate config changes into native projects. Tighten these before publishing production store builds.

### Build & sync workflow

```bash
# Set VITE_API_BASE_URL in frontend/.env (or configure on the Login screen)
make cap-sync
```

### Android APK / AAB (requires Android Studio / Android SDK + JDK 21)

```bash
make cap-android
# Or via Gradle CLI inside frontend/android:
./gradlew assembleDebug     # Debug APK: app/build/outputs/apk/debug/app-debug.apk
./gradlew assembleRelease   # Signed Release APK
./gradlew bundleRelease     # Signed Play Store AAB
```

### iOS (requires macOS + Xcode)

```bash
make cap-ios
# Select your signing team in Xcode, then Product → Archive / Run on device.
```

### Known mobile limitations

- **No custom VPN:** The official Tailscale app must be installed and connected on the device.
- **Background uploads:** Not yet implemented (P2). Keep the app in the foreground while uploading large batches.
- **Large files:** Uploads pass the `File` object directly to `XMLHttpRequest.send(file)` to avoid reading whole images into JavaScript `ArrayBuffer` memory.
