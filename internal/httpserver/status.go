package httpserver

import (
	"errors"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

// StatusRoute applies the cache policy even when authentication fails.
// Only local unauthenticated status routes require a loopback Host.
func StatusRoute(in httpauth.Inbound, remoteListen bool, next http.Handler, logger *slog.Logger) (http.Handler, error) {
	if logger == nil {
		return nil, errors.New("missing status route logger")
	}
	reject := func(w http.ResponseWriter, r *http.Request, status int, code, message string) {
		RespondError(w, r, logger, status, code, message)
	}
	handler, err := in.Wrap(next, reject)
	if err != nil {
		return nil, err
	}
	checkHost := !remoteListen && in.Mode() == httpauth.None
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if checkHost && !localAuthority(r.Host) {
			reject(w, r, http.StatusBadRequest, "INVALID_HOST", "Loopback host required")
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
