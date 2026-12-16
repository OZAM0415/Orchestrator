package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
	"github.com/OZAM0415/Orchestrator/internal/manager"
)

func healthRouter(t *testing.T) http.Handler {
	t.Helper()
	in, err := httpauth.NewInbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	out, err := httpauth.NewOutbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	client, err := manager.NewAgentClient("http://127.0.0.1:8091", time.Second, out, false)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.CloseIdleConnections)
	handler, err := manager.NewHandler(in, client, slog.Default(), false)
	if err != nil {
		t.Fatal(err)
	}
	return handler
}

func TestHealthz(t *testing.T) {
	request := httptest.NewRequest(http.MethodGet, "/healthz", nil)
	response := httptest.NewRecorder()
	healthRouter(t).ServeHTTP(response, request)

	if response.Code != http.StatusOK {
		t.Fatalf("status = %d, want %d", response.Code, http.StatusOK)
	}
	if contentType := response.Header().Get("Content-Type"); contentType != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", contentType)
	}

	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode health response: %v", err)
	}
	if body.Status != "ok" {
		t.Errorf("response status = %q, want ok", body.Status)
	}
}

func TestHealthzRejectsPost(t *testing.T) {
	request := httptest.NewRequest(http.MethodPost, "/healthz", nil)
	response := httptest.NewRecorder()
	healthRouter(t).ServeHTTP(response, request)

	if response.Code != http.StatusMethodNotAllowed {
		t.Errorf("status = %d, want %d", response.Code, http.StatusMethodNotAllowed)
	}
}

func TestServeShutdown(t *testing.T) {
	for _, test := range []struct {
		name    string
		timeout time.Duration
		force   bool
	}{
		{name: "drains an active request", timeout: 3 * time.Second},
		{name: "closes an active connection on timeout", timeout: 50 * time.Millisecond, force: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			testCtx, cancelTest := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancelTest()
			signalCtx, stop := context.WithCancel(t.Context())
			defer stop()

			listener := &closeNotifyingListener{
				Listener: listenForTest(t),
				closed:   make(chan struct{}),
			}
			requestStarted := make(chan struct{})
			finishRequest := make(chan struct{})
			server := &http.Server{
				Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					close(requestStarted)
					select {
					case <-finishRequest:
						w.WriteHeader(http.StatusNoContent)
					case <-r.Context().Done():
					}
				}),
			}
			t.Cleanup(func() { _ = server.Close() })

			var logs bytes.Buffer
			logger := slog.New(slog.NewJSONHandler(&logs, nil)).With("component", "manager")
			serveDone := make(chan error, 1)
			go func() {
				serveDone <- httpserver.Serve(signalCtx, logger, server, listener, test.timeout)
			}()

			type requestResult struct {
				status int
				err    error
			}
			request, err := http.NewRequestWithContext(testCtx, http.MethodGet, "http://"+listener.Addr().String(), nil)
			if err != nil {
				t.Fatal(err)
			}
			client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}}
			result := make(chan requestResult, 1)
			go func() {
				response, err := client.Do(request)
				if err != nil {
					result <- requestResult{err: err}
					return
				}
				_ = response.Body.Close()
				result <- requestResult{status: response.StatusCode}
			}()

			receive(t, testCtx, requestStarted, "request start")
			stop()
			receive(t, testCtx, listener.closed, "listener close")

			var dialer net.Dialer
			connection, err := dialer.DialContext(testCtx, "tcp", listener.Addr().String())
			if err == nil {
				_ = connection.Close()
				t.Fatal("new TCP connection succeeded after shutdown started")
			}
			if testCtx.Err() != nil {
				t.Fatalf("TCP dial did not finish before the test deadline: %v", err)
			}

			if test.force {
				if err := receive(t, testCtx, serveDone, "forced shutdown"); !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("serve error = %v, want context deadline exceeded", err)
				}
				if response := receive(t, testCtx, result, "connection close"); response.err == nil || testCtx.Err() != nil {
					t.Fatalf("request result = %+v, want the server to close the active connection", response)
				}
				assertForcedShutdownLog(t, &logs)
				return
			}

			select {
			case err := <-serveDone:
				t.Fatalf("server stopped before the active request finished: %v", err)
			default:
			}
			close(finishRequest)
			if response := receive(t, testCtx, result, "active request response"); response.err != nil || response.status != http.StatusNoContent {
				t.Errorf("request result = %+v, want HTTP 204", response)
			}
			if err := receive(t, testCtx, serveDone, "graceful shutdown"); err != nil {
				t.Errorf("serve error = %v, want nil", err)
			}
		})
	}
}

func assertForcedShutdownLog(t *testing.T, logs io.Reader) {
	t.Helper()
	decoder := json.NewDecoder(logs)
	var forcedCount int
	for {
		var record struct {
			Level   string          `json:"level"`
			Message string          `json:"msg"`
			Event   string          `json:"event"`
			Error   json.RawMessage `json:"error"`
		}
		if err := decoder.Decode(&record); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		if record.Level == "ERROR" || record.Error != nil || strings.Contains(record.Message, context.DeadlineExceeded.Error()) {
			t.Errorf("server logged the returned shutdown error: %+v", record)
		}
		if record.Event == "server.shutdown.forced" {
			forcedCount++
			if record.Level != "WARN" {
				t.Errorf("forced shutdown level = %q, want WARN", record.Level)
			}
		}
	}
	if forcedCount != 1 {
		t.Errorf("forced shutdown log count = %d, want 1", forcedCount)
	}
}

func TestServeReturnsListenerError(t *testing.T) {
	listener := listenForTest(t)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))
	err := httpserver.Serve(ctx, logger, &http.Server{Handler: healthRouter(t)}, listener, time.Second)
	if !errors.Is(err, net.ErrClosed) {
		t.Fatalf("serve error = %v, want a closed listener error", err)
	}
}

func listenForTest(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	return listener
}

type closeNotifyingListener struct {
	net.Listener
	closed    chan struct{}
	closeOnce sync.Once
}

func (listener *closeNotifyingListener) Close() error {
	err := listener.Listener.Close()
	listener.closeOnce.Do(func() { close(listener.closed) })
	return err
}

func receive[T any](t *testing.T, ctx context.Context, results <-chan T, description string) T {
	t.Helper()
	var result T
	select {
	case result = <-results:
	case <-ctx.Done():
		t.Fatalf("waiting for %s: %v", description, ctx.Err())
	}
	return result
}
