package agent

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

// NewHandler serves health checks and applies the inbound policy only to status.
func NewHandler(in httpauth.Inbound, provider *StatusProvider, logger *slog.Logger, remoteListen bool) (http.Handler, error) {
	if provider == nil || logger == nil {
		return nil, errors.New("missing agent status provider or logger")
	}
	statusLog := logger.With("route", "/v1/status")
	status, err := httpserver.StatusRoute(in, remoteListen, provider.serveStatus(statusLog), statusLog)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.NewHandler(logger))
	mux.Handle("GET /v1/status", status)
	return mux, nil
}

func (p *StatusProvider) serveStatus(logger *slog.Logger) http.HandlerFunc {
	const unavailable = "Status unavailable"
	return func(w http.ResponseWriter, r *http.Request) {
		status, err := p.Status()
		if err != nil {
			logger.Error("Agent status unavailable", "event", "status.failed")
			httpserver.RespondError(w, r, logger, http.StatusInternalServerError, "INTERNAL_ERROR", unavailable)
			return
		}
		httpserver.RespondStatus(w, r, logger, status, unavailable)
	}
}
