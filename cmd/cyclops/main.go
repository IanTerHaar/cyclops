// Command cyclops restarts Docker containers on cron schedules.
package main

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	_ "time/tzdata" // the distroless image has no zoneinfo; TZ needs this

	"github.com/IanTerHaar/cyclops/internal/auth"
	"github.com/IanTerHaar/cyclops/internal/config"
	"github.com/IanTerHaar/cyclops/internal/docker"
	"github.com/IanTerHaar/cyclops/internal/scheduler"
	"github.com/IanTerHaar/cyclops/internal/store"
	"github.com/IanTerHaar/cyclops/internal/web"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	if code, handled := runCommand(os.Args[1:], os.Stdin, os.Stdout, os.Stderr); handled {
		os.Exit(code)
	}
	os.Exit(serve())
}

func serve() int {
	log := slog.New(slog.NewTextHandler(os.Stdout, nil))
	fail := func(msg string, err error) int {
		log.Error(msg, "err", err)
		return 1
	}

	cfg, err := config.Load(os.Getenv)
	if err != nil {
		return fail("invalid configuration", err)
	}

	st, err := store.Open(filepath.Join(cfg.DataDir, "cyclops.json"))
	if err != nil {
		return fail("could not open the data file", err)
	}

	var secret []byte
	if !cfg.AuthDisabled {
		if secret, err = auth.LoadOrCreateSecret(cfg.SessionSecret, cfg.DataDir); err != nil {
			return fail("could not load the session secret", err)
		}
	}
	a, err := auth.New(auth.Options{
		Disabled:     cfg.AuthDisabled,
		Username:     cfg.Username,
		PasswordHash: cfg.PasswordHash,
		Password:     cfg.Password,
		Secret:       secret,
		SecureCookie: cfg.SecureCookie,
		Logger:       log,
	})
	if err != nil {
		return fail("invalid login settings", err)
	}
	switch {
	case cfg.AuthDisabled:
		log.Warn("login is turned off (CYCLOPS_AUTH_DISABLED=true): anyone who can reach this port can restart containers")
	case cfg.PasswordHash == "":
		log.Info("using the plain CYCLOPS_PASSWORD; CYCLOPS_PASSWORD_HASH is preferred")
	}

	dc, err := docker.New()
	if err != nil {
		return fail("invalid Docker settings", err)
	}
	defer func() { _ = dc.Close() }()
	pingCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	if err := dc.Ping(pingCtx); err != nil {
		log.Warn("cannot reach the Docker daemon yet; is /var/run/docker.sock mounted?", "err", err)
	}
	cancel()
	if id := dc.SelfID(); id != "" {
		log.Info("running in a container; it will never be restarted by a schedule", "id", shortID(id))
	}

	sched := scheduler.New(st, dc, time.Local, log)
	if err := sched.Load(); err != nil {
		log.Error("some schedules could not be loaded", "err", err)
	}
	sched.Start()

	srv := &http.Server{
		Addr:              cfg.Addr,
		Handler:           web.New(st, sched, dc, a, log, version).Handler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		WriteTimeout:      60 * time.Second,
		IdleTimeout:       120 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	errc := make(chan error, 1)
	go func() {
		log.Info("cyclops started", "version", version, "addr", cfg.Addr, "timezone", time.Local.String(),
			"schedules", len(st.ListSchedules()))
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		if !errors.Is(err, http.ErrServerClosed) {
			sched.Stop(context.Background())
			return fail("web server stopped", err)
		}
	case <-ctx.Done():
	}

	log.Info("shutting down")
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
	defer cancel()
	_ = srv.Shutdown(shutdownCtx)
	sched.Stop(shutdownCtx)
	return 0
}

func shortID(id string) string {
	if len(id) > 12 {
		return id[:12]
	}
	return id
}
