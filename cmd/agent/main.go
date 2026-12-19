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

	"github.com/OZAM0415/Orchestrator/cmd/internal/serviceconfig"
	"github.com/OZAM0415/Orchestrator/internal/agent"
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
	logger, err := logging.New(os.Stderr, "agent", options)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if err = cfg.loadEnvironment(os.LookupEnv); err == nil {
		err = cfg.validate()
	}
	if err == nil {
		err = run(cfg, logger)
	}
	if err != nil {
		logger.Error("Application failed", "event", "application.failed", "error", err)
		os.Exit(1)
	}
}

func run(cfg config, logger *slog.Logger) error {
	provider, err := agent.NewStatusProvider(nil)
	if err != nil {
		return err
	}
	handler, err := agent.NewHandler(cfg.inbound, provider, logger, cfg.remoteListen)
	if err != nil {
		return fmt.Errorf("configure Agent routes: %w", err)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.ListenAddress, err)
	}

	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: cfg.ReadHeaderTimeout,
	}
	serviceconfig.WarnRemote(logger, cfg.inbound.Mode(), cfg.remoteListen, false)
	logger.Info("HTTP server listening", "event", "server.started", "address", listener.Addr().String())
	return httpserver.Serve(ctx, logger, server, listener, cfg.ShutdownTimeout)
}
