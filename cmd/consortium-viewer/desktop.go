package main

import (
	"context"
	"log/slog"
	"net/http"

	"github.com/the-fabri/consortium-viewer/internal/updates"
	"github.com/the-fabri/consortium-viewer/internal/viewer"
	"github.com/the-fabri/consortium-viewer/web"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const name = "Consortium Viewer"

func runDesktop(checker *updates.Checker) error {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session := viewer.New(ctx)
	app := application.New(application.Options{
		Name:     name,
		Icon:     web.Icon,
		Services: []application.Service{application.NewService(session), application.NewService(checker)},
		Assets: application.AssetOptions{
			Handler:        application.BundledAssetFileServer(web.DesktopFS()),
			Middleware:     desktopHeaders,
			DisableLogging: true,
		},
		LogLevel:   slog.LevelWarn,
		Mac:        application.MacOptions{ApplicationShouldTerminateAfterLastWindowClosed: true},
		Linux:      application.LinuxOptions{ApplicationID: "sh.fabri.ConsortiumViewer", ProgramName: "consortium-viewer"},
		OnShutdown: cancel,
	})
	app.HandleStream("observe", func(stream *application.StreamConn) {
		var generation string
		if stream.ReceiveJSON(&generation) != nil {
			return
		}
		// Only the opening reply is JSON. The remaining frames carry the
		// original SSE bytes, consumed by the same parser as browser mode.
		viewer.Observe(stream.Context(), session, generation, func(reply viewer.Reply) error {
			return stream.SendJSON(reply)
		}, stream.Send)
	})
	app.Window.NewWithOptions(application.WebviewWindowOptions{
		Title: name, Width: 1280, Height: 840, MinWidth: 460, MinHeight: 480, URL: "/",
		BackgroundColour: application.NewRGB(244, 246, 242),
	})
	return app.Run()
}

func desktopHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("Content-Security-Policy", web.ContentSecurityPolicy)
		w.Header().Set("Referrer-Policy", "no-referrer")
		next.ServeHTTP(w, r)
	})
}
