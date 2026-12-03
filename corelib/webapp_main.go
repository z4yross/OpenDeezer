//go:build webapp && !desktop

package main

// Standalone entry point for the web UI build (`go build -tags webapp
// ./corelib`); the desktop app has its own in desktop_main.go.`--serve` serves the web UI bundle and the JSON + SSE API
// (internal/webhost in front of internal/webapi) on 127.0.0.1; phones that join
// and integrations reach a second listener on the LAN, opened at runtime. See
// docs/web-api.md.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/webhost"
)

func main() {
	serve := flag.Bool("serve", false, "serve the web UI and its API on 127.0.0.1")
	port := flag.Int("port", 7655, "TCP port to listen on (0 picks a free one)")
	allow := flag.String("allow-origin", "", "comma-separated extras for the desktop shell: bare hostnames accepted as Host "+
		"on loopback, and exact origins allowed to call the API, e.g. wails.localhost,wails://wails")
	dev := flag.Bool("dev", false, "also allow the dev server origins http://localhost:5173 and http://127.0.0.1:5173")
	webDir := flag.String("web-dir", "", "directory holding the built web UI (index.html, assets/); empty serves the API only")
	lanAddr := flag.String("lan-addr", "", "address the LAN listener binds when remote access is turned on, "+
		"IP or IP:port (default: the primary IPv4 address, same port)")
	noAutoLogin := flag.Bool("no-auto-login", false, "do not restore the stored session at startup")
	flag.Parse()
	if !*serve {
		fmt.Fprintln(os.Stderr, "usage: opendeezer-web --serve [--port N] [--web-dir DIR] [--lan-addr IP[:PORT]] "+
			"[--allow-origin a,b] [--dev] [--no-auto-login]")
		os.Exit(2)
	}
	if *port < 0 || *port > 65535 {
		log.Fatalf("invalid port %d", *port)
	}
	if err := webhost.ValidateLANAddr(*lanAddr); err != nil {
		log.Fatal(err)
	}

	cfg := webhost.Config{LANAddr: *lanAddr}
	cfg.LocalHosts, cfg.LocalOrigins = webhost.SplitAllow(strings.Split(*allow, ","))
	if *dev {
		fmt.Fprintln(os.Stderr, "warning: --dev lets pages served from http://localhost:5173 and "+
			"http://127.0.0.1:5173 control this player; use it for development only")
		cfg.LocalOrigins = append(cfg.LocalOrigins, "http://localhost:5173", "http://127.0.0.1:5173")
	}
	if *webDir != "" {
		// os.Root confines every open to the directory, symlinks included.
		root, err := os.OpenRoot(*webDir)
		if err != nil {
			log.Fatalf("web-dir: %v", err)
		}
		defer root.Close()
		cfg.Static = root.FS()
	}

	// Loopback only. LAN access is a second listener the owner turns on at
	// runtime (POST /api/remote/lan); it serves the same handler, where every
	// non-loopback caller needs a session.
	ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(*port)))
	if err != nil {
		log.Fatalf("listen: %v", err)
	}
	cfg.Port = ln.Addr().(*net.TCPAddr).Port
	handler, eng := newWebServer(cfg)
	defer handler.Close()
	srv := &http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second}
	log.Printf("OpenDeezer web UI on http://%s/ (API under /api/)", ln.Addr())

	if !*noAutoLogin {
		go eng.autoLogin()
	}

	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	select {
	case err := <-done:
		if !errors.Is(err, http.ErrServerClosed) {
			log.Fatalf("serve: %v", err)
		}
	case <-sig:
	}
	resumeShutdown() // the queue comes back paused here at the next start
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	if err := srv.Shutdown(ctx); err != nil {
		_ = srv.Close() // open SSE streams never go idle
	}
	DZStop()
}
