// Command ai-api is the AI-MCMP open API Facade: CB-Tumblebug and AI-App
// behind /v1/infra/* and /v1/app/*. In mock mode it serves the saved
// integration-VM responses and simulates writes; in live mode it calls the
// frameworks, and changes state only with AIAPI_MODE=live-write.
package main

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"ai-api/internal/aiapp"
	"ai-api/internal/api"
	"ai-api/internal/config"
	"ai-api/internal/fixtures"
	"ai-api/internal/mock"
	"ai-api/internal/tumblebug"
)

func main() {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	envFile := os.Getenv("AIAPI_ENV_FILE")
	if envFile == "" {
		envFile = ".env"
	}
	keys, err := config.LoadDotEnv(envFile)
	if err != nil {
		log.Error("env file", "path", envFile, "err", err)
		os.Exit(2)
	}
	if len(keys) > 0 {
		log.Info("env file loaded", "path", envFile, "keys", keys) // names only, never values
	}
	cfg, err := config.Load()
	if err != nil {
		log.Error("config", "err", err)
		os.Exit(2)
	}
	if _, ok := os.LookupEnv("AIAPI_ACTIONS"); ok {
		log.Warn("AIAPI_ACTIONS is no longer read: writes go out only with AIAPI_MODE=live-write")
	}

	srv := &api.Server{NS: cfg.Namespace, Mode: string(cfg.Mode), Actions: cfg.Actions, Log: log}
	switch cfg.Mode {
	case config.ModeMock:
		var dir fs.FS = fixtures.FS()
		if cfg.FixturesDir != "" {
			dir = os.DirFS(cfg.FixturesDir)
		}
		w, err := mock.Load(dir, cfg.Namespace)
		if err != nil {
			log.Error("load fixtures", "dir", cfg.FixturesDir, "err", err)
			os.Exit(2)
		}
		sim := mock.NewSim(w, cfg.MockSpeed)
		sim.SoldOut = map[string]bool{}
		for _, v := range cfg.MockSoldOut {
			sim.SoldOut[v] = true
		}
		if len(cfg.MockSoldOut) > 0 {
			log.Info("mock stock-outs", "soldOut", cfg.MockSoldOut)
		}
		srv.Infra, srv.App = sim.Infra(), sim.App()
	case config.ModeLive:
		srv.Infra = tumblebug.NewClient(cfg.TBURL, cfg.TBUser, cfg.TBPassword, cfg.UpstreamTimeout)
		srv.App = aiapp.NewClient(cfg.AIAppURL, cfg.AIAppToken, cfg.UpstreamTimeout)
		if cfg.Actions {
			log.Warn("actions on: node creation, deployment and control change CB-Tumblebug and AI-App")
		}
	}

	// WriteTimeout stays off: adding a node group answers only once the VM
	// is provisioned (minutes).
	hs := &http.Server{Addr: cfg.Addr, Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		log.Info("listening", "addr", cfg.Addr, "mode", cfg.Mode, "actions", cfg.Actions, "namespace", cfg.Namespace)
		if err := hs.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			log.Error("serve", "err", err)
			os.Exit(1)
		}
	}()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	<-ctx.Done()
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = hs.Shutdown(shutdown)
}
