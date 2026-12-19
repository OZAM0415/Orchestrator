package healthz

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type healthWriter struct {
	header http.Header
	writes int
	body   string
	n      int
	err    error
}

func (w *healthWriter) Header() http.Header { return w.header }
func (w *healthWriter) WriteHeader(int)     {}
func (w *healthWriter) Write(p []byte) (int, error) {
	w.writes++
	w.body = string(p)
	return w.n, w.err
}

func TestHealthWriteFailures(t *testing.T) {
	const want = `{"status":"ok"}` + "\n"
	for _, tt := range []struct {
		name         string
		n            int
		err          error
		cancel, warn bool
	}{
		{"success", len(want), nil, false, false},
		{"short", len(want) - 1, nil, false, true},
		{"zero", 0, nil, false, true},
		{"error", 0, errors.New("private-marker"), false, true},
		{"partial", 3, errors.New("private-marker"), false, true},
		{"canceled", 0, context.Canceled, true, false},
		{"canceled short write", 3, nil, true, true},
		{"canceled with another failure", 0, errors.Join(context.Canceled, errors.New("private-error")), true, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			h := NewHandler(slog.New(slog.NewJSONHandler(&logs, nil)))
			w := &healthWriter{header: make(http.Header), n: tt.n, err: tt.err}
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "/healthz?private-marker", nil))
			if w.writes != 1 || w.body != want || w.header.Get("Content-Type") != "application/json" || w.header.Get("Cache-Control") != "" {
				t.Fatalf("unexpected health response: %+v", w)
			}
			if !tt.warn && logs.Len() != 0 || tt.warn && (strings.Count(logs.String(), "\n") != 1 ||
				!strings.Contains(logs.String(), `"event":"http.response.write_failed"`) ||
				!strings.Contains(logs.String(), `"level":"WARN"`) || strings.Contains(logs.String(), "private-")) {
				t.Fatalf("unexpected logs: %s", &logs)
			}
		})
	}
}
