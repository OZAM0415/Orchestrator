package httpauth

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestRequireBearer(t *testing.T) {
	const secret = "private-service-token"
	for _, tt := range []struct {
		name    string
		headers []string
		allowed bool
	}{
		{"authorized", []string{"Bearer " + secret}, true},
		{"scheme case and spaces", []string{"bEaReR   " + secret}, true},
		{"missing", nil, false},
		{"wrong", []string{"Bearer rejected-secret"}, false},
		{"token case", []string{"Bearer " + strings.ToUpper(secret)}, false},
		{"empty", []string{"Bearer "}, false},
		{"joined", []string{"Bearer " + secret + ", Bearer " + secret}, false},
		{"wrong scheme", []string{"Basic " + secret}, false},
		{"duplicate", []string{"Bearer " + secret, "Bearer " + secret}, false},
		{"extra", []string{"Bearer " + secret + " extra"}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			called := 0
			policy, err := NewInbound(Bearer, secret)
			if err != nil {
				t.Fatal(err)
			}
			handler, err := policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called++
				w.WriteHeader(http.StatusNoContent)
			}))
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
			for _, value := range tt.headers {
				request.Header.Add("Authorization", value)
			}
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if tt.allowed {
				if called != 1 || response.Code != http.StatusNoContent {
					t.Fatal("valid token rejected")
				}
				return
			}
			if called != 0 || response.Code != http.StatusUnauthorized || response.Header().Get("WWW-Authenticate") != "Bearer" {
				t.Fatalf("calls=%d status=%d", called, response.Code)
			}
			if response.Header().Get("Content-Type") != "application/json" || !strings.Contains(response.Body.String(), "UNAUTHORIZED") ||
				strings.Contains(response.Body.String(), secret) || strings.Contains(response.Body.String(), "rejected-secret") {
				t.Fatal("unsafe or invalid authentication error response")
			}
		})
	}
}

func TestBearerTokenSyntax(t *testing.T) {
	if !ValidBearerToken("aA-09_.~+/==") {
		t.Error("valid bearer token rejected")
	}
	for _, val := range []string{"", "=", "a=b", "abc\n", "a b", "\ttest", "a,b", "한글"} {
		if ValidBearerToken(val) {
			t.Error("accepted invalid token")
		}
	}
}

func TestBearerRejectsDuplicateCaseVariants(t *testing.T) {
	in, err := NewInbound(Bearer, "marker")
	if err != nil {
		t.Fatal(err)
	}
	handler, err := in.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("duplicate header reached protected handler")
	}))
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/v1/status", nil)
	req.Header.Set("Authorization", "Bearer marker")
	req.Header["authorization"] = []string{"Bearer marker"}
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatal("duplicate header accepted")
	}
}
