// Package storage defines the object storage interface, prefix isolation rules,
// filename sanitization, safe photo ID encoding, and media magic-byte checks.
package storage

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
)

// ErrNotFound indicates the requested object does not exist in storage.
var ErrNotFound = errors.New("object not found")

// ErrInvalidKey indicates an object key violated prefix or path-safety rules.
var ErrInvalidKey = errors.New("invalid object key")

// ErrInvalidFilename indicates a client-supplied filename failed validation.
var ErrInvalidFilename = errors.New("invalid filename")

// ErrInvalidSignature indicates the uploaded object's header bytes do not match its declared media format.
var ErrInvalidSignature = errors.New("invalid media signature")

// ObjectInfo holds metadata for a stored object.
type ObjectInfo struct {
	Key            string
	Size           int64
	ETag           string
	ContentType    string
	LastModified   time.Time
	ChecksumSHA256 string
	Metadata       map[string]string
}

// PutFileResult captures metadata returned after uploading a local file to object storage.
type PutFileResult struct {
	ETag           string
	ChecksumSHA256 string
	Size           int64
}

// ObjectUploader is optionally implemented by Store backends supporting direct streaming uploads from disk.
type ObjectUploader interface {
	PutFile(ctx context.Context, key, filePath, contentType string, size int64, sha256Hex string) (*PutFileResult, error)
}

// PresignedRequest describes a presigned HTTP request returned to the browser.
type PresignedRequest struct {
	URL       string
	Method    string
	Headers   map[string]string
	ExpiresAt time.Time
}

// ListPage represents a single paginated listing result from object storage.
type ListPage struct {
	Objects               []ObjectInfo
	CommonPrefixes        []string
	NextContinuationToken string
	IsTruncated           bool
}

// PrefixLister is optionally implemented by Store backends supporting scoped subfolder listing.
type PrefixLister interface {
	ListPrefix(ctx context.Context, relPrefix, continuationToken string, maxKeys int32, useDelimiter bool) (*ListPage, error)
}

// BatchDeleter is optionally implemented by Store backends supporting bulk object deletion
// (e.g. S3/R2 DeleteObjects up to 1000 keys per request).
type BatchDeleter interface {
	DeleteObjects(ctx context.Context, keys []string) (deleted []string, failed int, err error)
}

// UsageStats summarizes total storage consumption under the configured prefix.
type UsageStats struct {
	TotalBytes  int64
	ObjectCount int64
}

// Store abstracts all object storage operations required by Photo Vault.
type Store interface {
	Prefix() string
	PresignPut(ctx context.Context, key, contentType string, ttl time.Duration) (*PresignedRequest, error)
	PresignGet(ctx context.Context, key, downloadFilename string, ttl time.Duration) (*PresignedRequest, error)
	HeadObject(ctx context.Context, key string) (*ObjectInfo, error)
	GetObjectRange(ctx context.Context, key string, start, end int64) ([]byte, error)
	ListObjects(ctx context.Context, continuationToken string, maxKeys int32) (*ListPage, error)
	DeleteObject(ctx context.Context, key string) error
	CalculateUsage(ctx context.Context) (*UsageStats, error)
	CheckConnectivity(ctx context.Context) error
}

var (
	unsafeFilenameChars = regexp.MustCompile(`[^a-zA-Z0-9._-]+`)
	multiDash           = regexp.MustCompile(`-+`)
	allowedExtByMIME    = map[string][]string{
		"image/jpeg":       {".jpg", ".jpeg", ".jpe"},
		"image/png":        {".png"},
		"image/webp":       {".webp"},
		"image/heic":       {".heic"},
		"image/heif":       {".heif", ".hif"},
		"image/gif":        {".gif"},
		"image/avif":       {".avif"},
		"image/tiff":       {".tif", ".tiff"},
		"video/mp4":        {".mp4", ".m4v"},
		"video/quicktime":  {".mov"},
		"video/webm":       {".webm"},
		"video/x-matroska": {".mkv"},
		"video/3gpp":       {".3gp", ".3gpp"},
		"video/x-msvideo":  {".avi"},
	}
	defaultExtByMIME = map[string]string{
		"image/jpeg":       ".jpg",
		"image/png":        ".png",
		"image/webp":       ".webp",
		"image/heic":       ".heic",
		"image/heif":       ".heif",
		"image/gif":        ".gif",
		"image/avif":       ".avif",
		"image/tiff":       ".tiff",
		"video/mp4":        ".mp4",
		"video/quicktime":  ".mov",
		"video/webm":       ".webm",
		"video/x-matroska": ".mkv",
		"video/3gpp":       ".3gp",
		"video/x-msvideo":  ".avi",
	}
)

const maxSanitizedFilenameLen = 120

// NormalizePrefix ensures a storage prefix is either empty (bucket root) or has no leading
// slash, ends with a single slash, and contains no path traversal segments.
func NormalizePrefix(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "/" {
		return "", nil
	}
	if strings.Contains(trimmed, "\\") || strings.ContainsRune(trimmed, 0) {
		return "", ErrInvalidKey
	}
	p := strings.TrimLeft(trimmed, "/")
	if p == "" {
		return "", nil
	}
	for _, seg := range strings.Split(strings.TrimRight(p, "/"), "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid prefix segment %q", ErrInvalidKey, seg)
		}
	}
	cleaned := path.Clean(p)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", ErrInvalidKey
	}
	return cleaned + "/", nil
}

// NormalizeRelativePrefix validates a relative folder path inside the configured R2 prefix.
// An empty string means the root prefix itself. Non-empty paths are normalized with a trailing slash.
func NormalizeRelativePrefix(raw string) (string, error) {
	p := strings.TrimSpace(raw)
	if p == "" || p == "/" {
		return "", nil
	}
	if strings.HasPrefix(p, "/") || strings.Contains(p, "\\") || strings.ContainsRune(p, 0) {
		return "", fmt.Errorf("%w: invalid relative folder path", ErrInvalidKey)
	}
	for _, r := range p {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: control characters are not allowed in folder path", ErrInvalidKey)
		}
	}
	trimmed := strings.TrimRight(p, "/")
	for _, seg := range strings.Split(trimmed, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", fmt.Errorf("%w: invalid folder segment %q", ErrInvalidKey, seg)
		}
	}
	cleaned := path.Clean(trimmed)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", fmt.Errorf("%w: folder escapes allowed prefix", ErrInvalidKey)
	}
	return cleaned + "/", nil
}

// ValidateKey ensures key is strictly inside prefix (or a valid root-relative key when prefix
// is empty) with no traversal segments.
func ValidateKey(prefix, key string) error {
	if key == "" {
		return ErrInvalidKey
	}
	if strings.Contains(key, "\\") || strings.ContainsRune(key, 0) || strings.HasPrefix(key, "/") {
		return ErrInvalidKey
	}
	if prefix != "" && (!strings.HasPrefix(key, prefix) || len(key) <= len(prefix)) {
		return fmt.Errorf("%w: key outside allowed prefix", ErrInvalidKey)
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return fmt.Errorf("%w: invalid path segment", ErrInvalidKey)
		}
	}
	if path.Clean(key) != key {
		return fmt.Errorf("%w: non-canonical key", ErrInvalidKey)
	}
	return nil
}

// SanitizeFilename validates and sanitizes an uploaded filename, rejecting path traversal
// and preserving the original file extension.
func SanitizeFilename(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "", fmt.Errorf("%w: filename is empty", ErrInvalidFilename)
	}
	if strings.ContainsAny(trimmed, "/\\") || strings.Contains(trimmed, "..") || strings.ContainsRune(trimmed, 0) {
		return "", fmt.Errorf("%w: path traversal or separators are not allowed", ErrInvalidFilename)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", fmt.Errorf("%w: control characters are not allowed", ErrInvalidFilename)
		}
	}

	ext := strings.ToLower(path.Ext(trimmed))
	stem := strings.TrimSuffix(trimmed, path.Ext(trimmed))
	if ext != "" {
		ext = unsafeFilenameChars.ReplaceAllString(ext, "")
		if !strings.HasPrefix(ext, ".") || len(ext) > 10 {
			ext = ""
		}
	}

	stem = unsafeFilenameChars.ReplaceAllString(stem, "-")
	stem = multiDash.ReplaceAllString(stem, "-")
	stem = strings.Trim(stem, ".-")
	if stem == "" {
		stem = "photo"
	}

	maxStemLen := maxSanitizedFilenameLen - len(ext)
	if maxStemLen < 1 {
		maxStemLen = 1
	}
	if len(stem) > maxStemLen {
		stem = strings.TrimRight(stem[:maxStemLen], ".-")
		if stem == "" {
			stem = "photo"
		}
	}

	return stem + ext, nil
}

// ValidateExtensionForMIME ensures that if a filename includes an extension and the MIME type
// is known, the extension is compatible with that MIME type.
func ValidateExtensionForMIME(filename, mimeType string) error {
	allowed, ok := allowedExtByMIME[strings.ToLower(mimeType)]
	if !ok {
		return nil
	}
	ext := strings.ToLower(path.Ext(filename))
	if ext == "" {
		return nil
	}
	for _, a := range allowed {
		if ext == a {
			return nil
		}
	}
	return fmt.Errorf("%w: extension %q does not match content type %q", ErrInvalidFilename, ext, mimeType)
}

// GenerateObjectKey creates a collision-resistant object key scoped under prefix:
// <prefix>YYYY/MM/<uuid>-<sanitized-filename>
func GenerateObjectKey(prefix, rawFilename, mimeType string, now time.Time) (string, error) {
	return GenerateObjectKeyInFolder(prefix, "", rawFilename, mimeType, now)
}

// GenerateObjectKeyInFolder creates a collision-resistant object key scoped under prefix.
// When folder is non-empty, it is validated as a relative prefix and used instead of YYYY/MM/:
// <prefix><folder>/<uuid>-<sanitized-filename>
func GenerateObjectKeyInFolder(prefix, folder, rawFilename, mimeType string, now time.Time) (string, error) {
	normPrefix, err := NormalizePrefix(prefix)
	if err != nil {
		return "", err
	}
	normFolder, err := NormalizeRelativePrefix(folder)
	if err != nil {
		return "", err
	}
	sanitized, err := SanitizeFilename(rawFilename)
	if err != nil {
		return "", err
	}
	if path.Ext(sanitized) == "" {
		if ext, ok := defaultExtByMIME[strings.ToLower(mimeType)]; ok {
			sanitized += ext
		}
	}
	id := uuid.NewString()
	var key string
	if normFolder != "" {
		key = fmt.Sprintf("%s%s%s-%s", normPrefix, normFolder, id, sanitized)
	} else {
		t := now.UTC()
		key = fmt.Sprintf("%s%04d/%02d/%s-%s", normPrefix, t.Year(), t.Month(), id, sanitized)
	}
	if err := ValidateKey(normPrefix, key); err != nil {
		return "", err
	}
	return key, nil
}

// EncodePhotoID creates a URL-safe, stateless identifier for an object key under prefix.
func EncodePhotoID(prefix, objectKey string) (string, error) {
	if err := ValidateKey(prefix, objectKey); err != nil {
		return "", err
	}
	rel := strings.TrimPrefix(objectKey, prefix)
	return base64.RawURLEncoding.EncodeToString([]byte(rel)), nil
}

// DecodePhotoID decodes a photo ID back into a validated full object key under prefix.
func DecodePhotoID(prefix, photoID string) (string, error) {
	if photoID == "" || len(photoID) > 1024 {
		return "", ErrInvalidKey
	}
	raw, err := base64.RawURLEncoding.DecodeString(photoID)
	if err != nil {
		return "", fmt.Errorf("%w: malformed photo id", ErrInvalidKey)
	}
	rel := string(raw)
	if strings.HasPrefix(rel, "/") || strings.Contains(rel, "\\") || strings.ContainsRune(rel, 0) {
		return "", ErrInvalidKey
	}
	full := prefix + rel
	if err := ValidateKey(prefix, full); err != nil {
		return "", err
	}
	return full, nil
}

// ValidateMagicBytes checks the leading bytes of an uploaded object against the expected
// binary signature for the declared image or video MIME type.
func ValidateMagicBytes(mimeType string, head []byte) error {
	mt := strings.ToLower(strings.TrimSpace(mimeType))
	switch mt {
	case "image/jpeg":
		if len(head) >= 3 && head[0] == 0xFF && head[1] == 0xD8 && head[2] == 0xFF {
			return nil
		}
		return fmt.Errorf("%w: expected JPEG header", ErrInvalidSignature)
	case "image/png":
		pngSig := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}
		if len(head) >= len(pngSig) && bytes.Equal(head[:len(pngSig)], pngSig) {
			return nil
		}
		return fmt.Errorf("%w: expected PNG header", ErrInvalidSignature)
	case "image/gif":
		if len(head) >= 6 && (bytes.Equal(head[:6], []byte("GIF87a")) || bytes.Equal(head[:6], []byte("GIF89a"))) {
			return nil
		}
		return fmt.Errorf("%w: expected GIF header", ErrInvalidSignature)
	case "image/webp":
		if len(head) >= 12 && bytes.Equal(head[0:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("WEBP")) {
			return nil
		}
		return fmt.Errorf("%w: expected WebP header", ErrInvalidSignature)
	case "image/tiff":
		if len(head) >= 4 && (bytes.Equal(head[0:4], []byte{0x49, 0x49, 0x2A, 0x00}) || bytes.Equal(head[0:4], []byte{0x4D, 0x4D, 0x00, 0x2A})) {
			return nil
		}
		return fmt.Errorf("%w: expected TIFF header", ErrInvalidSignature)
	case "image/heic", "image/heif":
		if hasISOBMFFBrand(head, []string{"heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs", "mif1", "msf1"}) {
			return nil
		}
		return fmt.Errorf("%w: expected HEIC/HEIF ftyp brand", ErrInvalidSignature)
	case "image/avif":
		if hasISOBMFFBrand(head, []string{"avif", "avis", "mif1", "msf1"}) {
			return nil
		}
		return fmt.Errorf("%w: expected AVIF ftyp brand", ErrInvalidSignature)
	case "video/mp4":
		if hasISOBMFFBrand(head, []string{"isom", "iso2", "iso3", "iso4", "iso5", "iso6", "mp41", "mp42", "mp71", "avc1", "M4V ", "M4VH", "M4VP", "dash", "f4v ", "qt  ", "MSNV", "3gp4", "3gp5", "3gp6", "3gp7", "3g2a"}) {
			return nil
		}
		return fmt.Errorf("%w: expected MP4 ftyp brand", ErrInvalidSignature)
	case "video/quicktime":
		if hasQuickTimeAtom(head) || hasISOBMFFBrand(head, []string{"qt  ", "isom", "mp42"}) {
			return nil
		}
		return fmt.Errorf("%w: expected QuickTime MOV header", ErrInvalidSignature)
	case "video/3gpp":
		if hasISOBMFFBrand(head, []string{"3gp4", "3gp5", "3gp6", "3gp7", "3gp8", "3gp9", "3g2a", "3g2b", "3g2c", "3gg6", "isom", "mp42"}) {
			return nil
		}
		return fmt.Errorf("%w: expected 3GP ftyp brand", ErrInvalidSignature)
	case "video/webm", "video/x-matroska":
		ebmlSig := []byte{0x1A, 0x45, 0xDF, 0xA3}
		if len(head) >= len(ebmlSig) && bytes.Equal(head[:len(ebmlSig)], ebmlSig) {
			return nil
		}
		return fmt.Errorf("%w: expected EBML (WebM/MKV) header", ErrInvalidSignature)
	case "video/x-msvideo":
		if len(head) >= 12 && bytes.Equal(head[0:4], []byte("RIFF")) && bytes.Equal(head[8:12], []byte("AVI ")) {
			return nil
		}
		return fmt.Errorf("%w: expected AVI header", ErrInvalidSignature)
	default:
		// Custom configured MIME type without a built-in signature checker.
		if len(head) == 0 {
			return fmt.Errorf("%w: empty object", ErrInvalidSignature)
		}
		return nil
	}
}

// DetectMediaMIME inspects the leading bytes of an uploaded object and returns the
// matching canonical image or video MIME type, or "" if the header is unrecognized.
func DetectMediaMIME(head []byte) string {
	switch {
	case ValidateMagicBytes("image/jpeg", head) == nil:
		return "image/jpeg"
	case ValidateMagicBytes("image/png", head) == nil:
		return "image/png"
	case ValidateMagicBytes("image/gif", head) == nil:
		return "image/gif"
	case ValidateMagicBytes("image/webp", head) == nil:
		return "image/webp"
	case ValidateMagicBytes("image/tiff", head) == nil:
		return "image/tiff"
	case hasISOBMFFBrand(head, []string{"avif", "avis"}):
		return "image/avif"
	case hasISOBMFFBrand(head, []string{"heic", "heix", "hevc", "hevx", "heim", "heis", "hevm", "hevs"}):
		return "image/heic"
	case hasISOBMFFBrand(head, []string{"mif1", "msf1"}):
		return "image/heif"
	case hasISOBMFFBrand(head, []string{"3gp4", "3gp5", "3gp6", "3gp7", "3gp8", "3gp9", "3g2a", "3g2b", "3g2c", "3gg6"}):
		return "video/3gpp"
	case ValidateMagicBytes("video/mp4", head) == nil:
		return "video/mp4"
	case ValidateMagicBytes("video/quicktime", head) == nil:
		return "video/quicktime"
	case ValidateMagicBytes("video/webm", head) == nil:
		return "video/webm"
	case ValidateMagicBytes("video/x-msvideo", head) == nil:
		return "video/x-msvideo"
	default:
		return ""
	}
}

func hasQuickTimeAtom(head []byte) bool {
	if len(head) < 8 {
		return false
	}
	atom := string(head[4:8])
	switch atom {
	case "moov", "wide", "mdat", "free", "skip":
		return true
	default:
		return false
	}
}

func hasISOBMFFBrand(head []byte, brands []string) bool {
	if len(head) < 12 || !bytes.Equal(head[4:8], []byte("ftyp")) {
		return false
	}
	majorBrand := string(head[8:12])
	for _, b := range brands {
		if majorBrand == b {
			return true
		}
	}
	// Check compatible brands (starting at offset 16, 4 bytes each).
	for off := 16; off+4 <= len(head) && off < 64; off += 4 {
		compat := string(head[off : off+4])
		for _, b := range brands {
			if compat == b {
				return true
			}
		}
	}
	return false
}
