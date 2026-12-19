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
			var rejected rejection
			handler, err := policy.Wrap(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called++
				w.WriteHeader(http.StatusNoContent)
			}), rejected.record)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodGet, "/v1/status", nil)
			for _, value := range tt.headers {
				request.Header.Add("Authorization", value)
			}
			response := authRecorder()
			handler.ServeHTTP(response, request)
			if tt.allowed {
				if called != 1 || response.Code != http.StatusNoContent || rejected.calls != 0 {
					t.Fatal("valid token rejected")
				}
				return
			}
			if called != 0 {
				t.Fatal("invalid credentials reached protected handler")
			}
			rejected.check(t, response, request, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", "Bearer")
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
	var rejected rejection
	handler, err := in.Wrap(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		t.Fatal("duplicate header reached protected handler")
	}), rejected.record)
	if err != nil {
		t.Fatal(err)
	}
	req := httptest.NewRequest("GET", "/v1/status", nil)
	req.Header.Set("Authorization", "Bearer marker")
	req.Header["authorization"] = []string{"Bearer marker"}
	rec := authRecorder()
	handler.ServeHTTP(rec, req)
	rejected.check(t, rec, req, http.StatusUnauthorized, "UNAUTHORIZED", "Authentication required", "Bearer")
}
