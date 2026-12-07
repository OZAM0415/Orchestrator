package domain_test

import (
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestJobStatus(t *testing.T) {
	// The Job State Machine defines the Job status set used by INV-06.
	var zero domain.JobStatus
	tests := []struct {
		name     string
		status   domain.JobStatus
		value    string
		valid    bool
		terminal bool
	}{
		{name: "queued", status: domain.JobQueued, value: "QUEUED", valid: true, terminal: false},
		{name: "running", status: domain.JobRunning, value: "RUNNING", valid: true, terminal: false},
		{name: "retry wait", status: domain.JobRetryWait, value: "RETRY_WAIT", valid: true, terminal: false},
		{name: "cancelling", status: domain.JobCancelling, value: "CANCELLING", valid: true, terminal: false},
		{name: "succeeded", status: domain.JobSucceeded, value: "SUCCEEDED", valid: true, terminal: true},
		{name: "failed", status: domain.JobFailed, value: "FAILED", valid: true, terminal: true},
		{name: "timed out", status: domain.JobTimedOut, value: "TIMED_OUT", valid: true, terminal: true},
		{name: "cancelled", status: domain.JobCancelled, value: "CANCELLED", valid: true, terminal: true},
		{name: "zero value", status: zero, value: "", valid: false, terminal: false},
		{name: "unknown", status: "UNKNOWN", value: "UNKNOWN", valid: false, terminal: false},
		{name: "lowercase", status: "running", value: "running", valid: false, terminal: false},
		{name: "trailing whitespace", status: "SUCCEEDED ", value: "SUCCEEDED ", valid: false, terminal: false},
		{name: "prototype dispatching", status: "DISPATCHING", value: "DISPATCHING", valid: false, terminal: false},
		{name: "attempt lost", status: "LOST", value: "LOST", valid: false, terminal: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(tt.status); got != tt.value {
				t.Errorf("status value = %q, want %q", got, tt.value)
			}
			if got := tt.status.IsValid(); got != tt.valid {
				t.Errorf("JobStatus(%q).IsValid() = %t, want %t", tt.status, got, tt.valid)
			}
			if got := tt.status.IsTerminal(); got != tt.terminal {
				t.Errorf("JobStatus(%q).IsTerminal() = %t, want %t", tt.status, got, tt.terminal)
			}
		})
	}
}

func TestAttemptStatus(t *testing.T) {
	// The Attempt State Machine defines the Attempt status set used by INV-06.
	var zero domain.AttemptStatus
	tests := []struct {
		name     string
		status   domain.AttemptStatus
		value    string
		valid    bool
		terminal bool
	}{
		{name: "created", status: domain.AttemptCreated, value: "CREATED", valid: true, terminal: false},
		{name: "starting", status: domain.AttemptStarting, value: "STARTING", valid: true, terminal: false},
		{name: "running", status: domain.AttemptRunning, value: "RUNNING", valid: true, terminal: false},
		{name: "succeeded", status: domain.AttemptSucceeded, value: "SUCCEEDED", valid: true, terminal: true},
		{name: "failed", status: domain.AttemptFailed, value: "FAILED", valid: true, terminal: true},
		{name: "timed out", status: domain.AttemptTimedOut, value: "TIMED_OUT", valid: true, terminal: true},
		{name: "cancelled", status: domain.AttemptCancelled, value: "CANCELLED", valid: true, terminal: true},
		{name: "lost", status: domain.AttemptLost, value: "LOST", valid: true, terminal: true},
		{name: "zero value", status: zero, value: "", valid: false, terminal: false},
		{name: "unknown", status: "UNKNOWN", value: "UNKNOWN", valid: false, terminal: false},
		{name: "lowercase", status: "running", value: "running", valid: false, terminal: false},
		{name: "trailing whitespace", status: "LOST ", value: "LOST ", valid: false, terminal: false},
		{name: "job cancelling", status: "CANCELLING", value: "CANCELLING", valid: false, terminal: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(tt.status); got != tt.value {
				t.Errorf("status value = %q, want %q", got, tt.value)
			}
			if got := tt.status.IsValid(); got != tt.valid {
				t.Errorf("AttemptStatus(%q).IsValid() = %t, want %t", tt.status, got, tt.valid)
			}
			if got := tt.status.IsTerminal(); got != tt.terminal {
				t.Errorf("AttemptStatus(%q).IsTerminal() = %t, want %t", tt.status, got, tt.terminal)
			}
		})
	}
}
