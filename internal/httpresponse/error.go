package httpresponse

import "net/http"

// FailureStage identifies the point at which a response failed.
type FailureStage uint8

const (
	// StageEncode leaves the writer untouched. A safe fallback is possible.
	StageEncode FailureStage = iota + 1
	// StageWrite follows WriteHeader, even if Write accepted zero bytes.
	StageWrite
)

// Failure keeps untrusted serialization and transport details out of Error.
type Failure struct {
	stage FailureStage
	cause error
}

func (e *Failure) Stage() FailureStage { return e.stage }
func (e *Failure) Unwrap() error       { return e.cause }
func (e *Failure) Error() string {
	if e.stage == StageEncode {
		return "HTTP response encoding failed"
	}
	return "HTTP response write failed"
}

type errorResponse struct {
	Error errorDetail `json:"error"`
}

type errorDetail struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

// WriteError accepts only public API codes and messages selected by the caller.
func WriteError(w http.ResponseWriter, status int, code, message string) error {
	return WriteJSON(w, status, errorResponse{Error: errorDetail{Code: code, Message: message}})
}
