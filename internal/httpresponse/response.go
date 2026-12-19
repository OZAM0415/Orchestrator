// Package httpresponse writes small, non-streaming JSON responses.
package httpresponse

import (
	"encoding/json"
	"io"
	"net/http"
)

// WriteJSON requires an uncommitted writer and a final status that permits
// a response body. Existing route and authentication headers are preserved.
func WriteJSON(w http.ResponseWriter, status int, value any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return &Failure{stage: StageEncode, cause: err}
	}
	body = append(body, '\n')
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	n, err := w.Write(body)
	if err == nil && n != len(body) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return &Failure{stage: StageWrite, cause: err}
	}
	return nil
}
