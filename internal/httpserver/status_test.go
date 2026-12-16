package httpserver

import (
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
	if _, err := StatusRoute(httpauth.Inbound{}, false, next); err == nil {
		t.Fatal("zero policy accepted")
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
				h, err := StatusRoute(in, remote, next)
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
