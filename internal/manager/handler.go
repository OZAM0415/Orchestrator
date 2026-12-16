package manager

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

// StatusClient queries the configured Agent without reserving capacity.
type StatusClient interface {
	Status(context.Context) (agentapi.Status, error)
}

type worker struct {
	Reachable bool             `json:"reachable"`
	Status    *agentapi.Status `json:"status"`
	ErrorCode WorkerErrorCode  `json:"error_code,omitempty"`
}

type workersResponse struct {
	Workers []worker `json:"workers"`
}

// NewHandler serves health checks and applies the inbound policy only to workers.
func NewHandler(in httpauth.Inbound, client StatusClient, logger *slog.Logger, remoteListen bool) (http.Handler, error) {
	if client == nil || logger == nil {
		return nil, errors.New("missing workers client or logger")
	}
	workers, err := httpserver.StatusRoute(in, remoteListen, workersHandler(client, logger))
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.Handler)
	mux.Handle("GET /v1/workers", workers)
	return mux, nil
}

func workersHandler(client StatusClient, logger *slog.Logger) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		status, err := client.Status(r.Context())
		if r.Context().Err() != nil {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		result := worker{Reachable: true, Status: &status}
		if err != nil {
			var failure *AgentError
			if !errors.As(err, &failure) {
				logger.Error("Workers query failed", "event", "workers.failed")
				w.WriteHeader(http.StatusInternalServerError)
				_, _ = io.WriteString(w, `{"error":{"code":"INTERNAL_ERROR","message":"Workers unavailable"}}`+"\n")
				return
			}
			logger.Warn("Agent status unavailable", "event", "agent.status.failed", "code", failure.Code, "reachable", failure.Reachable)
			result = worker{Reachable: failure.Reachable, ErrorCode: failure.Code}
		}
		_ = json.NewEncoder(w).Encode(workersResponse{Workers: []worker{result}})
	}
}
