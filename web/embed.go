package web

import (
	"embed"
	"io/fs"
)

//go:embed static/index.html static/app.js static/styles.css
var staticFiles embed.FS

// StaticFS returns the embedded static web assets rooted at the static directory.
func StaticFS() fs.FS {
	sub, err := fs.Sub(staticFiles, "static")
	if err != nil {
		panic(err)
	}
	return sub
}
