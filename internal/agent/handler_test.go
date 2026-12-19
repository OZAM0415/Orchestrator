package agent

import (
	"bytes"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

func testStatusHandler(t *testing.T, mode httpauth.Mode, token string, provider *StatusProvider, remote bool) http.Handler {
	t.Helper()
	in, err := httpauth.NewInbound(mode, token)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(in, provider, slog.New(slog.DiscardHandler), remote)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func request(t *testing.T, handler http.Handler, method, path, authorization string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(method, path, nil)
	if authorization != "" {
		req.Header.Set("Authorization", authorization)
	}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	return rec
}

func TestHealthDoesNotRequireStatusOrAuthentication(t *testing.T) {
	source := &testSource{availability: Availability{SlotsAvailable: 1}}
	provider := newTestProvider(t, source)
	local := testStatusHandler(t, httpauth.None, "", provider, false)
	bearer := testStatusHandler(t, httpauth.Bearer, "service-token", provider, false)
	for _, handler := range []http.Handler{local, bearer} {
		rec := request(t, handler, "GET", "/healthz", "")
		if rec.Code != http.StatusOK || strings.TrimSpace(rec.Body.String()) != `{"status":"ok"}` {
			t.Errorf("health response = %d %q", rec.Code, rec.Body)
		}
	}
	if source.reads.Load() != 0 {
		t.Error("health request sampled executor availability")
	}
	rec := request(t, local, "GET", "http://localhost:8091/v1/status", "")
	got, err := agentapi.DecodeStatus(rec.Body.Bytes())
	want := agentapi.Status{AgentInstanceID: provider.id, SlotsTotal: 1, SlotsAvailable: 1, Reason: "NOT_READY"}
	if err != nil || got != want || rec.Code != http.StatusOK || rec.Header().Get("Cache-Control") != "no-store" || source.reads.Load() != 1 {
		t.Errorf("unexpected unauthenticated status response %d: %s", rec.Code, rec.Body.String())
	}
}

func TestStatusNoneRejectsUnexpectedRequestsBeforeSampling(t *testing.T) {
	source := &testSource{availability: Availability{SlotsAvailable: 1}}
	provider := newTestProvider(t, source)
	local := testStatusHandler(t, httpauth.None, "", provider, false)
	for _, tt := range []struct{ path, auth, code string }{
		{"http://localhost/v1/status", "Bearer secret-marker", "UNEXPECTED_AUTHORIZATION"},
		{"http://agent:8091/v1/status", "", "INVALID_HOST"},
	} {
		rec := request(t, local, "GET", tt.path, tt.auth)
		if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), tt.code) ||
			strings.Contains(rec.Body.String(), "secret-marker") || rec.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("unsafe rejection: %d %s", rec.Code, rec.Body.String())
		}
	}
	if source.reads.Load() != 0 {
		t.Error("rejected request sampled executor availability")
	}
	remote := testStatusHandler(t, httpauth.None, "", provider, true)
	if rec := request(t, remote, "GET", "http://agent:8091/v1/status", ""); rec.Code != http.StatusOK || source.reads.Load() != 1 {
		t.Errorf("explicit remote listener rejected Agent hostname: %d", rec.Code)
	}
}

func TestStatusRejectsRequestsBeforeReadingAvailability(t *testing.T) {
	source := &testSource{}
	handler := testStatusHandler(t, httpauth.Bearer, "service-token", newTestProvider(t, source), false)
	req := httptest.NewRequest("GET", "/v1/status", nil)
	req.Header.Add("Authorization", "Bearer service-token")
	req.Header.Add("Authorization", "Bearer service-token")
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Errorf("duplicate credentials returned %d", rec.Code)
	}
	for _, tt := range []struct {
		method, path, auth string
		want               int
	}{
		{"GET", "/v1/status", "", http.StatusUnauthorized},
		{"GET", "/v1/status", "Bearer manager-token", http.StatusUnauthorized},
		{"HEAD", "/v1/status", "", http.StatusUnauthorized},
		{"POST", "/v1/status", "Bearer service-token", http.StatusMethodNotAllowed},
		{"POST", "/healthz", "", http.StatusMethodNotAllowed},
	} {
		rec := request(t, handler, tt.method, tt.path, tt.auth)
		if rec.Code != tt.want {
			t.Errorf("%s %s returned %d, want %d", tt.method, tt.path, rec.Code, tt.want)
		}
	}
	if source.reads.Load() != 0 {
		t.Error("rejected request sampled executor availability")
	}
}

func TestStatusReturnsAuthenticatedSnapshot(t *testing.T) {
	source := &testSource{availability: Availability{ExecutorReady: true}}
	handler := testStatusHandler(t, httpauth.Bearer, "service-token", newTestProvider(t, source), false)
	for _, method := range []string{"GET", "HEAD"} {
		rec := request(t, handler, method, "/v1/status", "Bearer service-token")
		if rec.Code != http.StatusOK || rec.Header().Get("Content-Type") != "application/json" ||
			rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s status = %d, headers = %v", method, rec.Code, rec.Header())
		}
		if method == "GET" {
			got, err := agentapi.DecodeStatus(rec.Body.Bytes())
			if err != nil || got.Reason != "BUSY" || strings.Contains(rec.Body.String(), "service-token") {
				t.Fatalf("expected safe busy status, got %+v, %v", got, err)
			}
		}
	}
	if reads := source.reads.Load(); reads != 2 {
		t.Errorf("got %d snapshots for GET and HEAD, want 2", reads)
	}
}

func TestStatusNeedsProviderAndPolicy(t *testing.T) {
	in, err := httpauth.NewInbound(httpauth.Bearer, "service-token")
	if err != nil {
		t.Fatal(err)
	}
	if handler, err := NewHandler(in, nil, slog.Default(), false); err == nil || handler != nil {
		t.Error("nil provider accepted")
	}
	if handler, err := NewHandler(in, newTestProvider(t, nil), nil, false); err == nil || handler != nil {
		t.Error("nil logger accepted")
	}
	if handler, err := NewHandler(httpauth.Inbound{}, newTestProvider(t, nil), slog.Default(), false); err == nil || handler != nil {
		t.Error("zero policy accepted")
	}
}

func TestInvalidProviderReturnsSafeError(t *testing.T) {
	invalid := newTestProvider(t, &testSource{availability: Availability{SlotsAvailable: 2}})
	in, err := httpauth.NewInbound(httpauth.Bearer, "service-token")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	handler, err := NewHandler(in, invalid, slog.New(slog.NewJSONHandler(&logs, nil)), false)
	if err != nil {
		t.Fatal(err)
	}
	rec := request(t, handler, "GET", "/v1/status?private-marker", "Bearer service-token")
	var response struct {
		Error struct{ Code string }
	}
	if rec.Code != http.StatusInternalServerError || rec.Header().Get("Content-Type") != "application/json" ||
		json.Unmarshal(rec.Body.Bytes(), &response) != nil || response.Error.Code != "INTERNAL_ERROR" ||
		strings.Contains(rec.Body.String(), "service-token") || strings.Contains(rec.Body.String(), "slot") {
		t.Errorf("expected safe JSON error, status = %d", rec.Code)
	}
	var entry struct{ Level, Event, Route string }
	if json.Unmarshal(logs.Bytes(), &entry) != nil || entry.Level != "ERROR" || entry.Event != "status.failed" ||
		entry.Route != "/v1/status" || strings.Contains(logs.String(), "service-token") ||
		strings.Contains(logs.String(), "private-marker") || strings.Contains(logs.String(), "slot") {
		t.Errorf("expected one safe diagnostic: %s", &logs)
	}
}
