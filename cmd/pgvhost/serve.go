package main

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/anbturki/pgvhost/internal/config"
	"github.com/anbturki/pgvhost/internal/metrics"
	"github.com/anbturki/pgvhost/internal/router"
)

const (
	healthPath    = "/healthz"
	readyPath     = "/readyz"
	metricsPath   = "/metrics"
	headerTimeout = 5 * time.Second
	answerTimeout = 30 * time.Second
	idleTimeout   = time.Minute
	watchInterval = 2 * time.Second
)

// serve runs until ctx ends, then drains for as long as the configuration allows.
func serve(ctx context.Context, env environment, log *slog.Logger) error {
	loaded, err := config.Load(env.configPath)
	if err != nil {
		return err
	}
	logWarnings(log, loaded.Warnings)
	// Registered until the end: without a handler, SIGHUP ends a process that is draining.
	hangup := make(chan os.Signal, 1)
	signal.Notify(hangup, syscall.SIGHUP)
	defer signal.Stop(hangup)
	counts := metrics.New()
	server := router.NewServer(loaded.State, log, counts)

	listener, err := net.Listen("tcp", env.listen)
	if err != nil {
		return fmt.Errorf("PGVHOST_LISTEN: %w", err)
	}
	failed := make(chan error, 2)
	admin, err := serveAdmin(env.metricsListen, server, counts, failed)
	if err != nil {
		_ = listener.Close()
		return err
	}
	defer func() { _ = admin.Close() }()
	serveCtx, stopServing := context.WithCancel(context.Background())
	defer stopServing()
	served := make(chan struct{})
	go func() {
		defer close(served)
		if err := server.Serve(serveCtx, listener); err != nil {
			failed <- err
		}
	}()
	log.Info("listening", "address", listener.Addr().String(), "metrics_address", env.metricsListen)

	current := watcher{path: env.configPath, serving: loaded, seen: loaded.Fingerprint, server: server, counts: counts, log: log}
	if err := current.run(ctx, hangup, failed); err != nil {
		return err
	}
	log.Info("draining", "timeout", current.serving.DrainTimeout.String())
	drainCtx, cancel := context.WithTimeout(context.Background(), current.serving.DrainTimeout)
	defer cancel()
	if left := server.Drain(drainCtx); left > 0 {
		log.Warn("drain timeout passed, closing the sessions left", "sessions", left)
	}
	stopServing()
	<-served
	log.Info("stopped")
	return nil
}

// watcher reloads the configuration on SIGHUP, and when the file or a certificate changes. It
// compares content on a timer: a file replaced through a symbolic link, as Kubernetes does, or
// over a container mount does not reliably raise an event.
type watcher struct {
	path    string
	serving config.Config
	seen    [sha256.Size]byte
	server  *router.Server
	counts  *metrics.Metrics
	log     *slog.Logger
}

func (w *watcher) run(ctx context.Context, hangup <-chan os.Signal, failed <-chan error) error {
	ticker := time.NewTicker(watchInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case err := <-failed:
			return err
		case <-hangup:
			w.reload()
		case <-ticker.C:
			w.reload()
		}
	}
}

func (w *watcher) reload() {
	loaded, err := config.Load(w.path)
	if loaded.Fingerprint == w.seen {
		return
	}
	w.seen = loaded.Fingerprint
	w.counts.Reloaded(err == nil)
	if err != nil {
		w.log.Error("the changed configuration is refused, the one before it still serves", "err", err)
		return
	}
	logWarnings(w.log, loaded.Warnings)
	w.server.Update(loaded.State)
	w.serving = loaded
	w.log.Info("configuration reloaded")
}

func logWarnings(log *slog.Logger, warnings []string) {
	for _, warning := range warnings {
		log.Warn(warning)
	}
}

func serveAdmin(address string, server *router.Server, counts *metrics.Metrics, failed chan<- error) (*http.Server, error) {
	listener, err := net.Listen("tcp", address)
	if err != nil {
		return nil, fmt.Errorf("PGVHOST_METRICS_LISTEN: %w", err)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+healthPath, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET "+readyPath, func(w http.ResponseWriter, _ *http.Request) {
		if server.Draining() {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.WriteHeader(http.StatusOK)
	})
	mux.Handle("GET "+metricsPath, counts.Handler())
	admin := &http.Server{Handler: mux, ReadHeaderTimeout: headerTimeout, WriteTimeout: answerTimeout, IdleTimeout: idleTimeout}
	go func() {
		if err := admin.Serve(listener); !errors.Is(err, http.ErrServerClosed) {
			failed <- err
		}
	}()
	return admin, nil
}
