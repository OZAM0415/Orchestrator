package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
	"github.com/OZAM0415/Orchestrator/internal/logging"
)

func main() {
	cfg, err := parseConfig(os.Args[0], os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case err != nil:
		os.Exit(2)
	}

	options, err := logging.ParseOptions(cfg.LogLevel, cfg.LogFormat)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	logger, err := logging.New(os.Stderr, "manager", options)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err = cfg.validate(); err == nil {
		err = run(cfg, logger)
	}
	if err != nil {
		logger.Error("Application failed", "event", "application.failed", "error", err)
		os.Exit(1)
	}
}

func run(cfg config, logger *slog.Logger) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddress, err)
	}

	server := &http.Server{
		Handler:           newHandler(),
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
	}
	logger.Info("HTTP server listening", "event", "server.started", "address", listener.Addr().String())
	return httpserver.Serve(ctx, logger, server, listener, cfg.ShutdownTimeout)
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	return mux
}
