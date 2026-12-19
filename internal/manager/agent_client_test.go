package manager

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"testing/iotest"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

const statusJSON = `{"agent_instance_id":"agent-example-01","executor_ready":false,"slots_total":1,"slots_available":1,"accepting":false,"reason":"NOT_READY"}`

func clientBearer(t *testing.T) httpauth.Outbound {
	t.Helper()
	out, err := httpauth.NewOutbound(httpauth.Bearer, "agent-token")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestAgentEndpointPolicy(t *testing.T) {
	none, err := httpauth.NewOutbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	bearer := clientBearer(t)
	for _, tt := range []struct {
		origin   string
		out      httpauth.Outbound
		explicit bool
		wantHost string
		remote   bool
	}{
		{"http://127.0.0.1", none, false, "127.0.0.1:80", false},
		{"http://localhost:8091", none, false, "127.0.0.1:8091", false},
		{"http://LOCALHOST", bearer, true, "127.0.0.1:80", false},
		{"http://[::1]", none, false, "[::1]:80", false},
		{"https://127.0.0.1", none, false, "127.0.0.1", false},
		{"https://localhost", none, false, "", false},
		{"https://localhost", none, true, "localhost", true},
		{"http://agent:8091", none, false, "", false},
		{"http://agent:8091", none, true, "agent:8091", true},
		{"https://agent", none, false, "", false},
		{"https://agent", none, true, "agent", true},
		{"https://agent", bearer, true, "agent", true},
		{"http://agent", bearer, true, "", false},
		{"http://127.0.0.1", bearer, false, "", false},
		{"http://127.0.0.1", httpauth.Outbound{}, true, "", false},
		{"http://secret-marker@agent", none, true, "", false},
		{"http://agent:8091?secret-marker", none, true, "", false},
	} {
		client, err := NewAgentClient(tt.origin, time.Second, tt.out, tt.explicit)
		if tt.wantHost == "" {
			if err == nil || client != nil || strings.Contains(err.Error(), "secret-marker") {
				t.Errorf("expected safe rejection of %q using %s explicit=%t", tt.origin, tt.out.Mode(), tt.explicit)
			}
			continue
		}
		if err != nil {
			t.Errorf("rejected %s: %v", tt.origin, err)
			continue
		}
		if client.Remote() != tt.remote {
			t.Errorf("%s: remote=%t, want %t", tt.origin, client.Remote(), tt.remote)
		}
		client.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
			if r.URL.Host != tt.wantHost || r.URL.Path != "/v1/status" {
				t.Errorf("unexpected destination %s", r.URL)
			}
			values := r.Header.Values("Authorization")
			if tt.out.Mode() == httpauth.None && len(values) != 0 {
				t.Error("unexpected Authorization in none mode")
			}
			if tt.out.Mode() == httpauth.Bearer && (len(values) != 1 || values[0] != "Bearer agent-token") {
				t.Error("missing or invalid authorization")
			}
			return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(strings.NewReader(statusJSON))}, nil
		})
		if _, err := client.Status(t.Context()); err != nil {
			t.Errorf("%s: %v", tt.origin, err)
		}
	}
}

func TestAgentClientOutboundFailurePreventsSend(t *testing.T) {
	client, err := NewAgentClient("http://localhost", time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	client.out = httpauth.Outbound{}
	client.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
		t.Fatal("sent a request after authentication failed")
		return nil, nil
	})
	var failure *AgentError
	if got, err := client.Status(t.Context()); err == nil || errors.As(err, &failure) || got != (agentapi.Status{}) {
		t.Error("expected a local authentication configuration failure")
	}
}

func TestAgentEndpoint(t *testing.T) {
	for _, base := range []string{"http://127.0.0.1:8091/", "http://localhost:1234", "http://[::1]", "https://agent.example.org:443"} {
		client, err := NewAgentClient(base, time.Second, clientBearer(t), true)
		if err != nil {
			t.Errorf("rejected %q: %v", base, err)
			continue
		}
		client.CloseIdleConnections()
	}
	for _, base := range []string{
		"", "agent:8091", "file:///etc", "http://", "https://:443", "https://agent:",
		"https://agent:0", "https://agent:65536", "http://127.0.0.1:bogus",
		"https://agent/some", "https://agent?", "https://agent#secret-marker",
		"https://secret-marker@agent", "http://agent", "http://0.0.0.0", "http://192.0.2.1",
		"http://localhost.example.org", "http://[::]", "http://127.0.0.1.invalid",
		"http://127.0.0.1/%2F", "http://secret-marker%xx", "https://::1", "https://[invalid]",
	} {
		if _, err := NewAgentClient(base, time.Second, clientBearer(t), true); err == nil || strings.Contains(err.Error(), "secret-marker") {
			t.Errorf("expected safe rejection of %q", base)
		}
	}
	if _, err := httpauth.NewOutbound(httpauth.Bearer, "bad token"); err == nil {
		t.Error("accepted invalid token")
	}
	if _, err := NewAgentClient("https://agent", 0, clientBearer(t), true); err == nil {
		t.Error("accepted 0 timeout")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

type trackingBody struct {
	io.Reader
	closed bool
}

func (b *trackingBody) Close() error { b.closed = true; return nil }

func TestClientValidatesAndClosesResponse(t *testing.T) {
	limit := statusJSON + strings.Repeat(" ", 16*1024-len(statusJSON))
	for _, tt := range []struct {
		name        string
		status      int
		contentType string
		body        string
		code        WorkerErrorCode
	}{
		{"limit", 200, "application/json; charset=utf-8", limit, ""},
		{"too large", 200, "application/json", limit + " ", "AGENT_RESPONSE_TOO_LARGE"},
		{"bad json", 200, "application/json", "{secret-marker", "AGENT_INVALID_RESPONSE"},
		{"missing fields", 200, "application/json", "{}", "AGENT_INVALID_RESPONSE"},
		{"contradiction", 200, "application/json", strings.Replace(statusJSON, "NOT_READY", "BUSY", 1), "AGENT_INVALID_RESPONSE"},
		{"duplicate", 200, "application/json", strings.Replace(statusJSON, "}", `,"reason":"NOT_READY"}`, 1), "AGENT_INVALID_RESPONSE"},
		{"bad slots", 200, "application/json", strings.Replace(statusJSON, `"slots_total":1`, `"slots_total":2`, 1), "AGENT_INVALID_RESPONSE"},
		{"invalid type", 200, "text/plain", statusJSON, "AGENT_INVALID_RESPONSE"},
		{"invalid charset", 200, "application/json; charset=utf-16", statusJSON, "AGENT_INVALID_RESPONSE"},
		{"missing type", 200, "", statusJSON, "AGENT_INVALID_RESPONSE"},
		{"unauthorized", 401, "text/plain", "secret-marker", "AGENT_AUTH_FAILED"},
		{"forbidden", 403, "text/plain", "secret-marker", "AGENT_AUTH_FAILED"},
		{"another success", 201, "application/json", statusJSON, "AGENT_HTTP_ERROR"},
		{"unavailable", 503, "text/plain", "secret-marker", "AGENT_HTTP_ERROR"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewAgentClient("http://127.0.0.1:8091", time.Second, clientBearer(t), true)
			if err != nil {
				t.Fatal(err)
			}
			reader := strings.NewReader(tt.body)
			if tt.name == "too large" {
				reader = strings.NewReader(tt.body + "unread")
			}
			body := &trackingBody{Reader: reader}
			client.transport = roundTripFunc(func(r *http.Request) (*http.Response, error) {
				if r.Method != "GET" || r.URL.Path != "/v1/status" || r.Header.Get("Accept") != "application/json" || r.Header.Get("Authorization") != "Bearer agent-token" {
					t.Fatal("invalid outgoing request")
				}
				return &http.Response{StatusCode: tt.status, Header: http.Header{"Content-Type": {tt.contentType}}, Body: body}, nil
			})
			got, err := client.Status(t.Context())
			if !body.closed {
				t.Error("response body still open")
			}
			if tt.code == "" {
				if err != nil || got.AgentInstanceID != "agent-example-01" || got.Reason != "NOT_READY" {
					t.Fatalf("status=%+v err=%v", got, err)
				}
				return
			}
			if tt.name == "too large" && reader.Len() != len("unread") {
				t.Error("read past limit + 1")
			}
			checkClientFailure(t, got, err, tt.code, true)
		})
	}
}

func TestAgentClientRejectsAmbiguousOrIncompleteResponse(t *testing.T) {
	for _, tt := range []struct {
		name         string
		contentTypes []string
		readErr      error
	}{
		{"duplicate Content-Type", []string{"application/json", "application/json"}, nil},
		{"truncated body", []string{"application/json"}, io.ErrUnexpectedEOF},
	} {
		t.Run(tt.name, func(t *testing.T) {
			client, err := NewAgentClient("http://127.0.0.1:8091", time.Second, clientBearer(t), true)
			if err != nil {
				t.Fatal(err)
			}
			// Even a complete JSON object cannot make an incomplete HTTP body valid.
			var reader io.Reader = strings.NewReader(statusJSON)
			if tt.readErr != nil {
				reader = io.MultiReader(reader, iotest.ErrReader(tt.readErr))
			}
			body := &trackingBody{Reader: reader}
			client.transport = roundTripFunc(func(*http.Request) (*http.Response, error) {
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     http.Header{"Content-Type": tt.contentTypes},
					Body:       body,
				}, nil
			})
			got, err := client.Status(t.Context())
			checkClientFailure(t, got, err, "AGENT_INVALID_RESPONSE", true)
			if !body.closed || (tt.readErr != nil && !errors.Is(err, tt.readErr)) {
				t.Error("response body left open or read error lost")
			}
		})
	}
}

func checkClientFailure(t *testing.T, status agentapi.Status, err error, code WorkerErrorCode, reachable bool) {
	t.Helper()
	var detail *AgentError
	if status != (agentapi.Status{}) || !errors.As(err, &detail) || detail == nil || detail.Code != code || detail.Reachable != reachable {
		t.Fatalf("got status %+v, err %v; want %s reachable=%t", status, err, code, reachable)
	}
	if strings.Contains(err.Error(), "secret-marker") {
		t.Fatal("sensitive input in error")
	}
}

func TestAgentClientDoesNotFollowRedirects(t *testing.T) {
	var forwarded atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { forwarded.Add(1) }))
	defer destination.Close()
	for _, location := range []string{destination.URL, "://invalid"} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Location", location)
			w.WriteHeader(http.StatusTemporaryRedirect)
		}))
		client, err := NewAgentClient(server.URL, time.Second, clientBearer(t), true)
		if err != nil {
			t.Fatal(err)
		}
		status, err := client.Status(t.Context())
		server.Close()
		checkClientFailure(t, status, err, "AGENT_HTTP_ERROR", true)
	}
	if forwarded.Load() != 0 {
		t.Error("redirect destination was called")
	}
}

func TestAgentClientPreservesCause(t *testing.T) {
	client, err := NewAgentClient("https://agent", time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	cause := errors.New("secret-marker")
	client.transport = roundTripFunc(func(*http.Request) (*http.Response, error) { return nil, cause })
	status, err := client.Status(t.Context())
	checkClientFailure(t, status, err, "AGENT_UNREACHABLE", false)
	if !errors.Is(err, cause) {
		t.Error("lost transport error")
	}
}

func TestAgentClientDoesNotLogUnsolicitedBytes(t *testing.T) {
	// The HTTP transport can log unexpected bytes on idle connections.
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	defer log.SetOutput(previous)
	closed := make(chan error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, _, err := w.(http.Hijacker).Hijack()
		if err != nil {
			closed <- err
			return
		}
		defer conn.Close()
		if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
			closed <- err
			return
		}
		_, err = io.WriteString(conn, "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: 0\r\n\r\nsecret-marker")
		if err == nil {
			_, err = io.Copy(io.Discard, conn)
		}
		closed <- err
	}))
	defer server.Close()
	client, err := NewAgentClient(server.URL, time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	status, err := client.Status(t.Context())
	checkClientFailure(t, status, err, "AGENT_INVALID_RESPONSE", true)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logs.String(), "secret-marker") {
		t.Error("transport logged unsolicited response bytes")
	}
}

func TestAgentClientTimeout(t *testing.T) {
	for _, tt := range []struct {
		name    string
		headers bool
	}{{"before headers", false}, {"during body", true}} {
		t.Run(tt.name, func(t *testing.T) {
			reached := make(chan struct{})
			canceled := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tt.headers {
					w.Header().Set("Content-Type", "application/json")
					w.WriteHeader(http.StatusOK)
					w.(http.Flusher).Flush()
				}
				close(reached)
				select {
				case <-r.Context().Done():
					close(canceled)
				case <-time.After(5 * time.Second):
					t.Error("handler deadline exceeded")
				}
			}))
			defer server.Close()
			client, err := NewAgentClient(server.URL, 150*time.Millisecond, clientBearer(t), true)
			if err != nil {
				t.Fatal(err)
			}
			status, err := client.Status(t.Context())
			checkClientFailure(t, status, err, "AGENT_TIMEOUT", tt.headers)
			if !errors.Is(err, context.DeadlineExceeded) {
				t.Errorf("lost deadline: %v", err)
			}
			select {
			case <-reached:
			default:
				t.Fatal("timeout before reaching handler")
			}
			select {
			case <-canceled:
			case <-time.After(3 * time.Second):
				t.Fatal("Agent handler still running")
			}
		})
	}
}

func TestCancellationBeforeDialCompletesClosesLateConnection(t *testing.T) {
	client, err := NewAgentClient("http://127.0.0.1", 3*time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	local, peer := net.Pipe()
	defer peer.Close()
	defer local.Close()
	dialing, release := make(chan struct{}), make(chan struct{})
	client.transport.(*http.Transport).DialContext = func(context.Context, string, string) (net.Conn, error) {
		close(dialing)
		select {
		case <-release:
			return local, nil
		case <-t.Context().Done():
			return nil, context.Canceled
		}
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() { _, err := client.Status(ctx); done <- err }()
	select {
	case <-dialing:
		cancel()
	case <-time.After(3 * time.Second):
		t.Fatal("dial did not start")
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("expected cancellation, got %v", err)
	}
	if err := peer.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	close(release)
	if _, err := peer.Read(make([]byte, 1)); err != io.EOF {
		t.Fatalf("late connection was not closed: %v", err)
	}
}

func TestAgentClientTLSHandshakeTimeoutClosesConnection(t *testing.T) {
	listener, err := net.ListenTCP("tcp", &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1)})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	client, err := NewAgentClient("https://"+listener.Addr().String(), 200*time.Millisecond, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseIdleConnections()
	// Accept TCP and read the ClientHello, but never send a TLS response.
	if err := listener.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := client.Status(t.Context())
		done <- err
	}()
	conn, err := listener.Accept()
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if err := conn.SetReadDeadline(time.Now().Add(2 * time.Second)); err != nil {
		t.Fatal(err)
	}
	var first [1]byte
	if _, err := io.ReadFull(conn, first[:]); err != nil || first[0] != 0x16 {
		t.Fatalf("missing TLS handshake: %v", err)
	}
	checkClientFailure(t, agentapi.Status{}, <-done, "AGENT_TIMEOUT", false)
	if _, err := io.Copy(io.Discard, conn); err != nil {
		t.Fatalf("handshake connection still open after timeout: %v", err)
	}
}

func TestAgentClientVerifiesTLSBeforeSendingCredentials(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if r.Header.Get("Authorization") != "Bearer agent-token" {
			t.Error("missing credential")
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, statusJSON)
	}))
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	defer srv.Close()
	untrusted, err := NewAgentClient(srv.URL, 3*time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	defer untrusted.CloseIdleConnections()
	status, err := untrusted.Status(t.Context())
	checkClientFailure(t, status, err, "AGENT_UNREACHABLE", false)
	var certErr *tls.CertificateVerificationError
	if !errors.As(err, &certErr) || calls.Load() != 0 {
		t.Fatal("expected a certificate verification failure before sending Authorization")
	}

	trusted, err := NewAgentClient(srv.URL, 3*time.Second, clientBearer(t), true)
	if err != nil {
		t.Fatal(err)
	}
	defer trusted.CloseIdleConnections()
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	trusted.transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
	if result, err := trusted.Status(t.Context()); err != nil || result.Reason != "NOT_READY" || calls.Load() != 1 {
		t.Fatalf("authenticated TLS status failed: %v", err)
	}
}
