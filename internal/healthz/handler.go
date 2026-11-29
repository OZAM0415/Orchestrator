package healthz

import (
	"io"
	"net/http"
)

// Handler reports that the HTTP server is alive.
func Handler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, `{"status":"ok"}`+"\n")
}
