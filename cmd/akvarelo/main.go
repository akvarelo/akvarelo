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

	"github.com/akvarelo/akvarelo/internal/asn"
	"github.com/akvarelo/akvarelo/internal/clickhouse"
	"github.com/akvarelo/akvarelo/internal/config"
	"github.com/akvarelo/akvarelo/internal/demo"
	"github.com/akvarelo/akvarelo/internal/exporters"
	"github.com/akvarelo/akvarelo/internal/flow"
	"github.com/akvarelo/akvarelo/internal/httpapi"
	"github.com/akvarelo/akvarelo/internal/netpath"
	"github.com/akvarelo/akvarelo/internal/networks"
	"github.com/akvarelo/akvarelo/internal/state"
	"github.com/akvarelo/akvarelo/web"
	"github.com/akvarelo/webkit"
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
		chAddr     = flag.String("clickhouse", "", "ClickHouse HTTP address host:port (overrides the configuration)")
		rollup     = flag.String("rollup", "", "table of hourly sums for long windows, e.g. flows_1h (overrides the configuration)")
		useDemo    = flag.Bool("demo", true, "use demo data instead of ClickHouse")
		webDir     = flag.String("web", "", "serve the frontend from this directory instead of the binary (development)")
		netsPath   = flag.String("networks", "networks.yaml", "network list (name, role, site, gateway per prefix)")
		netsRO     = flag.Bool("networks-readonly", false, "do not edit the network list in the web UI")
		tables     = flag.String("create-tables", "", "Kafka address (host:port) where goflow2 writes its flows: create or update the ClickHouse tables for them and exit")
		asnURL     = flag.String("asn-url", asn.URL, "table of AS numbers and names, loaded weekly into the tables of -create-tables; empty: never")
		expPath    = flag.String("exporters", "", "exporter list to edit in the settings (name, sampling rate); empty: none")
		logout     = flag.String("logout", "", "logout URL of the login proxy in front (e.g. /auth/logout), shown as a button in the header")
		home       = flag.String("home", "", "URL of a launcher with all tools (e.g. the appliance's /), shown as an apps icon in the header")
		dbPath     = flag.String("db", "akvarelo.db", "SQLite file for diagrams, objects, filter templates and device names")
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
	if *chAddr != "" {
		cfg.ClickHouse.Addr = *chAddr
	}
	if *rollup != "" {
		cfg.ClickHouse.Rollup = *rollup
	}

	if *tables != "" {
		return createTables(cfg, *tables, log)
	}

	paths := &netpath.Live{}
	known := &networks.Live{}
	dir := &flow.Directory{}
	forget := func() {} // drops cached windows
	var (
		store flow.Store
		mode  string
		keep  []func(context.Context) // run beside the server
	)
	var exporterList *exporters.File
	if *expPath != "" {
		exporterList = exporters.Open(*expPath)
	}
	if *useDemo {
		d := demo.New(cfg.Services)
		d.Paths = paths
		d.Dir = dir
		store = d
		mode = "demo"
		log.Info("demo mode: flows are generated synthetically, no clickhouse connection")
	} else {
		ch, err := clickhouse.New(cfg.ClickHouse, cfg.Services, log)
		if err != nil {
			return err
		}
		ch.Paths = paths
		ch.Nets = known
		ch.Dir = dir
		forget = ch.Forget
		store = ch
		mode = "clickhouse"
		if *asnURL != "" {
			keep = append(keep, func(ctx context.Context) { ch.KeepASN(ctx, *asnURL) })
		}
		if exporterList != nil {
			keep = append(keep, func(ctx context.Context) { ch.KeepExporters(ctx, exporterList.List) })
		}
		// ClickHouse may still be starting next to us: warn, do not abort.
		pingCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		if err := ch.Ping(pingCtx); err != nil {
			log.Warn("clickhouse not reachable yet", "endpoint", ch.Endpoint(), "table", cfg.ClickHouse.Table, "error", err)
		} else {
			log.Info("clickhouse connected", "endpoint", ch.Endpoint(), "table", cfg.ClickHouse.Table)
		}
		cancel()
	}
	// The network list may change while running (edited in the web UI, or
	// written by another program): the classifier is replaced and cached
	// windows dropped.
	nets, err := networks.Watch(*netsPath, 10*time.Second, func(list []networks.Network) {
		paths.Set(networks.Classifier(list))
		known.Set(list)
		log.Info("networks loaded", "file", *netsPath, "count", len(list))
		forget()
	}, func(err error) { log.Warn("networks", "error", err) })
	if err != nil {
		return err
	}

	defer func() {
		if err := store.Close(); err != nil {
			log.Warn("closing store", "error", err)
		}
	}()

	db, err := state.Open(*dbPath)
	if err != nil {
		return err
	}
	defer db.Close()
	log.Info("state", "file", *dbPath)

	assets, err := assetFS(*webDir)
	if err != nil {
		return err
	}

	saveNetworks := nets.Save
	if *netsRO {
		saveNetworks = nil
	}

	srv := &http.Server{
		Addr: cfg.Listen,
		Handler: httpapi.New(httpapi.Options{
			Config:       cfg,
			Store:        store,
			Assets:       assets,
			Logger:       log,
			Version:      version,
			Mode:         mode,
			State:        db,
			Dir:          dir,
			Networks:     nets.List,
			Exporters:    exporterList,
			SaveNetworks: saveNetworks,
			Home:         *home,
			Logout:       *logout,
		}),
		ReadHeaderTimeout: 10 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       90 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	for _, f := range keep {
		go f(ctx)
	}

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

// createTables is the one-shot run of -create-tables. ClickHouse may still
// be starting: it is given two minutes.
func createTables(cfg config.Config, kafka string, log *slog.Logger) error {
	ch, err := clickhouse.New(cfg.ClickHouse, nil, log)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	for !ch.Up(ctx) {
		select {
		case <-ctx.Done():
			return fmt.Errorf("clickhouse %s does not answer", ch.Endpoint())
		case <-time.After(2 * time.Second):
		}
	}
	if err := ch.CreateTables(ctx, kafka); err != nil {
		return err
	}
	log.Info("tables ready", "endpoint", ch.Endpoint(), "database", cfg.ClickHouse.Database, "kafka", kafka)
	return nil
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
	return webkit.With(os.DirFS(dir)), nil
}

func parseLevel(s string) (slog.Level, error) {
	var l slog.Level
	if err := l.UnmarshalText([]byte(s)); err != nil {
		return l, fmt.Errorf("log-level %q: %w", s, err)
	}
	return l, nil
}
