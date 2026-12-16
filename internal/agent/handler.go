package agent

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"

	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

// NewHandler serves health checks and applies the inbound policy only to status.
func NewHandler(in httpauth.Inbound, provider *StatusProvider, remoteListen bool) (http.Handler, error) {
	if provider == nil {
		return nil, errors.New("missing agent status provider")
	}
	status, err := httpserver.StatusRoute(in, remoteListen, http.HandlerFunc(provider.serveStatus))
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	mux.Handle("GET /v1/status", status)
	return mux, nil
}

func (p *StatusProvider) serveStatus(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	status, err := p.Status()
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = io.WriteString(w, `{"error":{"code":"INTERNAL_ERROR","message":"Status unavailable"}}`+"\n")
		return
	}
	_ = json.NewEncoder(w).Encode(status)
}
