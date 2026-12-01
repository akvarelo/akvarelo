// Command akvarelo serves the web UI and API of the flow graph.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/demo"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/httpapi"
	"github.com/akvarelo/akvarelo/web"
)

// version is set at release time via -ldflags.
var version = "0.1.0-dev"

func main() {
	if err := run(); err != nil {
		slog.Error("aborted", "error", err)
		os.Exit(1)
	}
}

func run() error {
	var (
		configPath = flag.String("config", "", "path to the YAML configuration")
		listen     = flag.String("listen", "", "address for the HTTP server (overrides the configuration)")
		useDemo    = flag.Bool("demo", true, "use demo data instead of ClickHouse")
		webDir     = flag.String("web", "", "serve the frontend from this directory instead of the binary (development)")
		logLevel   = flag.String("log-level", "info", "debug, info, warn or error")
		showVer    = flag.Bool("version", false, "print the version and exit")
	)
	flag.Parse()

	if *showVer {
		fmt.Println("akvarelo", version)
		return nil
	}

	level, err := parseLevel(*logLevel)
	if err != nil {
		return err
	}
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: level}))
	slog.SetDefault(log)

	cfg, err := config.Load(*configPath)
	if err != nil {
		return err
	}
	if *listen != "" {
		cfg.Listen = *listen
	}

	var (
		store flow.Store
		mode  string
	)
	if *useDemo {
		store = demo.New(cfg.Services)
		mode = "demo"
		log.Info("demo mode: flows are generated synthetically, no clickhouse connection")
	} else {
		// Milestone 2 plugs the ClickHouse store in here.
		return errors.New("the clickhouse backend arrives in milestone 2, please use -demo")
	}
	defer func() {
		if err := store.Close(); err != nil {
			log.Warn("closing store", "error", err)
		}
	}()

	assets, err := assetFS(*webDir)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: httpapi.New(httpapi.Options{
			Config:  cfg,
			Store:   store,
			Assets:  assets,
			Logger:  log,
			Version: version,
			Mode:    mode,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errCh := make(chan error, 1)
	go func() {
		log.Info("akvarelo is running", "address", cfg.Listen, "mode", mode, "version", version)
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()

	select {
	case err := <-errCh:
		return err
	case <-ctx.Done():
		log.Info("shutting akvarelo down")
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return srv.Shutdown(shutdownCtx)
	}
}

// assetFS returns the frontend: from the binary by default, from disk with
// -web.
func assetFS(dir string) (fs.FS, error) {
	if dir == "" {
		return web.FS(), nil
	}
	if _, err := os.Stat(dir); err != nil {
		return nil, fmt.Errorf("web directory: %w", err)
	}
	slog.Info("serving frontend from disk", "directory", dir)
	return os.DirFS(dir), nil
}

func parseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return l, fmt.Errorf("log-level %q: %w", s, err)
	}
	return l, nil
}
