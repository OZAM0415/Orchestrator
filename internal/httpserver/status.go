package httpserver

import (
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

// StatusRoute applies the cache policy even when authentication fails.
// Only local unauthenticated status routes require a loopback Host.
func StatusRoute(in httpauth.Inbound, remoteListen bool, next http.Handler) (http.Handler, error) {
	handler, err := in.Wrap(next)
	if err != nil {
		return nil, err
	}
	checkHost := !remoteListen && in.Mode() == httpauth.None
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if checkHost && !localAuthority(r.Host) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":{"code":"INVALID_HOST","message":"Loopback host required"}}`+"\n")
			return
		}
		handler.ServeHTTP(w, r)
	}), nil
}

func localAuthority(authority string) bool {
	host := authority
	if strings.HasPrefix(authority, "[") && strings.HasSuffix(authority, "]") {
		host = authority[1 : len(authority)-1]
	} else if strings.Contains(authority, ":") {
		var port string
		var err error
		host, port, err = net.SplitHostPort(authority)
		if err != nil {
			return false
		}
		if _, err := strconv.ParseUint(port, 10, 16); err != nil {
			return false
		}
	}
	if strings.HasPrefix(authority, "[") != strings.Contains(host, ":") {
		return false
	}
	_, ok := LoopbackHost(host)
	return ok
}
