package healthz

import (
	"io"
	"log/slog"
	"net/http"
)

// NewHandler reports liveness independently of authentication and readiness.
func NewHandler(logger *slog.Logger) http.HandlerFunc {
	const body = `{"status":"ok"}` + "\n"
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		n, err := io.WriteString(w, body)
		if err == nil && n != len(body) {
			err = io.ErrShortWrite
		}
		if err != nil && err != r.Context().Err() {
			logger.Warn("HTTP response write failed", "event", "http.response.write_failed",
				"route", "/healthz", "status", http.StatusOK)
		}
	}
}
