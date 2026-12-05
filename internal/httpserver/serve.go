package httpserver

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"time"
)

// Serve runs the HTTP server until the context is canceled or serving fails.
func Serve(ctx context.Context, logger *slog.Logger, server *http.Server, listener net.Listener, timeout time.Duration) error {
	server.ErrorLog = slog.NewLogLogger(logger.With("subsystem", "net/http").Handler(), slog.LevelError)
	serveDone := make(chan error, 1)
	go func() {
		serveDone <- server.Serve(listener)
	}()

	select {
	case err := <-serveDone:
		return errors.Join(fmt.Errorf("serve HTTP: %w", err), server.Close())
	case <-ctx.Done():
	}

	logger.Info("HTTP server shutdown started", "event", "server.shutdown.started", "timeout_ms", timeout.Milliseconds())
	shutdownCtx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	var shutdownErr error
	if err := server.Shutdown(shutdownCtx); err != nil {
		logger.Warn("Closing active HTTP connections", "event", "server.shutdown.forced")
		shutdownErr = errors.Join(fmt.Errorf("shutdown HTTP server: %w", err), server.Close())
	}

	if err := <-serveDone; !errors.Is(err, http.ErrServerClosed) {
		return errors.Join(shutdownErr, fmt.Errorf("serve HTTP: %w", err))
	}
	if shutdownErr == nil {
		logger.Info("HTTP server shutdown completed", "event", "server.shutdown.completed")
	}
	return shutdownErr
}
