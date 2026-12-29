package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"runtime/debug"
	"syscall"
	"time"

	"github.com/the-fabri/consortium-viewer/internal/server"
	"github.com/the-fabri/consortium-viewer/internal/updates"
	"github.com/the-fabri/consortium-viewer/internal/upstream"
	"github.com/the-fabri/consortium-viewer/web"
)

// Release builds set version at link time. go install embeds the module version.
var version string

func buildVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return info.Main.Version
	}
	return "devel"
}

func main() {
	showVersion := flag.Bool("version", false, "Print the viewer version and exit")
	noUpdates := flag.Bool("no-update-check", false, "Disable all GitHub update checks for this launch")
	webMode := flag.Bool("web", false, "Serve the viewer in a browser instead of opening the desktop window")
	addr := flag.String("addr", "", "Loopback address for --web (default 127.0.0.1:7480)")
	flag.Parse()
	if *showVersion {
		fmt.Println("consortium-viewer", buildVersion())
		return
	}

	if flag.NArg() != 0 {
		flag.Usage()
		os.Exit(2)
	}
	checker := updates.New(buildVersion(), *noUpdates)
	if !*webMode {
		if *addr != "" {
			log.Fatal("--addr requires --web")
		}
		if err := runDesktop(checker); err != nil {
			log.Fatal(err)
		}
		return
	}
	runWeb(*addr, checker)
}

func runWeb(addr string, checker *updates.Checker) {
	if addr == "" {
		addr = "127.0.0.1:7480"
	}
	host, _, err := net.SplitHostPort(addr)
	if err != nil || !upstream.IsLoopbackHostname(host) {
		log.Fatalf("refusing to bind non-loopback address %q: viewer backend must run on loopback only (127.0.0.1, localhost, or [::1])", addr)
	}

	viewerSrv := server.New(web.StaticFS(), checker)
	defer viewerSrv.Close()

	httpSrv := &http.Server{
		Addr:              addr,
		Handler:           viewerSrv,
		ReadHeaderTimeout: 10 * time.Second,
	}

	ln, err := net.Listen("tcp", addr)
	if err != nil {
		log.Fatalf("failed to listen on %s: %v", addr, err)
	}

	fmt.Printf("Consortium Viewer running at http://%s\n", ln.Addr().String())

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	go func() {
		<-sigCh
		fmt.Println("\nShutting down Consortium Viewer...")
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		viewerSrv.Close()
		_ = httpSrv.Shutdown(ctx)
	}()

	if err := httpSrv.Serve(ln); err != nil && err != http.ErrServerClosed {
		log.Fatalf("server error: %v", err)
	}
}
