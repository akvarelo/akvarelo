// Package web serves the frontend. go:embed puts the files into the binary so
// Akvarelo stays a single file.
package web

import (
	"embed"
	"io/fs"
)

//go:embed index.html app.js style.css filterbuilder.js diagrams.js diagrams.css inventory.html inventory.js inventory.css nav.js kit.js kit.css vendor
var assets embed.FS

// FS returns the embedded frontend.
func FS() fs.FS { return assets }
