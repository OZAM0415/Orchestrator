package httpauth

import (
	"crypto/sha256"
	"crypto/subtle"
	"io"
	"net/http"
	"regexp"
	"strings"
)

var bearerToken = regexp.MustCompile("^[A-Za-z0-9._~+/-]+=*$")

// ValidBearerToken checks the credential syntax from RFC 6750, section 2.1.
func ValidBearerToken(token string) bool {
	return bearerToken.MatchString(token)
}

func (p Inbound) requireBearer(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		header, _ := authorization(r.Header)
		scheme, value, ok := strings.Cut(header, " ")
		if ok && strings.EqualFold(scheme, "Bearer") {
			actual := sha256.Sum256([]byte(strings.TrimLeft(value, " ")))
			if subtle.ConstantTimeCompare(p.expected[:], actual[:]) == 1 {
				next.ServeHTTP(w, r)
				return
			}
		}
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("WWW-Authenticate", "Bearer")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"code":"UNAUTHORIZED","message":"Authentication required"}}`+"\n")
	})
}
