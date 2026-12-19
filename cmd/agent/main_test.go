package main

import (
	"encoding/json"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/agent"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

func healthRouter(t *testing.T) http.Handler {
	t.Helper()
	in, err := httpauth.NewInbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	provider, err := agent.NewStatusProvider(nil)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := agent.NewHandler(in, provider, slog.New(slog.DiscardHandler), false)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestHealthz(t *testing.T) {
	recorder := httptest.NewRecorder()
	healthRouter(t).ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/healthz", nil))

	if recorder.Code != http.StatusOK {
		t.Fatalf("GET /healthz returned %d, want %d", recorder.Code, http.StatusOK)
	}
	if got := recorder.Header().Get("Content-Type"); got != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", got)
	}
	var body map[string]string
	if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if got := body["status"]; got != "ok" {
		t.Errorf("health status = %q, want ok", got)
	}
}

func TestHealthzRejectsPost(t *testing.T) {
	recorder := httptest.NewRecorder()
	healthRouter(t).ServeHTTP(recorder, httptest.NewRequest(http.MethodPost, "/healthz", nil))

	if recorder.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST /healthz returned %d, want %d", recorder.Code, http.StatusMethodNotAllowed)
	}
}
