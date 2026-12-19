package manager

import (
	"errors"
	"fmt"
	"strings"
	"testing"
)

func TestAgentErrorContract(t *testing.T) {
	cause := errors.New("secret-cause")
	for _, tt := range []struct {
		code                        WorkerErrorCode
		beforeHeaders, afterHeaders bool
	}{
		{"AGENT_UNREACHABLE", true, false},
		{"AGENT_TIMEOUT", true, true},
		{"AGENT_AUTH_FAILED", false, true},
		{"AGENT_HTTP_ERROR", false, true},
		{"AGENT_INVALID_RESPONSE", false, true},
		{"AGENT_RESPONSE_TOO_LARGE", false, true},
		{"", false, false},
		{"secret-code", false, false},
	} {
		for _, reachable := range []bool{false, true} {
			want := tt.beforeHeaders
			if reachable {
				want = tt.afterHeaders
			}
			failure := &AgentError{Code: tt.code, Reachable: reachable, cause: cause}
			err := fmt.Errorf("query: %w", failure)
			got, ok := asAgentError(err)
			if ok != want || (got != nil) != want {
				t.Errorf("code %q reachable=%v: got (%v, %t), want valid=%v", tt.code, reachable, got, ok, want)
			}
			if want && (got != failure || got.Error() != string(tt.code)) {
				t.Errorf("did not preserve the original error and public code %q", tt.code)
			}
			if !errors.Is(err, cause) {
				t.Error("cause not preserved")
			}
		}
	}
}

func TestAsAgentErrorRejectsAmbiguousFailures(t *testing.T) {
	var typedNil *AgentError
	local := errors.New("local failure")
	cause := errors.New("secret-cause")
	worker := &AgentError{Code: agentTimeout, cause: errors.Join(cause, local)}
	if got, ok := asAgentError(worker); !ok || got != worker || !errors.Is(got, cause) || !errors.Is(got, local) {
		t.Fatal("diagnostic causes changed the worker classification")
	}
	for i, err := range []error{
		nil, local, typedNil, fmt.Errorf("query: %w", typedNil),
		errors.Join(worker, local), errors.Join(local, worker),
		fmt.Errorf("query: %w", errors.Join(worker, worker)),
		fmt.Errorf("query: %w, cleanup: %w", worker, local),
	} {
		if got, ok := asAgentError(err); ok || got != nil {
			t.Errorf("case %d classified an ambiguous failure as a worker response", i)
		}
	}
}

func TestAgentErrorSurface(t *testing.T) {
	cause := errors.New("secret-cause")
	for _, tt := range []struct {
		name    string
		failure *AgentError
	}{
		{"unknown", &AgentError{Code: "secret-code", cause: cause}},
		{"empty", &AgentError{cause: cause}},
		{"contradiction", &AgentError{Code: agentUnreachable, Reachable: true, cause: cause}},
		{"typed nil", nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if msg := tt.failure.Error(); msg == "" || strings.Contains(msg, "secret") || strings.Contains(msg, "AGENT_") {
				t.Error("invalid error exposed data or reported a public code")
			}
			if errors.Is(tt.failure, cause) != (tt.failure != nil) {
				t.Error("unexpected cause chain")
			}
		})
	}
}
