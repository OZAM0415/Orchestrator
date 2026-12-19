package manager

import (
	"errors"
	"reflect"
)

// WorkerErrorCode identifies a failed Agent observation in an HTTP 200
// workers response. Leave status null and do not infer an execution result.
type WorkerErrorCode string

const (
	// No final headers arrived. Check connectivity and TLS configuration.
	agentUnreachable WorkerErrorCode = "AGENT_UNREACHABLE"
	// The query timed out. Reachable distinguishes waiting for headers from reading the body.
	agentTimeout WorkerErrorCode = "AGENT_TIMEOUT"
	// Agent returned 401 or 403. Check its credentials without retrying anonymously.
	agentAuthFailed WorkerErrorCode = "AGENT_AUTH_FAILED"
	// Other non-200 response. Treat redirects as failures and do not follow them.
	agentHTTPError WorkerErrorCode = "AGENT_HTTP_ERROR"
	// Reject malformed headers, incomplete bodies and invalid status data.
	agentInvalidResponse WorkerErrorCode = "AGENT_INVALID_RESPONSE"
	// The body exceeded the status limit. Discard it without decoding a prefix.
	agentResponseTooLarge WorkerErrorCode = "AGENT_RESPONSE_TOO_LARGE"
)

// AgentError reports a remote observation failure. Reachable means final HTTP
// headers arrived. The cause is for errors.Is/As and may contain upstream data.
type AgentError struct {
	Code      WorkerErrorCode
	Reachable bool
	cause     error
}

func (e *AgentError) Error() string {
	if !e.valid() {
		return "invalid agent error"
	}
	return string(e.Code)
}

func (e *AgentError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.cause
}

func (e *AgentError) valid() bool {
	if e == nil {
		return false
	}
	switch e.Code {
	case agentUnreachable:
		return !e.Reachable
	case agentTimeout:
		return true
	case agentAuthFailed, agentHTTPError, agentInvalidResponse, agentResponseTooLarge:
		return e.Reachable
	default:
		return false
	}
}

// Never call Unwrap on a typed nil returned by a StatusClient. In particular,
// a nil *url.Error would panic. errors.Unwrap also stops at joins.
func unwrapStatusError(err error) error {
	if v := reflect.ValueOf(err); v.Kind() == reflect.Pointer && v.IsNil() {
		return nil
	}
	return errors.Unwrap(err)
}

// Follow only a single chain to the first concrete classification. A tree
// search with errors.As could hide an independent local failure at a join.
// Causes below the classified error are diagnostic only.
func asAgentError(err error) (*AgentError, bool) {
	for ; err != nil; err = unwrapStatusError(err) {
		if failure, ok := err.(*AgentError); ok {
			if !failure.valid() {
				return nil, false
			}
			return failure, true
		}
	}
	return nil, false
}
