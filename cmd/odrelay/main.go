// Command odrelay is the Connect relay: it lets the devices of one Connect
// group (the desktop app, the phone) reach each other when they are on
// different networks. It forwards opaque, end-to-end sealed frames and holds no
// secret; see internal/relay.
//
// It is meant to sit behind a TLS terminator (a Cloudflare Tunnel, a reverse
// proxy) that serves it as wss://<host>/v1, and listens on loopback by default.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/Cycl0o0/OpenDeezer/v3/internal/relay"
)

func envOr(name, def string) string {
	if v := os.Getenv(name); v != "" {
		return v
	}
	return def
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

func envBool(name string, def bool) bool {
	if v, err := strconv.ParseBool(os.Getenv(name)); err == nil {
		return v
	}
	return def
}

func main() {
	listen := flag.String("listen", envOr("ODRELAY_LISTEN", "127.0.0.1:8790"), "address to listen on (env ODRELAY_LISTEN)")
	host := flag.String("host", os.Getenv("ODRELAY_HOST"), "public host name the devices dial, e.g. connect.example.com; answers are bound to it (env ODRELAY_HOST; default: the Host header)")
	rooms := flag.String("rooms", os.Getenv("ODRELAY_ROOMS"), "comma-separated room public keys (hex or base64) admitted; empty admits every room (env ODRELAY_ROOMS)")
	trustProxy := flag.Bool("trust-proxy", envBool("ODRELAY_TRUST_PROXY", true), "take the client address from CF-Connecting-IP on loopback connections (env ODRELAY_TRUST_PROXY)")
	maxConns := flag.Int("max-conns", envInt("ODRELAY_MAX_CONNS", 256), "connections at once (env ODRELAY_MAX_CONNS)")
	maxPerRoom := flag.Int("max-per-room", envInt("ODRELAY_MAX_PER_ROOM", 8), "devices per room (env ODRELAY_MAX_PER_ROOM)")
	maxPerIP := flag.Int("max-per-ip", envInt("ODRELAY_MAX_PER_IP", 16), "connections per client address (env ODRELAY_MAX_PER_IP)")
	queueMB := flag.Int("queue-mb", envInt("ODRELAY_QUEUE_MB", 16), "MiB of frames waiting to be written, all connections together (env ODRELAY_QUEUE_MB)")
	readMB := flag.Int("read-mb", envInt("ODRELAY_READ_MB", 8), "MiB of frames being read, all connections together (env ODRELAY_READ_MB)")
	verbose := flag.Bool("v", envBool("ODRELAY_VERBOSE", false), "log room joins and leaves (rooms appear as a short hash) (env ODRELAY_VERBOSE)")
	health := flag.String("healthcheck", "", "GET this URL, exit 0 when it answers 200 (for container health checks)")
	flag.Parse()

	if *health != "" {
		os.Exit(healthcheck(*health))
	}

	cfg := relay.Config{
		Host:     relay.HostName(*host),
		MaxConns: *maxConns, MaxPerRoom: *maxPerRoom, MaxPerIP: *maxPerIP,
		QueueBytes: int64(*queueMB) << 20, ReadBytes: int64(*readMB) << 20, TrustProxy: *trustProxy,
	}
	for _, k := range strings.Split(*rooms, ",") {
		if strings.TrimSpace(k) == "" {
			continue
		}
		pub, ok := relay.ParseRoomKey(k)
		if !ok {
			log.Fatalf("odrelay: -rooms: %q is not a room public key", k)
		}
		cfg.Rooms = append(cfg.Rooms, pub)
	}
	if len(cfg.Rooms) == 0 {
		log.Printf("odrelay: WARNING: no -rooms list: any group may use this relay")
	} else {
		log.Printf("odrelay: %d rooms admitted", len(cfg.Rooms))
	}
	if cfg.Host == "" {
		log.Printf("odrelay: no -host: answers are bound to each request's Host header")
	}
	if *verbose {
		cfg.Logf = log.Printf
	}
	s := relay.New(cfg)
	srv := &http.Server{
		Addr:              *listen,
		Handler:           s,
		ReadHeaderTimeout: 10 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	go func() {
		<-ctx.Done()
		sctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
		s.Close()
	}()
	go func() {
		t := time.NewTicker(time.Hour)
		defer t.Stop()
		for range t.C {
			st := s.Stats()
			log.Printf("odrelay: %d connections, %d rooms", st.Conns, st.Rooms)
		}
	}()

	log.Printf("odrelay: listening on %s", *listen)
	if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		log.Fatalf("odrelay: %v", err) //nolint:gocritic // exiting: stop() has nothing left to release
	}
}

func healthcheck(url string) int {
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get(url)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}
