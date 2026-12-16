package httpauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestParseMode(t *testing.T) {
	for _, value := range []string{"none", "bearer", "", "NONE", "Bearer", " none", "bearer ", "marker"} {
		got, err := ParseMode(value)
		if value == "none" || value == "bearer" {
			if err != nil || string(got) != value {
				t.Fatal("valid mode rejected")
			}
		} else if got != "" || err == nil || strings.Contains(err.Error(), "marker") {
			t.Fatal("invalid mode accepted or exposed")
		}
	}
}

func TestInvalidPolicies(t *testing.T) {
	next := http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("unexpected call") })
	for _, tt := range []struct {
		mode  Mode
		token string
	}{
		{"", ""}, {"marker", "marker"}, {None, "marker"}, {Bearer, ""}, {Bearer, "marker value"},
	} {
		in, err := NewInbound(tt.mode, tt.token)
		if err == nil || strings.Contains(err.Error(), "marker") || in.Mode() != "" {
			t.Fatal("invalid inbound policy accepted or exposed")
		}
		if handler, err := in.Wrap(next); handler != nil || err == nil {
			t.Fatal("zero inbound policy bypassed authentication")
		}
		out, err := NewOutbound(tt.mode, tt.token)
		if err == nil || strings.Contains(err.Error(), "marker") || out.Mode() != "" {
			t.Fatal("invalid outbound policy accepted or exposed")
		}
		req := httptest.NewRequest("GET", "/v1/status", nil)
		if err := out.Apply(req); err == nil || len(req.Header) != 0 {
			t.Fatal("zero outbound policy accepted or modified request")
		}
	}
}

func TestNoneRejectsAnyAuthorization(t *testing.T) {
	in, err := NewInbound(None, "")
	if err != nil || in.Mode() != None {
		t.Fatal("invalid none policy")
	}
	var calls int
	handler, err := in.Wrap(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls++
		w.WriteHeader(http.StatusNoContent)
	}))
	if err != nil {
		t.Fatal(err)
	}
	for _, header := range []http.Header{
		{}, {"Authorization": {""}}, {"Authorization": {"marker", "marker"}},
		{"authorization": {"marker"}}, {"AUTHORIZATION": nil},
	} {
		hasAuthorization := len(header) != 0
		req := httptest.NewRequest("GET", "/v1/status", nil)
		req.Header = header
		rec := httptest.NewRecorder()
		calls = 0
		handler.ServeHTTP(rec, req)
		if !hasAuthorization {
			if rec.Code != http.StatusNoContent || calls != 1 {
				t.Fatal("authorization-free request rejected")
			}
			continue
		}
		if rec.Code != http.StatusBadRequest || calls != 0 ||
			rec.Header().Get("WWW-Authenticate") != "" || rec.Header().Get("Content-Type") != "application/json" ||
			!strings.Contains(rec.Body.String(), "UNEXPECTED_AUTHORIZATION") || strings.Contains(rec.Body.String(), "marker") {
			t.Fatal("unexpected authorization was accepted or exposed")
		}
	}
}

func TestOutboundAndInvalidRequests(t *testing.T) {
	for _, tt := range []struct {
		mode          Mode
		token, header string
		wantCount     int
	}{
		{None, "", "", 0}, {Bearer, "agent-marker", "Bearer agent-marker", 1},
	} {
		in, err := NewInbound(tt.mode, tt.token)
		if err != nil || in.Mode() != tt.mode {
			t.Fatal("unexpected inbound policy")
		}
		if handler, err := in.Wrap(nil); err == nil || handler != nil {
			t.Fatal("missing handler accepted")
		}
		out, err := NewOutbound(tt.mode, tt.token)
		if err != nil || out.Mode() != tt.mode {
			t.Fatal("unexpected outbound policy")
		}
		if out.Apply(nil) == nil || out.Apply(&http.Request{}) == nil {
			t.Fatal("incomplete request accepted")
		}
		req := httptest.NewRequest("GET", "/v1/status", nil)
		req.Header.Set("Accept", "application/json")
		if err := out.Apply(req); err != nil {
			t.Fatal(err)
		}
		if req.Header.Get("Authorization") != tt.header || req.Header.Get("Accept") != "application/json" ||
			len(req.Header.Values("Authorization")) != tt.wantCount {
			t.Fatal("unexpected outbound headers")
		}
		for _, existing := range []string{"", "Bearer manager-marker"} {
			req.Header = http.Header{"authorization": {existing}}
			err := out.Apply(req)
			if err == nil || strings.Contains(err.Error(), "marker") || len(req.Header) != 1 || req.Header["authorization"][0] != existing {
				t.Fatal("pre-existing credentials should block transmission without mutation or disclosure")
			}
		}
	}
}
