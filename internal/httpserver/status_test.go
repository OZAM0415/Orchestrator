package httpserver

import (
	"bytes"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

func TestLocalStatusHost(t *testing.T) {
	in, err := httpauth.NewInbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	calls := 0
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	})
	if _, err := StatusRoute(httpauth.Inbound{}, false, next, slog.Default()); err == nil {
		t.Fatal("zero policy accepted")
	}
	if _, err := StatusRoute(in, false, next, nil); err == nil {
		t.Fatal("missing logger accepted")
	}
	for _, tt := range []struct {
		host  string
		local bool
	}{
		{"localhost", true}, {"LOCALHOST:8091", true}, {"127.0.0.2", true}, {"127.0.0.1:8080", true},
		{"[::1]", true}, {"[::1]:8080", true}, {"[::ffff:127.0.0.1]:8091", true},
		{"", false}, {"localhost:", false}, {"[localhost]", false}, {"[::1]:65536", false},
		{"[::1]:abc", false}, {"::1", false}, {"localhost.bad", false}, {"agent:8091", false},
		{"127.0.0.1.example:8091", false}, {"example.org", false}, {"[127.0.0.1]:8080", false},
	} {
		t.Run(tt.host, func(t *testing.T) {
			for _, remote := range []bool{false, true} {
				h, err := StatusRoute(in, remote, next, slog.Default())
				if err != nil {
					t.Fatal(err)
				}
				req := httptest.NewRequest("GET", "/v1/status", nil)
				req.Host = tt.host
				req.Header.Set("X-Forwarded-Host", "localhost")
				rec := httptest.NewRecorder()
				before := calls
				h.ServeHTTP(rec, req)
				if rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatal("no cache guard")
				}
				if remote || tt.local {
					if rec.Code != 204 || calls != before+1 {
						t.Fatalf("valid request returned %d", rec.Code)
					}
				} else if rec.Code != 400 || calls != before || !strings.Contains(rec.Body.String(), "INVALID_HOST") {
					t.Fatalf("expected Host rejection, got %d", rec.Code)
				}
			}
		})
	}
}

func TestRejectionWriteFailureNeverCallsNext(t *testing.T) {
	for _, tt := range []struct {
		mode                   httpauth.Mode
		token, host, challenge string
		status                 int
	}{
		{httpauth.None, "", "private-host", "", 400},
		{httpauth.None, "", "localhost", "", 400},
		{httpauth.Bearer, "secret", "localhost", "Bearer", 401},
	} {
		in, err := httpauth.NewInbound(tt.mode, tt.token)
		if err != nil {
			t.Fatal(err)
		}
		var logs bytes.Buffer
		next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached protected handler") })
		h, err := StatusRoute(in, false, next, slog.New(slog.NewJSONHandler(&logs, nil)))
		if err != nil {
			t.Fatal(err)
		}
		r := httptest.NewRequest("GET", "http://"+tt.host+"/private-path", nil)
		r.Header.Set("Authorization", "Bearer private-marker")
		w := &responseProbe{headers: make(http.Header), err: errors.New("private-write")}
		h.ServeHTTP(w, r)
		if len(w.codes) != 1 || w.codes[0] != tt.status || len(w.bodies) != 1 ||
			w.headers.Get("WWW-Authenticate") != tt.challenge || w.headers.Get("Cache-Control") != "no-store" ||
			strings.Contains(logs.String(), "private-") || strings.Count(logs.String(), "\n") != 1 ||
			!strings.Contains(logs.String(), "http.response.write_failed") {
			t.Errorf("unexpected rejection: %v %v %s", w.codes, w.headers, &logs)
		}
	}
}
