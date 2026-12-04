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
	"time"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
)

const shutdownTimeout = 10 * time.Second

func main() {
	listenAddress := flag.String("listen", "127.0.0.1:8080", "Manager HTTP listen address")
	flag.Parse()

	if err := run(*listenAddress); err != nil {
		log.Fatal(err)
	}
}

func run(listenAddress string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	listener, err := net.Listen("tcp", listenAddress)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", listenAddress, err)
	}

	server := &http.Server{
		Handler:           newHandler(),
		ReadHeaderTimeout: 5 * time.Second,
	}
	log.Printf("Manager listening on %s", listener.Addr())
	return serve(ctx, server, listener, shutdownTimeout)
}

func serve(ctx context.Context, server *http.Server, listener net.Listener, timeout time.Duration) error {
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- server.Serve(listener)
	}()

	select {
	case err := <-serveDone:
		return errors.Join(fmt.Errorf("serve HTTP: %w", err), server.Close())
	case <-ctx.Done():
	}

	log.Printf("Manager shutdown started (timeout %s)", timeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var shutdownErr error
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("Manager closing active connections after shutdown failed: %v", err)
		shutdownErr = errors.Join(fmt.Errorf("shutdown HTTP server: %w", err), server.Close())
	}

	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(shutdownErr, fmt.Errorf("serve HTTP: %w", err))
	}
	if shutdownErr == nil {
		log.Print("Manager shutdown complete")
	}
	return shutdownErr
}

func newHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	return mux
}
