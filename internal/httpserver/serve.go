package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"time"
)

// Serve runs the HTTP server until the context is canceled or serving fails.
func Serve(ctx context.Context, name string, server *http.Server, listener net.Listener, timeout time.Duration) error {
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- server.Serve(listener)
	}()

	select {
	case err := <-serveDone:
		return errors.Join(fmt.Errorf("serve HTTP: %w", err), server.Close())
	case <-ctx.Done():
	}

	log.Printf("%s shutdown started (timeout %s)", name, timeout)
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var shutdownErr error
	if err := server.Shutdown(shutdownCtx); err != nil {
		log.Printf("%s closing active connections after shutdown failed: %v", name, err)
		shutdownErr = errors.Join(fmt.Errorf("shutdown HTTP server: %w", err), server.Close())
	}

	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(shutdownErr, fmt.Errorf("serve HTTP: %w", err))
	}
	if shutdownErr == nil {
		log.Printf("%s shutdown complete", name)
	}
	return shutdownErr
}
