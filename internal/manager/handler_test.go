package manager

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

type statusFunc func(context.Context) (agentapi.Status, error)

func (f statusFunc) Status(ctx context.Context) (agentapi.Status, error) { return f(ctx) }

func testWorkersHandler(t *testing.T, mode httpauth.Mode, token string, client StatusClient, logger *slog.Logger, remote bool) http.Handler {
	t.Helper()
	in, err := httpauth.NewInbound(mode, token)
	if err != nil {
		t.Fatal(err)
	}
	handler, err := NewHandler(in, client, logger, remote)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestWorkersNeedsPolicyClientAndLogger(t *testing.T) {
	in, err := httpauth.NewInbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	client := statusFunc(func(context.Context) (agentapi.Status, error) {
		t.Fatal("unexpected Agent call")
		return agentapi.Status{}, nil
	})
	for _, tt := range []struct {
		in     httpauth.Inbound
		client StatusClient
		logger *slog.Logger
	}{
		{httpauth.Inbound{}, client, slog.Default()},
		{in, nil, slog.Default()},
		{in, client, nil},
	} {
		if handler, err := NewHandler(tt.in, tt.client, tt.logger, false); err == nil || handler != nil {
			t.Error("accepted incomplete workers configuration")
		}
	}
}

func TestWorkersWithoutCredentials(t *testing.T) {
	for _, tt := range []struct {
		url    string
		remote bool
	}{
		{"http://127.0.0.1:8080/v1/workers", false},
		{"http://manager:8080/v1/workers", true},
	} {
		calls := 0
		client := statusFunc(func(context.Context) (agentapi.Status, error) {
			calls++
			return agentapi.Status{AgentInstanceID: "agent-example-01", SlotsTotal: 1, SlotsAvailable: 1, Reason: "NOT_READY"}, nil
		})
		handler := testWorkersHandler(t, httpauth.None, "", client, slog.Default(), tt.remote)
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, httptest.NewRequest("GET", tt.url, nil))
		const want = `{"workers":[{"reachable":true,"status":` + statusJSON + `}]}`
		if calls != 1 || w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != want || w.Header().Get("Cache-Control") != "no-store" {
			t.Errorf("%s: calls=%d status=%d body=%s", tt.url, calls, w.Code, w.Body.String())
		}
	}
}

func TestWorkersAccess(t *testing.T) {
	client := statusFunc(func(context.Context) (agentapi.Status, error) {
		t.Fatal("unexpected Agent call")
		return agentapi.Status{}, nil
	})
	for _, tt := range []struct {
		token, method, path string
		headers             []string
		code                int
	}{
		{"", "GET", "/healthz", nil, 200},
		{"", "GET", "http://localhost/v1/workers", []string{"Bearer manager"}, 400},
		{"", "GET", "http://manager:8080/v1/workers", nil, 400},
		{"manager", "GET", "/healthz", nil, 200},
		{"manager", "GET", "/v1/workers", nil, 401},
		{"manager", "HEAD", "/v1/workers", []string{"Bearer invalid"}, 401},
		{"manager", "GET", "/v1/workers", []string{"Bearer manager", "Bearer manager"}, 401},
		{"manager", "POST", "/v1/workers", []string{"Bearer manager"}, 405},
	} {
		r := httptest.NewRequest(tt.method, tt.path, nil)
		for _, v := range tt.headers {
			r.Header.Add("Authorization", v)
		}
		w := httptest.NewRecorder()
		mode := httpauth.Bearer
		if tt.token == "" {
			mode = httpauth.None
		}
		testWorkersHandler(t, mode, tt.token, client, slog.Default(), false).ServeHTTP(w, r)
		if w.Code != tt.code {
			t.Errorf("%s %s: got %d, want %d", tt.method, tt.path, w.Code, tt.code)
		}
	}
}

func TestWorkersFailureBoundary(t *testing.T) {
	cause := errors.New("secret-upstream-body")
	for _, tt := range []struct {
		name string
		err  error
		code int
		want string
	}{
		{"timeout before headers", &AgentError{Code: agentTimeout, cause: cause}, 200, `{"workers":[{"reachable":false,"status":null,"error_code":"AGENT_TIMEOUT"}]}`},
		{"timeout after headers", &AgentError{Code: agentTimeout, Reachable: true, cause: cause}, 200, `{"workers":[{"reachable":true,"status":null,"error_code":"AGENT_TIMEOUT"}]}`},
		{"local failure", cause, 500, `{"error":{"code":"INTERNAL_ERROR","message":"Workers unavailable"}}`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			client := statusFunc(func(context.Context) (agentapi.Status, error) { return agentapi.Status{}, tt.err })
			handler := testWorkersHandler(t, httpauth.Bearer, "secret-manager", client, slog.New(slog.NewJSONHandler(&logs, nil)), false)
			r := httptest.NewRequest("GET", "/v1/workers", nil)
			r.Header.Set("Authorization", "Bearer secret-manager")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != tt.code || w.Header().Get("Content-Type") != "application/json" || strings.TrimSpace(w.Body.String()) != tt.want {
				t.Error("unexpected status, content type or response")
			}
			if strings.Contains(logs.String(), "secret-") || strings.Count(logs.String(), "\n") != 1 {
				t.Error("unsafe or duplicate failure log")
			}
		})
	}
}
