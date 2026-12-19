package manager_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/agent"
	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/manager"
)

const (
	managerToken = "test-manager-token"
	agentToken   = "test-agent-token"
)

type availabilityFunc func() agent.Availability

func (f availabilityFunc) Snapshot() agent.Availability { return f() }

func integrationInbound(t *testing.T, mode httpauth.Mode, token string) httpauth.Inbound {
	t.Helper()
	in, err := httpauth.NewInbound(mode, token)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func integrationAgent(t *testing.T, mode httpauth.Mode, provider *agent.StatusProvider, remote bool) http.Handler {
	t.Helper()
	token := ""
	if mode == httpauth.Bearer {
		token = agentToken
	}
	handler, err := agent.NewHandler(integrationInbound(t, mode, token), provider, slog.New(slog.DiscardHandler), remote)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func integrationManager(t *testing.T, endpoint string, mode httpauth.Mode, token string, remote bool) *httptest.Server {
	t.Helper()
	inToken := ""
	if mode == httpauth.Bearer {
		inToken = managerToken
	}
	out, err := httpauth.NewOutbound(mode, token)
	if err != nil {
		t.Fatal(err)
	}
	client, err := manager.NewAgentClient(endpoint, 30*time.Second, out, mode == httpauth.Bearer || remote)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	handler, err := manager.NewHandler(integrationInbound(t, mode, inToken), client, slog.New(slog.DiscardHandler), remote)
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	return server
}

func request(t *testing.T, srv *httptest.Server, method, path, token string, want int) []byte {
	t.Helper()
	return integrationRequest(t, srv, method, path, token, "", want)
}

func integrationRequest(t *testing.T, srv *httptest.Server, method, path, token, host string, want int) []byte {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, srv.URL+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	if host != "" {
		req.Host = host
	}
	req.Header.Set("Cookie", "private=client-only")
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != want {
		t.Fatalf("%s %s returned %d, want %d", method, path, resp.StatusCode, want)
	}
	if method == "HEAD" && len(body) != 0 {
		t.Fatalf("HEAD %s returned %d body bytes", path, len(body))
	}
	var cache, challenge []string
	if want == http.StatusMethodNotAllowed {
		if resp.Header.Get("Allow") != "GET, HEAD" {
			t.Errorf("unexpected Allow for %s %s", method, path)
		}
	} else {
		if !slices.Equal(resp.Header.Values("Content-Type"), []string{"application/json"}) {
			t.Errorf("expected one JSON Content-Type for %s %s (%d)", method, path, want)
		}
		if path != "/healthz" {
			cache = []string{"no-store"}
		} else if method == "GET" && string(body) != `{"status":"ok"}`+"\n" {
			t.Error("unexpected health response")
		}
		if want == http.StatusUnauthorized {
			challenge = []string{"Bearer"}
		}
	}
	if !slices.Equal(resp.Header.Values("Cache-Control"), cache) ||
		!slices.Equal(resp.Header.Values("WWW-Authenticate"), challenge) {
		t.Errorf("unexpected cache policy or authentication challenge for %s %s (%d)", method, path, want)
	}
	return body
}

func getWorker(t *testing.T, srv *httptest.Server) map[string]json.RawMessage {
	t.Helper()
	body := request(t, srv, "GET", "/v1/workers", managerToken, http.StatusOK)
	return integrationWorker(t, body)
}

func integrationWorker(t *testing.T, body []byte) map[string]json.RawMessage {
	t.Helper()
	var response struct {
		Workers []map[string]json.RawMessage `json:"workers"`
	}
	if err := json.Unmarshal(body, &response); err != nil || len(response.Workers) != 1 {
		t.Fatalf("expected one worker, got %d, decode error %v", len(response.Workers), err)
	}
	return response.Workers[0]
}

func TestWorkersAuthenticationModes(t *testing.T) {
	for _, tt := range []struct {
		managerMode, agentMode httpauth.Mode
		caller, outgoing       string
		wantError              string
	}{
		{httpauth.None, httpauth.None, "", "", ""},
		{httpauth.Bearer, httpauth.Bearer, managerToken, agentToken, ""},
		{httpauth.None, httpauth.Bearer, "", "", `"AGENT_AUTH_FAILED"`},
		{httpauth.Bearer, httpauth.None, managerToken, agentToken, `"AGENT_HTTP_ERROR"`},
	} {
		t.Run(string(tt.managerMode)+"-to-"+string(tt.agentMode), func(t *testing.T) {
			var calls, reads atomic.Int32
			provider, err := agent.NewStatusProvider(availabilityFunc(func() agent.Availability {
				reads.Add(1)
				return agent.Availability{SlotsAvailable: 1}
			}))
			if err != nil {
				t.Fatal(err)
			}
			handler := integrationAgent(t, tt.agentMode, provider, false)
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if r.Method != "GET" || r.RequestURI != "/v1/status" || r.Header.Get("Cookie") != "" {
					t.Error("expected a fresh status request without caller data")
				}
				credentials := r.Header.Values("Authorization")
				if tt.outgoing == "" {
					if len(credentials) != 0 {
						t.Error("none must not send credentials")
					}
				} else if len(credentials) != 1 || credentials[0] != "Bearer "+agentToken {
					t.Error("expected only the Agent credential")
				}
				handler.ServeHTTP(w, r)
			}))
			t.Cleanup(upstream.Close)
			srv := integrationManager(t, upstream.URL, tt.managerMode, tt.outgoing, false)
			request(t, srv, "GET", "/healthz", "", http.StatusOK)
			if tt.managerMode == httpauth.None {
				body := request(t, srv, "GET", "/v1/workers", managerToken, http.StatusBadRequest)
				integrationCheckCode(t, body, "UNEXPECTED_AUTHORIZATION")
			} else {
				body := request(t, srv, "GET", "/v1/workers", "", http.StatusUnauthorized)
				integrationCheckCode(t, body, "UNAUTHORIZED")
			}
			if calls.Load() != 0 {
				t.Fatal("health or rejected request called the Agent")
			}
			worker := integrationWorker(t, request(t, srv, "GET", "/v1/workers?client=only", tt.caller, http.StatusOK))
			if calls.Load() != 1 || string(worker["reachable"]) != "true" || string(worker["error_code"]) != tt.wantError {
				t.Fatalf("calls=%d reachable=%s error_code=%s", calls.Load(), worker["reachable"], worker["error_code"])
			}
			if tt.wantError != "" {
				if reads.Load() != 0 || string(worker["status"]) != "null" {
					t.Error("rejected Agent request exposed status or read availability")
				}
				return
			}
			got, err := agentapi.DecodeStatus(worker["status"])
			if err != nil || got.AgentInstanceID == "" || got.ExecutorReady || got.Accepting ||
				got.SlotsTotal != 1 || got.SlotsAvailable != 1 || got.Reason != "NOT_READY" || reads.Load() != 1 {
				t.Errorf("expected one disconnected Agent snapshot, got %+v, reads=%d, err=%v", got, reads.Load(), err)
			}
		})
	}
}

func integrationCheckCode(t *testing.T, body []byte, want string) {
	t.Helper()
	var result struct{ Error struct{ Code string } }
	if err := json.Unmarshal(body, &result); err != nil || result.Error.Code != want {
		t.Fatalf("error code = %q, want %q (decode error %v)", result.Error.Code, want, err)
	}
}

func TestUnauthenticatedStatusHost(t *testing.T) {
	for _, tt := range []struct {
		name   string
		remote bool
	}{
		{"loopback", false},
		{"distributed", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var reads atomic.Int32
			provider, err := agent.NewStatusProvider(availabilityFunc(func() agent.Availability {
				reads.Add(1)
				return agent.Availability{SlotsAvailable: 1}
			}))
			if err != nil {
				t.Fatal(err)
			}
			upstream := httptest.NewServer(integrationAgent(t, httpauth.None, provider, tt.remote))
			t.Cleanup(upstream.Close)
			srv := integrationManager(t, upstream.URL, httpauth.None, "", tt.remote)
			for _, api := range []struct {
				server     *httptest.Server
				path, host string
			}{
				{upstream, "/v1/status", "agent:8091"},
				{srv, "/v1/workers", "manager:8080"},
			} {
				before := reads.Load()
				integrationRequest(t, api.server, "GET", "/healthz", "", api.host, http.StatusOK)
				integrationRequest(t, api.server, "HEAD", "/healthz", agentToken, api.host, http.StatusOK)
				request(t, api.server, "POST", api.path, "", http.StatusMethodNotAllowed)
				rejected := request(t, api.server, "GET", api.path, agentToken, http.StatusBadRequest)
				integrationCheckCode(t, rejected, "UNEXPECTED_AUTHORIZATION")
				if string(rejected) != `{"error":{"code":"UNEXPECTED_AUTHORIZATION","message":"Unexpected authorization header"}}`+"\n" {
					t.Errorf("unexpected authorization rejection for %s", api.path)
				}
				request(t, api.server, "HEAD", api.path, agentToken, http.StatusBadRequest)
				if !tt.remote {
					body := integrationRequest(t, api.server, "GET", api.path, "", api.host, http.StatusBadRequest)
					integrationCheckCode(t, body, "INVALID_HOST")
					// Host rejection takes precedence over unexpected credentials.
					body = integrationRequest(t, api.server, "GET", api.path, agentToken, api.host, http.StatusBadRequest)
					if string(body) != `{"error":{"code":"INVALID_HOST","message":"Loopback host required"}}`+"\n" {
						t.Errorf("wrong rejection for %s with invalid Host and Authorization", api.path)
					}
					integrationRequest(t, api.server, "HEAD", api.path, agentToken, api.host, http.StatusBadRequest)
					api.host = "localhost:8080"
				}
				if reads.Load() != before {
					t.Fatal("health check or invalid request reached the status provider")
				}
				integrationRequest(t, api.server, "GET", api.path, "", api.host, http.StatusOK)
				integrationRequest(t, api.server, "HEAD", api.path, "", "[::1]:8091", http.StatusOK)
				if reads.Load() != before+2 {
					t.Fatal("valid GET and HEAD must each read status once")
				}
			}
		})
	}
}

type failedStatusClient struct{ calls atomic.Int32 }

func (c *failedStatusClient) Status(context.Context) (agentapi.Status, error) {
	c.calls.Add(1)
	return agentapi.Status{}, errors.New("private-local-failure")
}

func TestStatusFailureResponses(t *testing.T) {
	var reads atomic.Int32
	provider, err := agent.NewStatusProvider(availabilityFunc(func() agent.Availability {
		reads.Add(1)
		return agent.Availability{SlotsAvailable: 2}
	}))
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(integrationAgent(t, httpauth.Bearer, provider, false))
	t.Cleanup(upstream.Close)
	client := &failedStatusClient{}
	handler, err := manager.NewHandler(integrationInbound(t, httpauth.Bearer, managerToken), client, slog.New(slog.DiscardHandler), false)
	if err != nil {
		t.Fatal(err)
	}
	local := httptest.NewServer(handler)
	t.Cleanup(local.Close)
	for _, api := range []struct {
		server            *httptest.Server
		path, token, want string
		calls             *atomic.Int32
	}{
		{upstream, "/v1/status", agentToken, `{"error":{"code":"INTERNAL_ERROR","message":"Status unavailable"}}`, &reads},
		{local, "/v1/workers", managerToken, `{"error":{"code":"INTERNAL_ERROR","message":"Workers unavailable"}}`, &client.calls},
	} {
		for _, method := range []string{"GET", "HEAD"} {
			request(t, api.server, method, "/healthz", "", http.StatusOK)
			body := request(t, api.server, method, api.path, "", http.StatusUnauthorized)
			if method == "GET" && string(body) != `{"error":{"code":"UNAUTHORIZED","message":"Authentication required"}}`+"\n" {
				t.Errorf("unexpected 401 body for %s", api.path)
			}
		}
		if api.calls.Load() != 0 {
			t.Fatalf("health or authentication failure reached %s status source", api.path)
		}
		body := request(t, api.server, "GET", api.path, api.token, http.StatusInternalServerError)
		if string(body) != api.want+"\n" {
			t.Errorf("unexpected 500 body for %s", api.path)
		}
		request(t, api.server, "HEAD", api.path, api.token, http.StatusInternalServerError)
		if api.calls.Load() != 2 {
			t.Fatalf("expected one call per authorized GET and HEAD for %s", api.path)
		}
	}

	// The same Agent failure is a worker observation on the Manager side.
	srv := integrationManager(t, upstream.URL, httpauth.Bearer, agentToken, false)
	before := reads.Load()
	body := request(t, srv, "GET", "/v1/workers", managerToken, http.StatusOK)
	if string(body) != `{"workers":[{"reachable":true,"status":null,"error_code":"AGENT_HTTP_ERROR"}]}`+"\n" || reads.Load() != before+1 {
		t.Error("expected a single Agent call and a reachable worker HTTP error")
	}
}

func TestWorkersTracksLiveAgent(t *testing.T) {
	var current atomic.Value
	current.Store(agent.Availability{SlotsAvailable: 1})
	provider, err := agent.NewStatusProvider(availabilityFunc(func() agent.Availability {
		return current.Load().(agent.Availability)
	}))
	if err != nil {
		t.Fatal(err)
	}
	first, err := provider.Status()
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(integrationAgent(t, httpauth.Bearer, provider, false))
	t.Cleanup(upstream.Close)
	srv := integrationManager(t, upstream.URL, httpauth.Bearer, agentToken, false)

	request(t, upstream, "GET", "/healthz", "", http.StatusOK)
	for _, tt := range []struct {
		ready     bool
		slots     int
		accepting bool
		reason    agentapi.StatusReason
	}{
		{false, 1, false, "NOT_READY"},
		{true, 1, true, "READY"},
		{true, 0, false, "BUSY"},
	} {
		current.Store(agent.Availability{ExecutorReady: tt.ready, SlotsAvailable: tt.slots})
		worker := getWorker(t, srv)
		got, err := agentapi.DecodeStatus(worker["status"])
		want := agentapi.Status{
			AgentInstanceID: first.AgentInstanceID, ExecutorReady: tt.ready,
			SlotsTotal: 1, SlotsAvailable: tt.slots, Accepting: tt.accepting, Reason: tt.reason,
		}
		if err != nil || got != want || string(worker["reachable"]) != "true" || worker["error_code"] != nil {
			t.Fatalf("expected reachable %s worker without error, got %+v, decode error %v", tt.reason, got, err)
		}
	}
	request(t, upstream, "HEAD", "/v1/status", agentToken, http.StatusOK)
	request(t, srv, "HEAD", "/v1/workers", managerToken, http.StatusOK)

	upstream.Close()
	worker := getWorker(t, srv)
	if string(worker["reachable"]) != "false" || string(worker["status"]) != "null" ||
		string(worker["error_code"]) != `"AGENT_UNREACHABLE"` {
		t.Error("stopped Agent must be unreachable without a cached status")
	}
}

func TestConcurrentWorkersQueries(t *testing.T) {
	provider, err := agent.NewStatusProvider(nil)
	if err != nil {
		t.Fatal(err)
	}
	first, err := provider.Status()
	if err != nil {
		t.Fatal(err)
	}
	upstream := httptest.NewServer(integrationAgent(t, httpauth.Bearer, provider, false))
	t.Cleanup(upstream.Close)
	srv := integrationManager(t, upstream.URL, httpauth.Bearer, agentToken, false)
	for range 12 {
		t.Run("disconnected", func(t *testing.T) {
			t.Parallel()
			worker := getWorker(t, srv)
			var status agentapi.Status
			if err := json.Unmarshal(worker["status"], &status); err != nil || status != first || status.Reason != "NOT_READY" || status.SlotsAvailable != 1 || status.Accepting {
				t.Errorf("unexpected concurrent status: %+v, %v", status, err)
			}
		})
	}
}

func TestWorkersSeparatesCredentials(t *testing.T) {
	var calls, reads atomic.Int32
	provider, err := agent.NewStatusProvider(availabilityFunc(func() agent.Availability {
		reads.Add(1)
		return agent.Availability{SlotsAvailable: 1}
	}))
	if err != nil {
		t.Fatal(err)
	}
	handler := integrationAgent(t, httpauth.Bearer, provider, false)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		handler.ServeHTTP(w, r)
	}))
	t.Cleanup(upstream.Close)
	srv := integrationManager(t, upstream.URL, httpauth.Bearer, agentToken, false)
	for _, token := range []string{"", agentToken} {
		request(t, srv, "GET", "/v1/workers", token, http.StatusUnauthorized)
	}
	if calls.Load() != 0 {
		t.Fatal("Manager called Agent before authenticating the caller")
	}

	misconfigured := integrationManager(t, upstream.URL, httpauth.Bearer, "stale-agent-token", false)
	worker := getWorker(t, misconfigured)
	if string(worker["reachable"]) != "true" || string(worker["status"]) != "null" ||
		string(worker["error_code"]) != `"AGENT_AUTH_FAILED"` {
		t.Error("Agent rejection must be a reachable worker authentication failure")
	}
	if calls.Load() != 1 || reads.Load() != 0 {
		t.Errorf("got %d Agent calls and %d snapshots, want 1 and 0", calls.Load(), reads.Load())
	}
}

func TestWorkersPropagatesClientCancellationToAgent(t *testing.T) {
	reached := make(chan struct{})
	canceled := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(reached)
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-t.Context().Done():
		}
	}))
	t.Cleanup(upstream.Close)
	srv := integrationManager(t, upstream.URL, httpauth.Bearer, agentToken, false)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.URL+"/v1/workers", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+managerToken)
	done := make(chan error, 1)
	go func() {
		resp, err := srv.Client().Do(req)
		if resp != nil {
			resp.Body.Close()
		}
		done <- err
	}()

	// The Agent client deadline must outlive this guard so it cannot mask a lost cancellation.
	guard := time.After(5 * time.Second)
	select {
	case <-reached:
		cancel()
	case err := <-done:
		t.Fatalf("request finished before reaching Agent: %v", err)
	case <-guard:
		t.Fatal("request did not reach Agent")
	}
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("client returned %v, want context.Canceled", err)
		}
	case <-guard:
		t.Fatal("client did not return after cancellation")
	}
	select {
	case <-canceled:
	case <-guard:
		t.Fatal("Manager did not cancel the in-flight Agent request")
	}
}
