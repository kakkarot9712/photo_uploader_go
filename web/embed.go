//go:build !embed_frontend

// Package web embeds static frontend assets for the Photo Vault server.
package web

import "embed"

// Files contains the embedded static frontend assets served by the backend.
// Build with `-tags embed_frontend` after populating web/dist to embed the React PWA.
//
//go:embed index.html
var Files embed.FS
