// Package web serves the frontend. go:embed puts the files into the binary so
// Akvarelo stays a single file.
package web

import (
	"embed"
	"io/fs"

	"github.com/akvarelo/webkit"
)

//go:embed index.html app.js style.css filterbuilder.js diagrams.js diagrams.css inventory.html inventory.js nav.js vendor
var assets embed.FS

// FS returns the embedded frontend with the shared kit.css and kit.js.
func FS() fs.FS { return webkit.With(assets) }
