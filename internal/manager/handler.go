package manager

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/healthz"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

// StatusClient queries the configured Agent without reserving capacity.
// A single valid AgentError reports an unavailable worker. Other errors
// indicate an internal failure unless the caller canceled this query.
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
	workersLog := logger.With("route", "/v1/workers")
	workers, err := httpserver.StatusRoute(in, remoteListen, workersHandler(client, workersLog), workersLog)
	if err != nil {
		return nil, err
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", healthz.NewHandler(logger))
	mux.Handle("GET /v1/workers", workers)
	return mux, nil
}

func workersHandler(client StatusClient, logger *slog.Logger) http.HandlerFunc {
	const unavailable = "Workers unavailable"
	return func(w http.ResponseWriter, r *http.Request) {
		status, err := client.Status(r.Context())
		result := worker{Reachable: true, Status: &status}
		if err != nil {
			if callerCanceled(r.Context(), err) {
				return
			}
			failure, ok := asAgentError(err)
			if !ok {
				logger.Error("Workers query failed", "event", "workers.failed")
				httpserver.RespondError(w, r, logger, http.StatusInternalServerError, "INTERNAL_ERROR", unavailable)
				return
			}
			logger.Warn("Agent status unavailable", "event", "agent.status.failed", "code", failure.Code, "reachable", failure.Reachable)
			result = worker{Reachable: failure.Reachable, ErrorCode: failure.Code}
		}
		httpserver.RespondStatus(w, r, logger, workersResponse{Workers: []worker{result}}, unavailable)
	}
}

// Only suppress a single chain ending in the caller's own cancellation.
// A joined failure or an invalid worker classification still needs diagnosis.
func callerCanceled(ctx context.Context, err error) bool {
	canceled := ctx.Err()
	if canceled == nil {
		return false
	}
	for ; err != nil; err = unwrapStatusError(err) {
		if err == canceled {
			return true
		}
		if failure, ok := err.(*AgentError); ok && !failure.valid() {
			return false
		}
	}
	return false
}
