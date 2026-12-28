// Package config loads and validates Photo Vault environment configuration.
package config

import (
	"bufio"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"
)

// DefaultAllowedMIMETypes is the default allow-list of supported image formats.
var DefaultAllowedMIMETypes = []string{
	"image/jpeg",
	"image/png",
	"image/webp",
	"image/heic",
	"image/heif",
	"image/gif",
	"image/avif",
	"image/tiff",
}

// Config holds validated application configuration.
type Config struct {
	AppEnv   string
	Host     string
	Port     int
	LogLevel slog.Level

	R2AccountID       string
	R2AccessKeyID     string
	R2SecretAccessKey string
	R2BucketName      string
	R2Region          string
	R2Prefix          string

	ImmichURL       string
	ImmichPublicURL string
	ImmichAPIKey    string
	ImmichLibraryID string

	RcloneRCURL      string
	RcloneRCUsername string
	RcloneRCPassword string
	RcloneMountPath  string
	RcloneVFSName    string

	AdminUsername      string
	AdminPasswordHash  string
	SessionSecret      string
	SessionTTL         time.Duration
	CookieSecure       bool
	CookieSameSite     string
	CORSAllowedOrigins []string

	PresignedURLTTL  time.Duration
	MaxUploadSizeMB  int64
	MaxBatchSize     int
	MaxStorageGB     int64
	AllowedMIMETypes []string

	StorageUsageCacheTTL time.Duration
	GalleryScanDebounce  time.Duration
	HTTPRequestTimeout   time.Duration
	TrustProxyHeaders    bool

	DataDir string
}

// MaxUploadSizeBytes returns the maximum allowed single upload size in bytes.
func (c *Config) MaxUploadSizeBytes() int64 {
	return c.MaxUploadSizeMB * 1024 * 1024
}

// MaxStorageBytes returns the configured storage quota in bytes.
func (c *Config) MaxStorageBytes() int64 {
	return c.MaxStorageGB * 1024 * 1024 * 1024
}

// Address returns the TCP bind address host:port.
func (c *Config) Address() string {
	return fmt.Sprintf("%s:%d", c.Host, c.Port)
}

// R2Endpoint returns the S3-compatible Cloudflare R2 endpoint URL.
func (c *Config) R2Endpoint() string {
	return fmt.Sprintf("https://%s.r2.cloudflarestorage.com", c.R2AccountID)
}

// LogValue implements slog.LogValuer to prevent leaking secrets into logs.
func (c *Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("app_env", c.AppEnv),
		slog.String("addr", c.Address()),
		slog.String("log_level", c.LogLevel.String()),
		slog.String("r2_bucket", c.R2BucketName),
		slog.String("r2_region", c.R2Region),
		slog.String("r2_prefix", c.R2Prefix),
		slog.String("immich_url", c.ImmichURL),
		slog.String("immich_public_url", c.ImmichPublicURL),
		slog.String("immich_library_id", c.ImmichLibraryID),
		slog.String("rclone_rc_url", c.RcloneRCURL),
		slog.Bool("rclone_auth_configured", c.RcloneRCUsername != ""),
		slog.String("rclone_mount_path", c.RcloneMountPath),
		slog.String("rclone_vfs_name", c.RcloneVFSName),
		slog.String("admin_username", c.AdminUsername),
		slog.Duration("session_ttl", c.SessionTTL),
		slog.Bool("cookie_secure", c.CookieSecure),
		slog.String("cookie_same_site", c.CookieSameSite),
		slog.Int("cors_origin_count", len(c.CORSAllowedOrigins)),
		slog.Duration("presigned_url_ttl", c.PresignedURLTTL),
		slog.Int64("max_upload_size_mb", c.MaxUploadSizeMB),
		slog.Int("max_batch_size", c.MaxBatchSize),
		slog.Int64("max_storage_gb", c.MaxStorageGB),
		slog.Duration("storage_usage_cache_ttl", c.StorageUsageCacheTTL),
		slog.Duration("gallery_scan_debounce", c.GalleryScanDebounce),
		slog.Duration("http_request_timeout", c.HTTPRequestTimeout),
		slog.String("data_dir", c.DataDir),
	)
}

// Load reads configuration from the process environment and validates it.
func Load() (*Config, error) {
	return LoadFromLookup(os.LookupEnv)
}

// LoadDotEnv loads KEY=VALUE pairs from filePath into the process environment
// without overwriting variables that are already set. If the file does not
// exist, it returns nil.
func LoadDotEnv(filePath string) error {
	f, err := os.Open(filePath)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("open env file %q: %w", filePath, err)
	}
	defer f.Close()

	scanner := bufio.NewScanner(f)
	lineNo := 0
	for scanner.Scan() {
		lineNo++
		line := strings.TrimSpace(scanner.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")
		key, val, ok := strings.Cut(line, "=")
		if !ok {
			return fmt.Errorf("env file %q line %d: expected KEY=VALUE", filePath, lineNo)
		}
		key = strings.TrimSpace(key)
		if key == "" {
			return fmt.Errorf("env file %q line %d: empty key", filePath, lineNo)
		}
		if _, exists := os.LookupEnv(key); exists {
			continue
		}
		val = strings.TrimSpace(val)
		if len(val) >= 2 && ((val[0] == '"' && val[len(val)-1] == '"') || (val[0] == '\'' && val[len(val)-1] == '\'')) {
			val = val[1 : len(val)-1]
		}
		if err := os.Setenv(key, val); err != nil {
			return fmt.Errorf("set env %q: %w", key, err)
		}
	}
	if err := scanner.Err(); err != nil {
		return fmt.Errorf("read env file %q: %w", filePath, err)
	}
	return nil
}

// LoadFromLookup reads configuration using the supplied lookup function and validates it.
func LoadFromLookup(lookup func(string) (string, bool)) (*Config, error) {
	get := func(key, def string) string {
		if v, ok := lookup(key); ok {
			v = strings.TrimSpace(v)
			if v != "" {
				return v
			}
		}
		return def
	}

	var errs []string
	require := func(key string) string {
		v := get(key, "")
		if v == "" {
			errs = append(errs, fmt.Sprintf("%s is required", key))
		}
		return v
	}

	parseInt := func(key string, def int) int {
		raw := get(key, "")
		if raw == "" {
			return def
		}
		n, err := strconv.Atoi(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s must be an integer: %v", key, err))
			return def
		}
		return n
	}

	parseInt64 := func(key string, def int64) int64 {
		raw := get(key, "")
		if raw == "" {
			return def
		}
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s must be an integer: %v", key, err))
			return def
		}
		return n
	}

	parseBool := func(key string, def bool) bool {
		raw := get(key, "")
		if raw == "" {
			return def
		}
		b, err := strconv.ParseBool(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s must be a boolean: %v", key, err))
			return def
		}
		return b
	}

	parseDuration := func(key string, def time.Duration) time.Duration {
		raw := get(key, "")
		if raw == "" {
			return def
		}
		d, err := time.ParseDuration(raw)
		if err != nil {
			errs = append(errs, fmt.Sprintf("%s must be a valid duration: %v", key, err))
			return def
		}
		return d
	}

	cfg := &Config{
		AppEnv: get("APP_ENV", "development"),
		Host:   get("HOST", "0.0.0.0"),
		Port:   parseInt("PORT", 8080),

		R2AccountID:       require("R2_ACCOUNT_ID"),
		R2AccessKeyID:     require("R2_ACCESS_KEY_ID"),
		R2SecretAccessKey: require("R2_SECRET_ACCESS_KEY"),
		R2BucketName:      require("R2_BUCKET_NAME"),
		R2Region:          get("R2_REGION", "auto"),
		R2Prefix:          get("R2_PREFIX", ""),

		ImmichURL:       strings.TrimRight(get("IMMICH_URL", "http://127.0.0.1:2283"), "/"),
		ImmichPublicURL: strings.TrimRight(get("IMMICH_PUBLIC_URL", ""), "/"),
		ImmichAPIKey:    require("IMMICH_API_KEY"),
		ImmichLibraryID: require("IMMICH_LIBRARY_ID"),

		RcloneRCURL:      strings.TrimRight(get("RCLONE_RC_URL", "http://127.0.0.1:5572"), "/"),
		RcloneRCUsername: get("RCLONE_RC_USERNAME", ""),
		RcloneRCPassword: get("RCLONE_RC_PASSWORD", ""),
		RcloneMountPath:  get("RCLONE_MOUNT_PATH", ""),
		RcloneVFSName:    get("RCLONE_VFS_NAME", ""),

		AdminUsername:     get("ADMIN_USERNAME", "admin"),
		AdminPasswordHash: require("ADMIN_PASSWORD_HASH"),
		SessionSecret:     require("SESSION_SECRET"),
		SessionTTL:        parseDuration("SESSION_TTL", 24*time.Hour),
		CookieSecure:      parseBool("COOKIE_SECURE", true),
		CookieSameSite:    strings.ToLower(get("COOKIE_SAME_SITE", "lax")),

		PresignedURLTTL:      parseDuration("PRESIGNED_URL_TTL", 10*time.Minute),
		MaxUploadSizeMB:      parseInt64("MAX_UPLOAD_SIZE_MB", 100),
		MaxBatchSize:         parseInt("MAX_BATCH_SIZE", 100),
		MaxStorageGB:         parseInt64("MAX_STORAGE_GB", 30),
		StorageUsageCacheTTL: parseDuration("STORAGE_USAGE_CACHE_TTL", 5*time.Minute),
		GalleryScanDebounce:  parseDuration("GALLERY_SCAN_DEBOUNCE", 30*time.Second),
		HTTPRequestTimeout:   parseDuration("HTTP_REQUEST_TIMEOUT", 30*time.Second),
		TrustProxyHeaders:    parseBool("TRUST_PROXY_HEADERS", false),

		DataDir: get("DATA_DIR", "./data"),
	}

	level, err := parseLogLevel(get("LOG_LEVEL", "info"))
	if err != nil {
		errs = append(errs, err.Error())
	} else {
		cfg.LogLevel = level
	}

	if cfg.Port < 1 || cfg.Port > 65535 {
		errs = append(errs, "PORT must be between 1 and 65535")
	}

	if cfg.R2AccountID != "" && !isSafeAccountID(cfg.R2AccountID) {
		errs = append(errs, "R2_ACCOUNT_ID must contain only letters, digits, or hyphens")
	}

	normalizedPrefix, err := normalizePrefix(cfg.R2Prefix)
	if err != nil {
		errs = append(errs, fmt.Sprintf("R2_PREFIX is invalid: %v", err))
	} else {
		cfg.R2Prefix = normalizedPrefix
	}

	if err := validateHTTPURL("IMMICH_URL", cfg.ImmichURL); err != nil {
		errs = append(errs, err.Error())
	}
	if cfg.ImmichPublicURL != "" {
		if err := validateHTTPURL("IMMICH_PUBLIC_URL", cfg.ImmichPublicURL); err != nil {
			errs = append(errs, err.Error())
		}
	}
	if err := validateHTTPURL("RCLONE_RC_URL", cfg.RcloneRCURL); err != nil {
		errs = append(errs, err.Error())
	}

	switch cfg.CookieSameSite {
	case "lax", "strict":
	case "none":
		if !cfg.CookieSecure {
			errs = append(errs, "COOKIE_SAME_SITE=none requires COOKIE_SECURE=true")
		}
	default:
		errs = append(errs, fmt.Sprintf("COOKIE_SAME_SITE must be one of lax, strict, none (got %q)", cfg.CookieSameSite))
	}

	if rawOrigins := get("CORS_ALLOWED_ORIGINS", ""); rawOrigins != "" {
		var origins []string
		for _, part := range strings.Split(rawOrigins, ",") {
			o := strings.TrimRight(strings.TrimSpace(part), "/")
			if o == "" {
				continue
			}
			if o == "*" {
				errs = append(errs, "CORS_ALLOWED_ORIGINS must not contain wildcard '*' when credentials are enabled")
				continue
			}
			if err := validateOrigin("CORS_ALLOWED_ORIGINS", o); err != nil {
				errs = append(errs, err.Error())
				continue
			}
			origins = append(origins, o)
		}
		cfg.CORSAllowedOrigins = origins
	}

	if (cfg.RcloneRCUsername == "") != (cfg.RcloneRCPassword == "") {
		errs = append(errs, "RCLONE_RC_USERNAME and RCLONE_RC_PASSWORD must both be set or both be empty")
	}

	if cfg.AdminUsername == "" {
		errs = append(errs, "ADMIN_USERNAME must not be empty")
	}

	if cfg.AdminPasswordHash != "" && !isSupportedPasswordHash(cfg.AdminPasswordHash) {
		errs = append(errs, "ADMIN_PASSWORD_HASH must be a bcrypt ($2a$/$2b$/$2y$) or Argon2id ($argon2id$) hash")
	}

	if cfg.SessionSecret != "" && len(cfg.SessionSecret) < 32 {
		errs = append(errs, "SESSION_SECRET must be at least 32 characters")
	}

	if cfg.SessionTTL <= 0 {
		errs = append(errs, "SESSION_TTL must be positive")
	}
	if cfg.PresignedURLTTL < time.Minute || cfg.PresignedURLTTL > time.Hour {
		errs = append(errs, "PRESIGNED_URL_TTL must be between 1m and 1h")
	}
	if cfg.MaxUploadSizeMB <= 0 {
		errs = append(errs, "MAX_UPLOAD_SIZE_MB must be positive")
	}
	if cfg.MaxBatchSize <= 0 {
		errs = append(errs, "MAX_BATCH_SIZE must be positive")
	}
	if cfg.MaxStorageGB <= 0 {
		errs = append(errs, "MAX_STORAGE_GB must be positive")
	}
	if cfg.StorageUsageCacheTTL < 0 {
		errs = append(errs, "STORAGE_USAGE_CACHE_TTL must not be negative")
	}
	if cfg.GalleryScanDebounce < 0 {
		errs = append(errs, "GALLERY_SCAN_DEBOUNCE must not be negative")
	}
	if cfg.HTTPRequestTimeout <= 0 {
		errs = append(errs, "HTTP_REQUEST_TIMEOUT must be positive")
	}

	rawMIMEs := get("ALLOWED_MIME_TYPES", "")
	if rawMIMEs == "" {
		cfg.AllowedMIMETypes = append([]string(nil), DefaultAllowedMIMETypes...)
	} else {
		var mimes []string
		for _, part := range strings.Split(rawMIMEs, ",") {
			m := strings.ToLower(strings.TrimSpace(part))
			if m == "" {
				continue
			}
			if !strings.Contains(m, "/") {
				errs = append(errs, fmt.Sprintf("ALLOWED_MIME_TYPES contains invalid MIME type %q", m))
				continue
			}
			mimes = append(mimes, m)
		}
		if len(mimes) == 0 {
			errs = append(errs, "ALLOWED_MIME_TYPES must contain at least one MIME type")
		}
		cfg.AllowedMIMETypes = mimes
	}

	if len(errs) > 0 {
		return nil, fmt.Errorf("invalid configuration: %s", strings.Join(errs, "; "))
	}
	return cfg, nil
}

func parseLogLevel(s string) (slog.Level, error) {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "debug":
		return slog.LevelDebug, nil
	case "info":
		return slog.LevelInfo, nil
	case "warn", "warning":
		return slog.LevelWarn, nil
	case "error":
		return slog.LevelError, nil
	default:
		return 0, fmt.Errorf("LOG_LEVEL must be one of debug, info, warn, error (got %q)", s)
	}
}

func validateHTTPURL(name, raw string) error {
	if raw == "" {
		return fmt.Errorf("%s is required", name)
	}
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s is not a valid URL: %w", name, err)
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return fmt.Errorf("%s must use http or https scheme", name)
	}
	if u.Host == "" {
		return fmt.Errorf("%s must include a host", name)
	}
	return nil
}

func validateOrigin(name, raw string) error {
	u, err := url.Parse(raw)
	if err != nil {
		return fmt.Errorf("%s contains invalid origin %q: %w", name, raw, err)
	}
	switch u.Scheme {
	case "http", "https", "capacitor", "ionic":
	default:
		return fmt.Errorf("%s origin %q must use http, https, capacitor, or ionic scheme", name, raw)
	}
	if u.Host == "" || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%s origin %q must contain only scheme and host[:port]", name, raw)
	}
	return nil
}

func isSafeAccountID(s string) bool {
	for _, r := range s {
		isLetter := (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z')
		isDigit := r >= '0' && r <= '9'
		if !isLetter && !isDigit && r != '-' {
			return false
		}
	}
	return len(s) > 0
}

func normalizePrefix(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || p == "/" {
		return "", nil
	}
	if strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return "", errors.New("contains invalid path characters")
	}
	p = strings.TrimLeft(p, "/")
	if p == "" {
		return "", nil
	}
	for _, seg := range strings.Split(strings.TrimRight(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("contains invalid segment %q", seg)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", errors.New("resolves outside allowed root")
	}
	return cleaned + "/", nil
}

func isSupportedPasswordHash(h string) bool {
	return strings.HasPrefix(h, "$argon2id$") ||
		strings.HasPrefix(h, "$2a$") ||
		strings.HasPrefix(h, "$2b$") ||
		strings.HasPrefix(h, "$2y$")
}
