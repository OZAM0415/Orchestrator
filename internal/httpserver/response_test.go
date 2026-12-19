package httpserver

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/httpresponse"
)

type brokenJSON struct{ cause error }

func (b brokenJSON) MarshalJSON() ([]byte, error) { return nil, b.cause }

type responseProbe struct {
	headers http.Header
	codes   []int
	bodies  []string
	n       int
	err     error
	onWrite func()
}

func (w *responseProbe) Header() http.Header    { return w.headers }
func (w *responseProbe) WriteHeader(status int) { w.codes = append(w.codes, status) }
func (w *responseProbe) Write(b []byte) (int, error) {
	if w.onWrite != nil {
		w.onWrite()
	}
	w.bodies = append(w.bodies, string(b))
	return w.n, w.err
}

func TestStatusFallbackPreservesBothFailures(t *testing.T) {
	encoding := errors.New("private-encoding")
	transport := errors.New("private-transport")
	r := httptest.NewRequest("GET", "/v1/workers", nil)
	const want = `{"error":{"code":"INTERNAL_ERROR","message":"Workers unavailable"}}` + "\n"
	rec := httptest.NewRecorder()
	rec.Header().Set("Cache-Control", "no-store")
	err := writeStatus(rec, r, brokenJSON{encoding}, "Workers unavailable")
	if !errors.Is(err, encoding) || rec.Code != 500 || rec.Body.String() != want || rec.Result().Header.Get("Cache-Control") != "no-store" {
		t.Fatalf("invalid fallback: %v %d %q", err, rec.Code, rec.Body)
	}
	w := &responseProbe{headers: make(http.Header), err: transport}
	err = writeStatus(w, r, brokenJSON{encoding}, "Workers unavailable")
	if !errors.Is(err, encoding) || !errors.Is(err, transport) || strings.Contains(err.Error(), "private-") {
		t.Fatalf("unsafe or missing cause: %v", err)
	}
	if len(w.codes) != 1 || w.codes[0] != 500 || len(w.bodies) != 1 || w.bodies[0] != want {
		t.Errorf("unexpected fallback writes: %v %q", w.codes, w.bodies)
	}
}

func TestStatusResponseFailureIsReportedOnce(t *testing.T) {
	const fallback = `{"error":{"code":"INTERNAL_ERROR","message":"Status unavailable"}}` + "\n"
	// An encode error from inside Write must not authorize a second response.
	nested := httpresponse.WriteJSON(httptest.NewRecorder(), 200, make(chan int))
	for _, tt := range []struct {
		name     string
		value    any
		n        int
		writeErr error
		canceled bool
		status   int
		event    string
	}{
		{"zero", true, 0, errors.New("private-path"), false, 200, "http.response.write_failed"},
		{"partial", true, 2, errors.New("private-path"), false, 200, "http.response.write_failed"},
		{"short", true, 2, nil, false, 200, "http.response.write_failed"},
		{"nested encode error after headers", true, 0, nested, false, 200, "http.response.write_failed"},
		{"fallback written", brokenJSON{errors.New("private-encode")}, len(fallback), nil, false, 500, "http.response.encode_failed"},
		{"fallback failed", brokenJSON{errors.New("private-encode")}, 1, errors.New("private-write"), false, 500, "http.response.encode_failed"},
		{"cancel during encode", cancelJSON{}, 0, nil, true, 0, "http.response.encode_failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&buf, nil))
			w := &responseProbe{headers: make(http.Header), n: tt.n, err: tt.writeErr}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			r := httptest.NewRequestWithContext(ctx, "GET", "/private-url?private-token", nil)
			if tt.canceled {
				tt.value = cancelJSON{cancel}
			}
			RespondStatus(w, r, logger, tt.value, "Status unavailable")
			var entry struct {
				Event, Level   string
				Status         int
				Intended       int  `json:"intended_status"`
				FallbackFailed bool `json:"fallback_failed"`
			}
			if json.Unmarshal(buf.Bytes(), &entry) != nil || strings.Contains(buf.String(), "private-") || entry.Event != tt.event {
				t.Errorf("unsafe, duplicate or missing log: %s", &buf)
			}
			if tt.event == "http.response.encode_failed" {
				if entry.Level != "ERROR" || entry.Intended != 200 || entry.Status != 0 || entry.FallbackFailed != (tt.writeErr != nil) {
					t.Errorf("incorrect encoding diagnostic: %s", &buf)
				}
			} else if entry.Level != "WARN" || entry.Status != tt.status {
				t.Errorf("incorrect write diagnostic: %s", &buf)
			}
			if tt.status == 0 {
				if len(w.codes) != 0 || len(w.bodies) != 0 {
					t.Fatal("fallback after cancellation")
				}
			} else if len(w.codes) != 1 || w.codes[0] != tt.status || len(w.bodies) != 1 {
				t.Fatalf("unexpected writes: %v %q", w.codes, w.bodies)
			}
		})
	}
}

func TestCancellationDuringWrite(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		warn bool
	}{
		{"only cancellation", context.Canceled, false},
		{"short", nil, true},
		{"independent failure", errors.Join(context.Canceled, errors.New("private-cause")), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			w := &responseProbe{headers: make(http.Header), err: tt.err, onWrite: cancel}
			var buf bytes.Buffer
			r := httptest.NewRequestWithContext(ctx, "GET", "/private", nil)
			RespondStatus(w, r, slog.New(slog.NewJSONHandler(&buf, nil)), true, "Status unavailable")
			if len(w.codes) != 1 || len(w.bodies) != 1 || (!tt.warn && buf.Len() != 0) ||
				(tt.warn && (strings.Count(buf.String(), "\n") != 1 || !strings.Contains(buf.String(), "http.response.write_failed") || strings.Contains(buf.String(), "private"))) {
				t.Fatalf("unexpected writes %v or diagnostic %s", w.codes, &buf)
			}
		})
	}
}

type cancelJSON struct{ cancel context.CancelFunc }

func (v cancelJSON) MarshalJSON() ([]byte, error) {
	v.cancel()
	return nil, errors.New("private-encode")
}

func TestStatusErrorResponseDoesNotRetry(t *testing.T) {
	w := &responseProbe{headers: make(http.Header), err: io.ErrClosedPipe}
	var logs bytes.Buffer
	r := httptest.NewRequest("GET", "/private", nil)
	RespondError(w, r, slog.New(slog.NewJSONHandler(&logs, nil)), 500, "INTERNAL_ERROR", "Status unavailable")
	if len(w.codes) != 1 || w.codes[0] != 500 || len(w.bodies) != 1 || strings.Count(logs.String(), "http.response.write_failed") != 1 {
		t.Fatalf("unexpected response attempts or log: %v %s", w.codes, &logs)
	}
}
