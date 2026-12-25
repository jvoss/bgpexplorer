// Package webui embeds the built web interface.
package webui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Files returns the build output. It is empty unless web was built first.
func Files() fs.FS {
	f, _ := fs.Sub(dist, "dist") // Fails only for an invalid path.
	return f
}
