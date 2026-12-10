// Command analytics is the whole engine in one binary:
//
//	analytics serve            run the HTTP server (ingest, API, tracker.js)
//	analytics backup <dir>     write a consistent copy of both databases
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/AgnivaSengupta/analytics-engine/internal/config"
	"github.com/AgnivaSengupta/analytics-engine/internal/events"
	"github.com/AgnivaSengupta/analytics-engine/internal/httpapi"
	"github.com/AgnivaSengupta/analytics-engine/internal/ingest"
	"github.com/AgnivaSengupta/analytics-engine/internal/meta"
	"github.com/oschwald/geoip2-golang"
)

const (
	flushBatch    = 10_000
	flushInterval = time.Second
)

func main() {
	if len(os.Args) < 2 {
		fmt.Fprintln(os.Stderr, "usage: analytics serve | backup <dir>  [-config file] [-data dir] [-listen addr] [-geoip file]")
		os.Exit(2)
	}
	cmd := os.Args[1]
	fs := flag.NewFlagSet(cmd, flag.ExitOnError)
	var flags config.Flags
	fs.StringVar(&flags.ConfigFile, "config", "", "KEY=VALUE config file")
	fs.StringVar(&flags.DataDir, "data", "", "data directory (default ./data)")
	fs.StringVar(&flags.ListenAddr, "listen", "", "listen address (default :8080)")
	fs.StringVar(&flags.GeoIPPath, "geoip", "", "GeoLite2 Country/City .mmdb file")
	_ = fs.Parse(os.Args[2:])

	cfg, err := config.Load(flags)
	if err != nil {
		log.Fatalf("config: %v", err)
	}
	switch cmd {
	case "serve":
		err = serve(cfg)
	case "backup":
		err = backup(cfg, fs.Arg(0))
	default:
		err = fmt.Errorf("unknown command %q", cmd)
	}
	if err != nil {
		log.Fatal(err)
	}
}

func openStores(cfg config.Config) (*meta.Store, *events.Store, error) {
	if err := os.MkdirAll(cfg.DataDir, 0o750); err != nil {
		return nil, nil, err
	}
	m, err := meta.Open(filepath.Join(cfg.DataDir, "meta.sqlite"))
	if err != nil {
		return nil, nil, err
	}
	// DuckDB locks the file: a second process on the same data dir fails here.
	ev, err := events.Open(filepath.Join(cfg.DataDir, "events.duckdb"))
	if err != nil {
		m.Close()
		return nil, nil, err
	}
	return m, ev, nil
}

func serve(cfg config.Config) error {
	m, ev, err := openStores(cfg)
	if err != nil {
		return err
	}
	defer m.Close()
	defer ev.Close() // runs after the flusher has drained: checkpoints the WAL

	geo, err := geoip2.Open(cfg.GeoIPPath)
	if err != nil {
		log.Printf("GeoIP disabled (%v); countries will show as Unknown", err)
		geo = nil
	} else {
		defer geo.Close()
	}

	ring := ingest.NewRing[events.Row](cfg.BufferSize, flushBatch)
	keys := ingest.NewKeyCache(func(ctx context.Context, raw string) (string, error) {
		site, err := m.SiteForKey(ctx, raw)
		if errors.Is(err, meta.ErrNotFound) {
			return "", nil
		}
		return site, err
	}, time.Minute)

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	flusher := &ingest.Flusher{Ring: ring, Store: ev, BatchSize: flushBatch, Interval: flushInterval,
		Retention: time.Duration(cfg.RetentionDays) * 24 * time.Hour}
	flushed := make(chan struct{})
	go func() { flusher.Run(ctx); close(flushed) }()

	app := (&httpapi.Server{Meta: m, Events: ev, Ring: ring, Keys: keys, Geo: geo,
		SecureCookies: cfg.SecureCookies, ProxyHeader: os.Getenv("PROXY_HEADER")}).App()
	serveErr := make(chan error, 1)
	go func() { serveErr <- app.Listen(cfg.ListenAddr) }()
	log.Printf("analytics listening on %s, data in %s", cfg.ListenAddr, cfg.DataDir)

	select {
	case err = <-serveErr:
		stop()
	case <-ctx.Done():
		log.Println("shutting down: finishing requests, then flushing buffered events")
		err = app.ShutdownWithTimeout(10 * time.Second) // stop accepting before draining the ring
	}
	<-flushed
	return err
}

func backup(cfg config.Config, dir string) error {
	if dir == "" {
		return errors.New("usage: analytics backup <dir>")
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	m, ev, err := openStores(cfg)
	if err != nil {
		return fmt.Errorf("%w (stop the server first: DuckDB allows one process per file)", err)
	}
	defer m.Close()
	defer ev.Close()
	ctx := context.Background()
	if err := m.Backup(ctx, filepath.Join(dir, "meta.sqlite")); err != nil {
		return fmt.Errorf("backup meta: %w", err)
	}
	if err := ev.Backup(ctx, filepath.Join(dir, "events")); err != nil {
		return fmt.Errorf("backup events: %w", err)
	}
	log.Printf("backup written to %s", dir)
	return nil
}
