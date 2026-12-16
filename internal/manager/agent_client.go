// Package manager exposes the Manager's read-only worker queries.
package manager

import (
	"context"
	"errors"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

const maxStatusBytes = 16 << 10

type WorkerErrorCode string

const (
	agentUnreachable      WorkerErrorCode = "AGENT_UNREACHABLE"
	agentTimeout          WorkerErrorCode = "AGENT_TIMEOUT"
	agentAuthFailed       WorkerErrorCode = "AGENT_AUTH_FAILED"
	agentHTTPError        WorkerErrorCode = "AGENT_HTTP_ERROR"
	agentInvalidResponse  WorkerErrorCode = "AGENT_INVALID_RESPONSE"
	agentResponseTooLarge WorkerErrorCode = "AGENT_RESPONSE_TOO_LARGE"
)

// AgentError keeps the cause available to errors.Is/As without exposing
// upstream data in the worker response or logs.
type AgentError struct {
	Code      WorkerErrorCode
	Reachable bool
	cause     error
}

func (e *AgentError) Error() string { return string(e.Code) }
func (e *AgentError) Unwrap() error { return e.cause }

// AgentClient shares a direct transport across requests to a fixed origin.
type AgentClient struct {
	transport http.RoundTripper
	endpoint  string
	out       httpauth.Outbound
	remote    bool
	timeout   time.Duration
}

// NewAgentClient validates the fixed origin before an outbound credential can be used.
func NewAgentClient(origin string, timeout time.Duration, out httpauth.Outbound, authExplicit bool) (*AgentClient, error) {
	if timeout <= 0 {
		return nil, errors.New("invalid Agent timeout")
	}
	endpoint, ok := statusURL(origin)
	if !ok {
		return nil, errors.New("expected an HTTP or HTTPS origin")
	}
	remote := !net.ParseIP(endpoint.Hostname()).IsLoopback()
	switch out.Mode() {
	case httpauth.None:
		if remote && !authExplicit {
			return nil, errors.New("remote Agent access requires explicit authentication mode")
		}
	case httpauth.Bearer:
		if !authExplicit || (remote && endpoint.Scheme != "https") {
			return nil, errors.New("Bearer requires explicit authentication and HTTPS for remote Agents")
		}
	default:
		return nil, errors.New("invalid outbound authentication policy")
	}
	return &AgentClient{
		// The transport may finish dialing after the request is canceled.
		transport: &http.Transport{
			DialContext:            (&net.Dialer{Timeout: timeout}).DialContext,
			DisableKeepAlives:      true,
			TLSHandshakeTimeout:    timeout,
			MaxResponseHeaderBytes: 64 << 10,
		},
		endpoint: endpoint.String(), out: out, remote: remote, timeout: timeout,
	}, nil
}

// Remote reports the same exposure classification used during origin validation.
func (c *AgentClient) Remote() bool { return c.remote }

func statusURL(origin string) (*url.URL, bool) {
	u, err := url.Parse(origin)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" ||
		u.User != nil || strings.ContainsAny(origin, "?#") || (u.Path != "" && u.Path != "/") ||
		u.RawPath != "" || strings.HasSuffix(u.Host, ":") {
		return nil, false
	}
	host := u.Hostname()
	if strings.ContainsAny(host, "%[]") || strings.Contains(host, ":") != strings.HasPrefix(u.Host, "[") ||
		(strings.Contains(host, ":") && net.ParseIP(host) == nil) {
		return nil, false
	}
	if port := u.Port(); port != "" {
		n, err := strconv.ParseUint(port, 10, 16)
		if err != nil || n == 0 {
			return nil, false
		}
	}
	// Pin plaintext localhost before classifying the destination. Keep HTTPS
	// hostnames unchanged for certificate verification and treat them as remote.
	if loopback, ok := httpserver.LoopbackHost(host); ok && u.Scheme == "http" {
		port := u.Port()
		if port == "" {
			port = "80"
		}
		u.Host = net.JoinHostPort(loopback, port)
	}
	u.Path = "/v1/status"
	return u, true
}

func (c *AgentClient) CloseIdleConnections() {
	if transport, ok := c.transport.(interface{ CloseIdleConnections() }); ok {
		transport.CloseIdleConnections()
	}
}

func (c *AgentClient) Status(ctx context.Context) (agentapi.Status, error) {
	ctx, cancel := context.WithTimeout(ctx, c.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.endpoint, nil)
	if err != nil {
		return agentapi.Status{}, err
	}
	if err := c.out.Apply(req); err != nil {
		return agentapi.Status{}, err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Cache-Control", "no-cache")
	// Prevent net/http from logging unsolicited upstream bytes on idle
	// connections. The client and transport are still shared across requests.
	req.Close = true

	// RoundTrip never parses Location or follows redirects. Once it returns
	// headers, all later errors (including body timeouts) are reachable.
	resp, err := c.transport.RoundTrip(req)
	if err != nil {
		return agentapi.Status{}, transportFailure(err, false)
	}
	defer resp.Body.Close()
	switch resp.StatusCode {
	case http.StatusUnauthorized, http.StatusForbidden:
		return agentapi.Status{}, &AgentError{Code: agentAuthFailed, Reachable: true}
	case http.StatusOK:
	default:
		return agentapi.Status{}, &AgentError{Code: agentHTTPError, Reachable: true}
	}
	media, params, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	charset, hasCharset := params["charset"]
	if len(resp.Header.Values("Content-Type")) != 1 || err != nil || media != "application/json" || (hasCharset && !strings.EqualFold(charset, "utf-8")) {
		return agentapi.Status{}, &AgentError{Code: agentInvalidResponse, Reachable: true, cause: err}
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusBytes+1))
	if err != nil {
		return agentapi.Status{}, transportFailure(err, true)
	}
	if len(data) > maxStatusBytes {
		return agentapi.Status{}, &AgentError{Code: agentResponseTooLarge, Reachable: true}
	}
	status, err := agentapi.DecodeStatus(data)
	if err != nil {
		return agentapi.Status{}, &AgentError{Code: agentInvalidResponse, Reachable: true, cause: err}
	}
	return status, nil
}

func transportFailure(err error, reachable bool) *AgentError {
	code := agentUnreachable
	var networkError net.Error
	if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &networkError) && networkError.Timeout()) {
		code = agentTimeout
	} else if reachable {
		code = agentInvalidResponse
	}
	return &AgentError{Code: code, Reachable: reachable, cause: err}
}
