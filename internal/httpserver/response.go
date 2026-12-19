package httpserver

import (
	"errors"
	"log/slog"
	"net/http"

	"github.com/OZAM0415/Orchestrator/internal/httpresponse"
)

// RespondStatus sends a status query result. The caller supplies the route's
// public 500 message. Encoding failures are independent of client cancellation.
func RespondStatus(w http.ResponseWriter, r *http.Request, logger *slog.Logger, value any, unavailable string) {
	if r.Context().Err() != nil {
		return
	}
	err := writeStatus(w, r, value, unavailable)
	if err != nil {
		reportFailure(r, logger, http.StatusOK, err)
	}
}

func writeStatus(w http.ResponseWriter, r *http.Request, value any, unavailable string) error {
	err := httpresponse.WriteJSON(w, http.StatusOK, value)
	// Only the writer's own encoding failure proves the response has not
	// started. Never use a nested cause to decide whether to send a fallback.
	failure, ok := err.(*httpresponse.Failure)
	if !ok || failure.Stage() != httpresponse.StageEncode || r.Context().Err() != nil {
		return err
	}
	if fallback := httpresponse.WriteError(w, http.StatusInternalServerError, "INTERNAL_ERROR", unavailable); fallback != nil {
		// Both errors have safe surface messages. Keep the primary stage first.
		return errors.Join(err, fallback)
	}
	return err
}

// RespondError writes the selected public error once, with no further fallback.
func RespondError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, status int, code, message string) {
	if r.Context().Err() != nil {
		return
	}
	if err := httpresponse.WriteError(w, status, code, message); err != nil {
		reportFailure(r, logger, status, err)
	}
}

func reportFailure(r *http.Request, logger *slog.Logger, status int, err error) {
	// The only join here is the ordered pair from writeStatus.
	var failure *httpresponse.Failure
	if errors.As(err, &failure) && failure.Stage() == httpresponse.StageEncode {
		_, fallbackFailed := err.(interface{ Unwrap() []error })
		logger.Error("HTTP response encoding failed", "event", "http.response.encode_failed",
			"intended_status", status, "fallback_failed", fallbackFailed)
		return
	}
	// Suppress only a direct cancellation from Write. A short write or a
	// compound error is still actionable even after the request was canceled.
	if failure != nil && failure.Unwrap() == r.Context().Err() {
		return
	}
	logger.Warn("HTTP response write failed", "event", "http.response.write_failed", "status", status)
}
