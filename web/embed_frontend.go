//go:build embed_frontend

// Package web embeds static frontend assets built from frontend/dist.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var rawFiles embed.FS

// Files contains the embedded React PWA build assets rooted at web/dist.
var Files fs.FS

func init() {
	sub, err := fs.Sub(rawFiles, "dist")
	if err != nil {
		panic("failed to mount embedded web/dist assets: " + err.Error())
	}
	Files = sub
}
