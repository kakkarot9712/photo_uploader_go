// Package web embeds static frontend assets for the Photo Vault server.
package web

import "embed"

// Files contains the embedded static frontend assets served by the backend.
// When adding CSS/JS/assets for the full UI, add them to the go:embed directive
// (or move them into a static/ subdirectory and embed that directory).
//
//go:embed index.html
var Files embed.FS
