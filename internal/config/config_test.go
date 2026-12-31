package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func validEnv() map[string]string {
	return map[string]string{
		"R2_ACCOUNT_ID":        "abc123def456",
		"R2_ACCESS_KEY_ID":     "test-access-key",
		"R2_SECRET_ACCESS_KEY": "test-secret-key",
		"R2_BUCKET_NAME":       "my-photos",
		"R2_PREFIX":            "/galleries/personal",
		"IMMICH_URL":           "http://127.0.0.1:2283/",
		"IMMICH_API_KEY":       "immich-secret-key",
		"IMMICH_LIBRARY_ID":    "lib-uuid-123",
		"RCLONE_RC_URL":        "http://127.0.0.1:5572/",
		"RCLONE_MOUNT_PATH":    "/mnt/immich-r2",
		"RCLONE_VFS_NAME":      "r2:galleries",
		"ADMIN_USERNAME":       "admin",
		"ADMIN_PASSWORD_HASH":  "$argon2id$v=19$m=32768,t=2,p=1$c2FsdHNhbHRzYWx0c2FsdA$aGFzaGhhc2hoYXNoaGFzaGhhc2hoYXNoaGFzaGhhc2g",
		"SESSION_SECRET":       strings.Repeat("s", 32),
	}
}

func mapLookup(m map[string]string) func(string) (string, bool) {
	return func(k string) (string, bool) {
		v, ok := m[k]
		return v, ok
	}
}

func TestLoadFromLookupValid(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(validEnv()))
	if err != nil {
		t.Fatalf("expected valid config, got error: %v", err)
	}
	if cfg.R2Prefix != "galleries/personal/" {
		t.Fatalf("expected normalized prefix galleries/personal/, got %q", cfg.R2Prefix)
	}
	if cfg.ImmichURL != "http://127.0.0.1:2283" {
		t.Fatalf("expected trimmed immich url, got %q", cfg.ImmichURL)
	}
	if cfg.RcloneRCURL != "http://127.0.0.1:5572" {
		t.Fatalf("expected trimmed rclone url, got %q", cfg.RcloneRCURL)
	}
	if cfg.RcloneMountPath != "/mnt/immich-r2" {
		t.Fatalf("expected mount path /mnt/immich-r2, got %q", cfg.RcloneMountPath)
	}
	if cfg.RcloneVFSName != "r2:galleries" {
		t.Fatalf("expected vfs name r2:galleries, got %q", cfg.RcloneVFSName)
	}
	if cfg.R2Region != "auto" {
		t.Fatalf("expected default region auto, got %q", cfg.R2Region)
	}
	if cfg.PresignedURLTTL != 10*time.Minute {
		t.Fatalf("expected default presign TTL 10m, got %v", cfg.PresignedURLTTL)
	}
	if len(cfg.AllowedMIMETypes) != len(DefaultAllowedMIMETypes) {
		t.Fatalf("expected %d default MIME types, got %d", len(DefaultAllowedMIMETypes), len(cfg.AllowedMIMETypes))
	}
	if cfg.MaxUploadSizeMB != 300 {
		t.Fatalf("expected default MAX_UPLOAD_SIZE_MB 300, got %d", cfg.MaxUploadSizeMB)
	}
	if got := cfg.R2Endpoint(); got != "https://abc123def456.r2.cloudflarestorage.com" {
		t.Fatalf("unexpected R2 endpoint: %q", got)
	}
}

func TestLoadFromLookupErrors(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(map[string]string)
		want   string
	}{
		{"missing required", func(m map[string]string) { delete(m, "R2_BUCKET_NAME") }, "R2_BUCKET_NAME"},
		{"traversal prefix", func(m map[string]string) { m["R2_PREFIX"] = "galleries/../other/" }, "R2_PREFIX"},
		{"short session secret", func(m map[string]string) { m["SESSION_SECRET"] = "short" }, "SESSION_SECRET"},
		{"invalid password hash", func(m map[string]string) { m["ADMIN_PASSWORD_HASH"] = "plaintext" }, "ADMIN_PASSWORD_HASH"},
		{"half rclone auth", func(m map[string]string) { m["RCLONE_RC_USERNAME"] = "user" }, "RCLONE_RC_PASSWORD"},
		{"invalid immich scheme", func(m map[string]string) { m["IMMICH_URL"] = "ftp://127.0.0.1:2283" }, "IMMICH_URL"},
		{"invalid port", func(m map[string]string) { m["PORT"] = "70000" }, "PORT"},
		{"presign too long", func(m map[string]string) { m["PRESIGNED_URL_TTL"] = "2h" }, "PRESIGNED_URL_TTL"},
		{"invalid account id", func(m map[string]string) { m["R2_ACCOUNT_ID"] = "bad/id" }, "R2_ACCOUNT_ID"},
		{"invalid log level", func(m map[string]string) { m["LOG_LEVEL"] = "verbose" }, "LOG_LEVEL"},
		{"invalid cors origin", func(m map[string]string) { m["CORS_ALLOWED_ORIGINS"] = "https://example.com/path" }, "CORS_ALLOWED_ORIGINS"},
		{"invalid immich public url", func(m map[string]string) { m["IMMICH_PUBLIC_URL"] = "ftp://immich.local" }, "IMMICH_PUBLIC_URL"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			tc.mutate(env)
			_, err := LoadFromLookup(mapLookup(env))
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tc.want)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("expected error containing %q, got %q", tc.want, err.Error())
			}
		})
	}
}

func TestConfigLogValueRedactsSecrets(t *testing.T) {
	cfg, err := LoadFromLookup(mapLookup(validEnv()))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	rendered := cfg.LogValue().String()
	for _, secret := range []string{cfg.R2SecretAccessKey, cfg.R2AccessKeyID, cfg.ImmichAPIKey, cfg.SessionSecret, cfg.AdminPasswordHash} {
		if strings.Contains(rendered, secret) {
			t.Fatalf("secret leaked in LogValue: %s", rendered)
		}
	}
}

func TestLoadDotEnvDoesNotOverrideExisting(t *testing.T) {
	dir := t.TempDir()
	envFile := filepath.Join(dir, ".env")
	content := "# comment\nPV_TEST_NEW=\"hello\"\nPV_TEST_EXISTING=from_file\n"
	if err := os.WriteFile(envFile, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PV_TEST_EXISTING", "from_env")
	t.Setenv("PV_TEST_NEW", "")
	_ = os.Unsetenv("PV_TEST_NEW")

	if err := LoadDotEnv(envFile); err != nil {
		t.Fatalf("LoadDotEnv failed: %v", err)
	}
	if got := os.Getenv("PV_TEST_NEW"); got != "hello" {
		t.Fatalf("expected hello, got %q", got)
	}
	if got := os.Getenv("PV_TEST_EXISTING"); got != "from_env" {
		t.Fatalf("expected existing env preserved, got %q", got)
	}
}

func TestLoadFromLookupOptionalEmptyPrefix(t *testing.T) {
	for _, tc := range []struct {
		name   string
		mutate func(map[string]string)
	}{
		{"unset", func(m map[string]string) { delete(m, "R2_PREFIX") }},
		{"empty", func(m map[string]string) { m["R2_PREFIX"] = "" }},
		{"whitespace", func(m map[string]string) { m["R2_PREFIX"] = "   " }},
		{"root slash", func(m map[string]string) { m["R2_PREFIX"] = "/" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			env := validEnv()
			tc.mutate(env)
			cfg, err := LoadFromLookup(mapLookup(env))
			if err != nil {
				t.Fatalf("expected valid config, got error: %v", err)
			}
			if cfg.R2Prefix != "" {
				t.Fatalf("expected empty R2Prefix for bucket root, got %q", cfg.R2Prefix)
			}
		})
	}
}

func TestLoadFromLookupWildcardCORSAllowed(t *testing.T) {
	env := validEnv()
	env["CORS_ALLOWED_ORIGINS"] = "*"
	cfg, err := LoadFromLookup(mapLookup(env))
	if err != nil {
		t.Fatalf("expected wildcard CORS to be valid for Bearer-only API, got error: %v", err)
	}
	if len(cfg.CORSAllowedOrigins) != 1 || cfg.CORSAllowedOrigins[0] != "*" {
		t.Fatalf("unexpected CORSAllowedOrigins: %+v", cfg.CORSAllowedOrigins)
	}
}

func TestLoadFromLookupLocalStagingValidation(t *testing.T) {
	env := validEnv()
	env["LOCAL_STAGING_ENABLED"] = "true"
	env["LOCAL_STAGING_PATH"] = "/mnt/photo-staging"
	env["LOCAL_STAGING_TEMP_PATH"] = "/mnt/photo-staging-tmp"
	env["MERGERFS_MOUNT_PATH"] = "/mnt/immich-union"
	env["IMMICH_EXTERNAL_LIBRARY_PATH"] = "/external/photos"
	env["UPLOAD_WORKER_CONCURRENCY"] = "3"
	cfg, err := LoadFromLookup(mapLookup(env))
	if err != nil {
		t.Fatalf("expected valid local staging config, got: %v", err)
	}
	if !cfg.LocalStagingEnabled || cfg.UploadWorkerConcurrency != 3 || cfg.MergerFSMountPath != "/mnt/immich-union" {
		t.Fatalf("unexpected local staging config: %+v", cfg)
	}

	// Temp dir nested inside staging dir must be rejected (would leak partial uploads to mergerfs).
	badNested := validEnv()
	badNested["LOCAL_STAGING_ENABLED"] = "true"
	badNested["LOCAL_STAGING_PATH"] = "/mnt/photo-staging"
	badNested["LOCAL_STAGING_TEMP_PATH"] = "/mnt/photo-staging/tmp"
	if _, err := LoadFromLookup(mapLookup(badNested)); err == nil || !strings.Contains(err.Error(), "not nested") {
		t.Fatalf("expected nested temp path rejection, got %v", err)
	}

	// Relative path must be rejected.
	badRel := validEnv()
	badRel["LOCAL_STAGING_ENABLED"] = "true"
	badRel["LOCAL_STAGING_PATH"] = "relative/staging"
	if _, err := LoadFromLookup(mapLookup(badRel)); err == nil || !strings.Contains(err.Error(), "absolute") {
		t.Fatalf("expected relative path rejection, got %v", err)
	}
}
