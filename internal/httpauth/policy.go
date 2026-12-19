// Package httpauth separates incoming HTTP authentication from outgoing credentials.
package httpauth

import (
	"crypto/sha256"
	"errors"
	"net/http"
	"strings"
)

// Mode is the authentication method selected at startup.
type Mode string

const (
	None   Mode = "none"
	Bearer Mode = "bearer"
)

var errInvalidMode = errors.New("authentication mode must be none or bearer")

// ParseMode never treats a missing or invalid value as an explicit opt-out.
func ParseMode(value string) (Mode, error) {
	switch mode := Mode(value); mode {
	case None, Bearer:
		return mode, nil
	default:
		return "", errInvalidMode
	}
}

func validate(mode Mode, token string) error {
	switch mode {
	case None:
		if token != "" {
			return errors.New("none authentication does not accept credentials")
		}
	case Bearer:
		if !ValidBearerToken(token) {
			return errors.New("invalid bearer token")
		}
	default:
		return errInvalidMode
	}
	return nil
}

// Inbound authenticates a single route. Its zero value cannot wrap a handler.
type Inbound struct {
	mode     Mode
	expected [sha256.Size]byte
}

func NewInbound(mode Mode, token string) (Inbound, error) {
	if err := validate(mode, token); err != nil {
		return Inbound{}, err
	}
	return Inbound{mode: mode, expected: sha256.Sum256([]byte(token))}, nil
}

func (p Inbound) Mode() Mode { return p.mode }

// RejectFunc writes one authentication failure using only the supplied public
// status, code and message. The request may contain credentials.
type RejectFunc func(w http.ResponseWriter, r *http.Request, status int, code, message string)

// Wrap requires both handlers. A rejected request never reaches next, even
// when writing the rejection fails.
func (p Inbound) Wrap(next http.Handler, reject RejectFunc) (http.Handler, error) {
	if next == nil {
		return nil, errors.New("missing HTTP handler")
	}
	if reject == nil {
		return nil, errors.New("missing authentication rejection function")
	}
	switch p.mode {
	case None:
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if _, present := authorization(r.Header); present {
				reject(w, r, http.StatusBadRequest, "UNEXPECTED_AUTHORIZATION", "Unexpected authorization header")
				return
			}
			next.ServeHTTP(w, r)
		}), nil
	case Bearer:
		return p.requireBearer(next, reject), nil
	default:
		return nil, errInvalidMode
	}
}

// Outbound applies credentials to a fresh request for a validated destination.
type Outbound struct {
	mode  Mode
	token string
}

func NewOutbound(mode Mode, token string) (Outbound, error) {
	if err := validate(mode, token); err != nil {
		return Outbound{}, err
	}
	return Outbound{mode: mode, token: token}, nil
}

func (p Outbound) Mode() Mode { return p.mode }

// Apply never overwrites an existing Authorization header.
func (p Outbound) Apply(req *http.Request) error {
	if req == nil || req.Header == nil {
		return errors.New("missing HTTP request or headers")
	}
	if _, present := authorization(req.Header); present {
		return errors.New("outgoing request already has authorization")
	}
	switch p.mode {
	case None:
		return nil
	case Bearer:
		req.Header.Set("Authorization", "Bearer "+p.token)
		return nil
	default:
		return errInvalidMode
	}
}

// Include non-canonical keys from callers that populate http.Header directly.
// A present but ambiguous header must never yield usable credentials.
func authorization(header http.Header) (string, bool) {
	var value string
	found := false
	for key, values := range header {
		if strings.EqualFold(key, "Authorization") {
			if found || len(values) != 1 {
				return "", true
			}
			value, found = values[0], true
		}
	}
	return value, found
}
