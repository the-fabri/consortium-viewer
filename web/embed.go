package web

import (
	"embed"
	"io/fs"
)

// All resources, including the desktop IPC runtime, come from the application.
// Forms are handled by JavaScript and must never navigate with credentials.
const ContentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; img-src 'self' data:; connect-src 'self'; frame-ancestors 'none'; base-uri 'none'; form-action 'none'"

//go:embed static/index.html static/app.js static/updates.js static/styles.css static/transport.js desktop/transport.js static/icon.png static/notices.json
var assets embed.FS

//go:embed static/icon.png
var Icon []byte

func StaticFS() fs.FS {
	sub, err := fs.Sub(assets, "static")
	if err != nil {
		panic(err)
	}
	return sub
}

// The window and browser use the same UI. Select the transport in Go, never
// from a URL parameter, the user agent or a request from the host.
func DesktopFS() fs.FS {
	return desktopFS{StaticFS()}
}

type desktopFS struct{ fs.FS }

func (d desktopFS) Open(path string) (fs.File, error) {
	if path == "transport.js" {
		return assets.Open("desktop/transport.js")
	}
	return d.FS.Open(path)
}
