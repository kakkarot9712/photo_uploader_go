package storage

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestSanitizeFilename(t *testing.T) {
	validCases := []struct {
		in   string
		want string
	}{
		{"IMG_001.JPG", "IMG_001.jpg"},
		{"my vacation photo!.png", "my-vacation-photo.png"},
		{"photo.jpeg", "photo.jpeg"},
	}
	for _, tc := range validCases {
		got, err := SanitizeFilename(tc.in)
		if err != nil {
			t.Fatalf("SanitizeFilename(%q) unexpected error: %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("SanitizeFilename(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	invalidCases := []string{
		"",
		"../secret.jpg",
		"dir/photo.jpg",
		`dir\photo.jpg`,
		"bad\x00name.jpg",
		"bad\nname.jpg",
		"a..b.jpg",
	}
	for _, in := range invalidCases {
		if _, err := SanitizeFilename(in); err == nil {
			t.Fatalf("SanitizeFilename(%q) expected error, got nil", in)
		}
	}
}

func TestGenerateObjectKeyAndPrefixIsolation(t *testing.T) {
	ts := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	key, err := GenerateObjectKey("galleries/personal/", "IMG_001.JPG", "image/jpeg", ts)
	if err != nil {
		t.Fatalf("GenerateObjectKey failed: %v", err)
	}
	want := "galleries/personal/2026/12/IMG_001.jpg"
	if key != want {
		t.Fatalf("GenerateObjectKey = %q, want %q", key, want)
	}
	// Must be deterministic/idempotent across repeated calls.
	key2, err := GenerateObjectKey("galleries/personal/", "IMG_001.JPG", "image/jpeg", ts)
	if err != nil || key2 != key {
		t.Fatalf("expected deterministic key %q, got %q (err=%v)", key, key2, err)
	}
	folderKey, err := GenerateObjectKeyInFolder("galleries/personal/", "Trips/Goa", "IMG_001.JPG", "image/jpeg", ts)
	if err != nil || folderKey != "galleries/personal/Trips/Goa/IMG_001.jpg" {
		t.Fatalf("GenerateObjectKeyInFolder = %q (err=%v)", folderKey, err)
	}

	// Ensure keys outside prefix are rejected.
	for _, bad := range []string{
		"",
		"/galleries/personal/2026/12/a.jpg",
		"galleries/other/2026/12/a.jpg",
		"galleries/personal/",
		"galleries/personal/../other/a.jpg",
		"galleries/personal/2026//12/a.jpg",
	} {
		if err := ValidateKey("galleries/personal/", bad); err == nil {
			t.Fatalf("ValidateKey(%q) expected error, got nil", bad)
		}
	}
}

func TestPhotoIDRoundTripAndTraversalRejection(t *testing.T) {
	const prefix = "galleries/personal/"
	key := "galleries/personal/2026/12/manual-photo.jpg"
	id, err := EncodePhotoID(prefix, key)
	if err != nil {
		t.Fatalf("EncodePhotoID failed: %v", err)
	}
	decoded, err := DecodePhotoID(prefix, id)
	if err != nil {
		t.Fatalf("DecodePhotoID failed: %v", err)
	}
	if decoded != key {
		t.Fatalf("got %q, want %q", decoded, key)
	}

	// Attempting to decode traversal outside prefix must fail.
	evilID := "Li4vb3RoZXIvc2VjcmV0LmpwZw" // "../other/secret.jpg"
	if _, err := DecodePhotoID(prefix, evilID); err == nil {
		t.Fatalf("expected traversal photoId to be rejected")
	}
}

func TestValidateMagicBytes(t *testing.T) {
	cases := []struct {
		mime string
		data []byte
		ok   bool
	}{
		{"image/jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, true},
		{"image/jpeg", []byte("not-a-jpeg"), false},
		{"image/png", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, true},
		{"image/gif", []byte("GIF89a\x01\x00"), true},
		{"image/webp", []byte("RIFF\x00\x00\x00\x00WEBP"), true},
		{"image/tiff", []byte{0x49, 0x49, 0x2A, 0x00}, true},
		{"image/heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), true},
		{"image/heif", []byte("\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1"), true},
		{"image/avif", []byte("\x00\x00\x00\x18ftypavif\x00\x00\x00\x00mif1avif"), true},
		{"image/png", []byte{0xFF, 0xD8, 0xFF}, false},
		{"video/mp4", []byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2mp41"), true},
		{"video/mp4", []byte("not-an-mp4-video"), false},
		{"video/quicktime", []byte("\x00\x00\x00\x14ftypqt  \x00\x00\x00\x00qt  "), true},
		{"video/quicktime", []byte("\x00\x00\x00\x08moov\x00\x00\x00\x00"), true},
		{"video/quicktime", []byte("not-a-mov"), false},
		{"video/3gpp", []byte("\x00\x00\x00\x18ftyp3gp5\x00\x00\x00\x003gp5isom"), true},
		{"video/webm", []byte{0x1A, 0x45, 0xDF, 0xA3, 0x9F, 0x42}, true},
		{"video/x-matroska", []byte{0x1A, 0x45, 0xDF, 0xA3, 0x01, 0x00}, true},
		{"video/webm", []byte("not-a-webm"), false},
		{"video/x-msvideo", []byte("RIFF\x00\x00\x00\x00AVI LIST"), true},
		{"video/x-msvideo", []byte("RIFF\x00\x00\x00\x00WEBP"), false},
	}

	for _, tc := range cases {
		err := ValidateMagicBytes(tc.mime, tc.data)
		if tc.ok && err != nil {
			t.Fatalf("ValidateMagicBytes(%s) expected ok, got %v", tc.mime, err)
		}
		if !tc.ok && err == nil {
			t.Fatalf("ValidateMagicBytes(%s) expected error, got nil", tc.mime)
		}
	}
}

func TestDetectMediaMIME(t *testing.T) {
	cases := []struct {
		name string
		data []byte
		want string
	}{
		{"jpeg", []byte{0xFF, 0xD8, 0xFF, 0xE0}, "image/jpeg"},
		{"png", []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}, "image/png"},
		{"webp", []byte("RIFF\x00\x00\x00\x00WEBP"), "image/webp"},
		{"gif", []byte("GIF89a\x01\x00"), "image/gif"},
		{"heic", []byte("\x00\x00\x00\x18ftypheic\x00\x00\x00\x00mif1heic"), "image/heic"},
		{"avif", []byte("\x00\x00\x00\x18ftypavif\x00\x00\x00\x00mif1avif"), "image/avif"},
		{"heif_mif1", []byte("\x00\x00\x00\x18ftypmif1\x00\x00\x00\x00mif1"), "image/heif"},
		{"mp4", []byte("\x00\x00\x00\x20ftypisom\x00\x00\x02\x00isomiso2mp41"), "video/mp4"},
		{"unknown", []byte("not-a-media-file"), ""},
		{"empty", nil, ""},
	}
	for _, tc := range cases {
		if got := DetectMediaMIME(tc.data); got != tc.want {
			t.Fatalf("DetectMediaMIME(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestR2StorePresignAndPrefixEnforcement(t *testing.T) {
	// Ensure no real network calls are made during presign.
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer ts.Close()

	r2, err := NewR2Store(context.Background(), R2Config{
		AccountID:       "0123456789abcdef",
		AccessKeyID:     "AKIA_TEST",
		SecretAccessKey: "SECRET_TEST",
		BucketName:      "photo-vault-test",
		Region:          "auto",
		Prefix:          "galleries/personal/",
	})
	if err != nil {
		t.Fatalf("NewR2Store failed: %v", err)
	}

	put, err := r2.PresignPut(context.Background(), "galleries/personal/2026/12/u1-img.jpg", "image/jpeg", 10*time.Minute)
	if err != nil {
		t.Fatalf("PresignPut failed: %v", err)
	}
	if put.Method != http.MethodPut {
		t.Fatalf("expected PUT, got %q", put.Method)
	}
	if !strings.Contains(put.URL, "0123456789abcdef.r2.cloudflarestorage.com") {
		t.Fatalf("expected R2 endpoint in presigned URL, got %q", put.URL)
	}
	if _, hasHost := put.Headers["Host"]; hasHost {
		t.Fatalf("Host header must not be returned for browser fetch()")
	}
	if put.Headers["Content-Type"] != "image/jpeg" {
		t.Fatalf("expected Content-Type header, got %v", put.Headers)
	}

	if _, err := r2.PresignPut(context.Background(), "other/prefix/img.jpg", "image/jpeg", 10*time.Minute); err == nil {
		t.Fatalf("expected prefix violation error")
	}
	if err := r2.DeleteObject(context.Background(), "other/prefix/img.jpg"); err == nil {
		t.Fatalf("expected delete prefix violation error")
	}
}

func TestNormalizeRelativePrefix(t *testing.T) {
	valid := map[string]string{
		"":            "",
		"/":           "",
		"2026":        "2026/",
		"2026/12/":    "2026/12/",
		"manual/trip": "manual/trip/",
	}
	for in, want := range valid {
		got, err := NormalizeRelativePrefix(in)
		if err != nil {
			t.Fatalf("NormalizeRelativePrefix(%q) unexpected error: %v", in, err)
		}
		if got != want {
			t.Fatalf("NormalizeRelativePrefix(%q) = %q, want %q", in, got, want)
		}
	}
	for _, bad := range []string{"/abs", "../up", "a/../b", "a/./b", `a\b`, "a//b"} {
		if _, err := NormalizeRelativePrefix(bad); err == nil {
			t.Fatalf("NormalizeRelativePrefix(%q) expected error, got nil", bad)
		}
	}
}

func TestEmptyPrefixBucketRoot(t *testing.T) {
	for _, in := range []string{"", "  ", "/"} {
		got, err := NormalizePrefix(in)
		if err != nil {
			t.Fatalf("NormalizePrefix(%q) unexpected error: %v", in, err)
		}
		if got != "" {
			t.Fatalf("NormalizePrefix(%q) = %q, want empty", in, got)
		}
	}
	for _, bad := range []string{"../up", "a/../b", "a/./b", `a\b`, "a//b"} {
		if _, err := NormalizePrefix(bad); err == nil {
			t.Fatalf("NormalizePrefix(%q) expected error, got nil", bad)
		}
	}

	ts := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)
	key, err := GenerateObjectKey("", "IMG_001.JPG", "image/jpeg", ts)
	if err != nil {
		t.Fatalf("GenerateObjectKey with empty prefix failed: %v", err)
	}
	if !strings.HasPrefix(key, "2026/12/") {
		t.Fatalf("expected key starting with 2026/12/, got %q", key)
	}

	for _, good := range []string{"photo.jpg", "2026/12/photo.jpg", key} {
		if err := ValidateKey("", good); err != nil {
			t.Fatalf("ValidateKey(\"\", %q) unexpected error: %v", good, err)
		}
	}
	for _, bad := range []string{"", "/", "/photo.jpg", "dir/", "../secret.jpg", "a/../b.jpg", "a/./b.jpg", "a//b.jpg", `a\b.jpg`} {
		if err := ValidateKey("", bad); err == nil {
			t.Fatalf("ValidateKey(\"\", %q) expected error, got nil", bad)
		}
	}

	id, err := EncodePhotoID("", "photo.jpg")
	if err != nil {
		t.Fatalf("EncodePhotoID with empty prefix failed: %v", err)
	}
	decoded, err := DecodePhotoID("", id)
	if err != nil || decoded != "photo.jpg" {
		t.Fatalf("DecodePhotoID(\"\", %q) = %q, %v; want photo.jpg, nil", id, decoded, err)
	}
	if _, err := DecodePhotoID("", "Li4vc2VjcmV0LmpwZw"); err == nil { // "../secret.jpg"
		t.Fatalf("expected traversal photoId to be rejected with empty prefix")
	}

	r2, err := NewR2Store(context.Background(), R2Config{
		AccountID:       "0123456789abcdef",
		AccessKeyID:     "AKIA_TEST",
		SecretAccessKey: "SECRET_TEST",
		BucketName:      "photo-vault-test",
		Region:          "auto",
		Prefix:          "",
	})
	if err != nil {
		t.Fatalf("NewR2Store with empty prefix failed: %v", err)
	}
	if r2.Prefix() != "" {
		t.Fatalf("expected empty prefix, got %q", r2.Prefix())
	}
	if _, err := r2.PresignPut(context.Background(), "2026/12/img.jpg", "image/jpeg", 10*time.Minute); err != nil {
		t.Fatalf("PresignPut with empty prefix failed: %v", err)
	}
	if _, err := r2.PresignPut(context.Background(), "../escape.jpg", "image/jpeg", 10*time.Minute); err == nil {
		t.Fatalf("expected traversal key rejected with empty prefix")
	}
}

func TestGenerateObjectKeyInFolder(t *testing.T) {
	ts := time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

	key, err := GenerateObjectKeyInFolder("", "Trips/Goa", "IMG_001.JPG", "image/jpeg", ts)
	if err != nil {
		t.Fatalf("GenerateObjectKeyInFolder failed: %v", err)
	}
	if key != "Trips/Goa/IMG_001.jpg" {
		t.Fatalf("unexpected folder key: %q", key)
	}

	prefixedKey, err := GenerateObjectKeyInFolder("galleries/personal/", "Trips/Goa/", "beach.png", "image/png", ts)
	if err != nil {
		t.Fatalf("GenerateObjectKeyInFolder with base prefix failed: %v", err)
	}
	if prefixedKey != "galleries/personal/Trips/Goa/beach.png" {
		t.Fatalf("unexpected prefixed folder key: %q", prefixedKey)
	}

	for _, bad := range []string{"../escape", "Trips/../Other", "/abs", `Trips\Goa`, "Trips//Goa", "Trips/.\x00a", "Trips\nGoa"} {
		if _, err := GenerateObjectKeyInFolder("", bad, "a.jpg", "image/jpeg", ts); err == nil {
			t.Fatalf("expected invalid folder %q to be rejected", bad)
		}
	}
}
