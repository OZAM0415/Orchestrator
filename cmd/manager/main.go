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
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
	"github.com/OZAM0415/Orchestrator/internal/logging"
	"github.com/OZAM0415/Orchestrator/internal/manager"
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
	client, err := manager.NewAgentClient(cfg.AgentURL, cfg.AgentTimeout, cfg.outbound, cfg.authExplicit)
	if err != nil {
		return fmt.Errorf("configure ORCHESTRATOR_AGENT_URL: %w", err)
	}
	defer client.CloseIdleConnections()
	handler, err := manager.NewHandler(cfg.inbound, client, logger, cfg.remoteListen)
	if err != nil {
		return fmt.Errorf("configure Manager routes: %w", err)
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
	serviceconfig.WarnRemote(logger, cfg.inbound.Mode(), cfg.remoteListen, client.Remote())
	logger.Info("HTTP server listening", "event", "server.started", "address", listener.Addr().String())
	return httpserver.Serve(ctx, logger, server, listener, cfg.ShutdownTimeout)
}
