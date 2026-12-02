// Package main is the composition root for the unified SiteHub server.
//
// Design Rationale (Why):
// All concrete dependencies (SQLite store, host FS manager, optional Docker driver,
// EventBus, and instrumentation decorators) are wired here and nowhere else, keeping
// internal packages testable and free of global mutable state.
package main

import (
	"context"
	"log"
	"os"
	"path/filepath"

	"html-manager/internal/config"
	"html-manager/internal/deploy"
	"html-manager/internal/domain"
	"html-manager/internal/events"
	"html-manager/internal/observability"
	"html-manager/internal/runtime"
	fsstore "html-manager/internal/storage/fs"
	"html-manager/internal/store/sqlite"
	httptransport "html-manager/internal/transport/http"
)

var Version = "v0.1.0"

func main() {
	cfg := config.Load()
	logger := observability.NewLogger()
	metrics := observability.NewMetrics()

	if err := os.MkdirAll(filepath.Dir(cfg.DBPath), 0755); err != nil {
		log.Fatalf("create db dir: %v", err)
	}

	store, err := sqlite.Open(cfg.DBPath)
	if err != nil {
		log.Fatalf("open sqlite: %v", err)
	}
	defer store.Close()

	generatedToken, err := store.EnsureBootstrapToken(cfg.AdminToken)
	if err != nil {
		log.Fatalf("bootstrap token: %v", err)
	}
	if generatedToken != "" {
		log.Printf("========================================")
		log.Printf("BOOTSTRAP ADMIN TOKEN: %s", generatedToken)
		log.Printf("========================================")
	}

	fsMgr, err := fsstore.NewManager(cfg.SitesDir)
	if err != nil {
		log.Fatalf("init fs manager: %v", err)
	}

	rawDriver := runtime.NewDriver(cfg.DockerEnabled, cfg.DockerSocket)
	driver := observability.WrapDriver(rawDriver, logger, metrics)

	bus := events.NewBus(logger)
	bus.Subscribe("*", func(_ context.Context, ev domain.Event) {
		logger.Info("event.published", "type", ev.Type, "site", ev.SiteSlug, "deployment_id", ev.DeployID)
	})

	engine := deploy.NewEngine(store, fsMgr, driver, bus, logger, metrics)
	srv := httptransport.NewServer(cfg, store, fsMgr, engine, driver, logger, metrics, Version)

	addr := cfg.Host + ":" + cfg.Port
	log.Printf("SiteHub %s listening on http://%s (docker_enabled=%v, sites_dir=%s)",
		Version, addr, driver.Enabled(), fsMgr.Root())
	if err := srv.Router().Run(addr); err != nil {
		log.Fatalf("server failed: %v", err)
	}
}
