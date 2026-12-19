package manager

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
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

func TestWorkersRejectsInvalidFailureContracts(t *testing.T) {
	var missing *AgentError
	var nilURL *url.Error
	valid := &AgentError{Code: agentTimeout}
	other := errors.New("private-marker")
	for _, tt := range []struct {
		name string
		err  error
	}{
		{"empty code", &AgentError{}},
		{"unlisted code", &AgentError{Code: "private-marker"}},
		{"contradictory reachability", &AgentError{Code: agentAuthFailed}},
		{"mixed failures", errors.Join(valid, other)},
		{"reversed mix", errors.Join(other, valid)},
		{"wrapped join", fmt.Errorf("query: %w", errors.Join(valid, other))},
		{"typed nil", missing},
		{"wrapped typed nil", fmt.Errorf("query: %w", missing)},
		{"typed nil transport", nilURL},
		{"wrapped typed nil transport", fmt.Errorf("query: %w", nilURL)},
		{"joined typed nil transport", errors.Join(nilURL, valid)},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var logs bytes.Buffer
			client := statusFunc(func(context.Context) (agentapi.Status, error) { return agentapi.Status{}, tt.err })
			h := testWorkersHandler(t, httpauth.None, "", client, slog.New(slog.NewJSONHandler(&logs, nil)), false)
			w := httptest.NewRecorder()
			h.ServeHTTP(w, httptest.NewRequest("GET", "http://localhost/v1/workers", nil))
			if w.Code != 500 || w.Body.String() != `{"error":{"code":"INTERNAL_ERROR","message":"Workers unavailable"}}`+"\n" {
				t.Errorf("unexpected response: %d %q", w.Code, w.Body)
			}
			if strings.Contains(logs.String(), "private-marker") || !strings.Contains(logs.String(), `"event":"workers.failed"`) || strings.Count(logs.String(), "\n") != 1 {
				t.Errorf("unexpected failure log: %s", &logs)
			}
		})
	}
}

func TestWorkersCancellationKeepsIndependentFailures(t *testing.T) {
	local := errors.New("private-local")
	var nilURL *url.Error
	for _, tt := range []struct {
		name  string
		err   error
		event string
	}{
		{"success", nil, ""},
		{"canceled", context.Canceled, ""},
		{"wrapped cancellation", fmt.Errorf("status: %w", context.Canceled), ""},
		{"transport cancellation", &AgentError{Code: agentUnreachable, cause: context.Canceled}, ""},
		{"local failure", local, "workers.failed"},
		{"typed nil transport", nilURL, "workers.failed"},
		{"joined cancellation", errors.Join(context.Canceled, local), "workers.failed"},
		{"invalid classification", &AgentError{Code: "private-marker", cause: context.Canceled}, "workers.failed"},
		{"independent timeout", &AgentError{Code: agentTimeout, cause: context.DeadlineExceeded}, "agent.status.failed"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var logs bytes.Buffer
			client := statusFunc(func(context.Context) (agentapi.Status, error) {
				cancel()
				return agentapi.Status{}, tt.err
			})
			h := testWorkersHandler(t, httpauth.None, "", client, slog.New(slog.NewJSONHandler(&logs, nil)), false)
			w := httptest.NewRecorder()
			w.Code = 0
			h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "http://localhost/v1/workers?private-query", nil))
			if w.Code != 0 || w.Body.Len() != 0 {
				t.Fatalf("wrote a response after cancellation: %d %q", w.Code, w.Body)
			}
			if tt.event == "" && logs.Len() != 0 || tt.event != "" && (strings.Count(logs.String(), "\n") != 1 ||
				!strings.Contains(logs.String(), tt.event) || strings.Contains(logs.String(), "private-")) {
				t.Errorf("unexpected log: %s", &logs)
			}
		})
	}
}

func TestWorkersDeadlineOwnership(t *testing.T) {
	for _, expired := range []bool{true, false} {
		ctx := t.Context()
		if expired {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, 0)
			cancel()
		}
		var logs bytes.Buffer
		client := statusFunc(func(context.Context) (agentapi.Status, error) {
			return agentapi.Status{}, &AgentError{Code: agentTimeout, cause: context.DeadlineExceeded}
		})
		h := testWorkersHandler(t, httpauth.None, "", client, slog.New(slog.NewJSONHandler(&logs, nil)), false)
		w := httptest.NewRecorder()
		w.Code = 0
		h.ServeHTTP(w, httptest.NewRequestWithContext(ctx, "GET", "http://localhost/v1/workers", nil))
		if expired {
			if w.Code != 0 || w.Body.Len() != 0 || logs.Len() != 0 {
				t.Fatalf("reported caller deadline as Agent failure: %d %s %s", w.Code, w.Body, &logs)
			}
		} else if w.Code != 200 || !strings.Contains(w.Body.String(), "AGENT_TIMEOUT") ||
			!strings.Contains(logs.String(), `"level":"WARN"`) || strings.Count(logs.String(), "\n") != 1 {
			t.Fatalf("missing Agent timeout: %d %s %s", w.Code, w.Body, &logs)
		}
	}
}
