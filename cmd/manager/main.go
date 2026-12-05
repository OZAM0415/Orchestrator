package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

func main() {
	cfg, err := parseConfig(os.Args[0], os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case err != nil:
		os.Exit(2)
	}

	if err := cfg.validate(); err != nil {
		log.Fatal(err)
	}
	if err := run(cfg); err != nil {
		log.Fatal(err)
	}
}

func run(cfg config) error {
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
	log.Printf("Manager listening on %s", listener.Addr())
	return httpserver.Serve(ctx, "Manager", server, listener, cfg.ShutdownTimeout)
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	return mux
}
