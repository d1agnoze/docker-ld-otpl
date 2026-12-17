// Command docker-ld-otpl is a Docker log driver plugin that ships container logs over OTLP.
package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strconv"
	"syscall"
	"time"

	"github.com/d1agnoze/docker-ld-otpl/internal/core"
	"github.com/d1agnoze/docker-ld-otpl/internal/dockerdriver"
	"github.com/d1agnoze/docker-ld-otpl/internal/telemetry"
)

func main() {
	socket := flag.String("socket", "/run/docker/plugins/otlp.sock", "plugin socket path")
	flag.Parse()

	slog.SetDefault(slog.New(slog.NewTextHandler(os.Stderr, nil)))

	// The only plugin-wide settings: everything else is a per-container log-opt.
	metricsAddr := envOr("METRICS_ADDR", "127.0.0.1:9464")
	pprofOn, _ := strconv.ParseBool(envOr("PPROF", "false"))

	driver := dockerdriver.NewDriver()

	ln, err := dockerdriver.ListenUnix(*socket)
	if err != nil {
		slog.Error("listen on plugin socket", "path", *socket, "error", err)
		os.Exit(1)
	}
	pluginSrv := &http.Server{Handler: driver.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		if err := pluginSrv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
			slog.Error("plugin server", "error", err)
			os.Exit(1)
		}
	}()

	var metricsSrv *http.Server
	if metricsAddr != "" && metricsAddr != "off" {
		metricsSrv = &http.Server{Addr: metricsAddr, Handler: telemetry.Handler(pprofOn), ReadHeaderTimeout: 10 * time.Second}
		go func() {
			if err := metricsSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
				// Metrics are not worth losing logs over: keep running.
				slog.Error("metrics server", "addr", metricsAddr, "error", err)
			}
		}()
	}
	slog.Info("docker-ld-otpl started", "version", core.Version, "socket", *socket, "metrics", metricsAddr, "pprof", pprofOn)

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, syscall.SIGTERM, syscall.SIGINT)
	<-sig
	slog.Info("shutting down")

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = pluginSrv.Shutdown(ctx)
	driver.Shutdown()
	if metricsSrv != nil {
		_ = metricsSrv.Shutdown(ctx)
	}
}

func envOr(k, def string) string {
	if v, ok := os.LookupEnv(k); ok {
		return v
	}
	return def
}
