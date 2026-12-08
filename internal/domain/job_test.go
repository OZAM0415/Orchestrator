package domain_test

import (
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestPayloadDoesNotShareMutableBytes(t *testing.T) {
	input := []byte{0, 'a', 0xff}
	payload := domain.Payload(input)
	input[1] = 'b'

	output := []byte(payload)
	if len(output) != 3 || output[0] != 0 || output[1] != 'a' || output[2] != 0xff {
		t.Fatalf("payload bytes = %v, want [0 97 255]", output)
	}
	output[1] = 'c'
	if got := payload[1]; got != 'a' {
		t.Errorf("payload byte after mutating output = %q, want 'a'", got)
	}
}

func TestJobSuccessfulAttemptID(t *testing.T) {
	tests := []struct {
		name   string
		status domain.JobStatus
		id     domain.AttemptID
		want   domain.AttemptID
		ok     bool
	}{
		{name: "succeeded", status: domain.JobSucceeded, id: "attempt-2", want: "attempt-2", ok: true},
		{name: "cancelled", status: domain.JobCancelled, id: "attempt-2"},
		{name: "running", status: domain.JobRunning, id: "attempt-2"},
		{name: "succeeded without a reference", status: domain.JobSucceeded},
		{name: "zero value"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := domain.Job{Status: tt.status, CurrentAttemptID: tt.id}
			if id, ok := job.SuccessfulAttemptID(); id != tt.want || ok != tt.ok {
				t.Errorf("SuccessfulAttemptID() = (%q, %t), want (%q, %t)", id, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestJobCancelCompletedAt(t *testing.T) {
	requestedAt := time.Unix(1_700_000_000, 0).UTC()
	finalizedAt := requestedAt.Add(time.Minute)

	tests := []struct {
		name      string
		status    domain.JobStatus
		requested *time.Time
		finalized *time.Time
		want      time.Time
		ok        bool
	}{
		{name: "intent only", status: domain.JobCancelling, requested: &requestedAt},
		{name: "cancellation finalized", status: domain.JobCancelled, requested: &requestedAt, finalized: &finalizedAt, want: finalizedAt, ok: true},
		{name: "cancellation time unavailable", status: domain.JobCancelled, requested: &requestedAt},
		{name: "success finalized", status: domain.JobSucceeded, finalized: &finalizedAt},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			job := domain.Job{Status: tt.status, CancelRequestedAt: tt.requested, FinalizedAt: tt.finalized}
			if at, ok := job.CancelCompletedAt(); !at.Equal(tt.want) || ok != tt.ok {
				t.Errorf("CancelCompletedAt() = (%v, %t), want (%v, %t)", at, ok, tt.want, tt.ok)
			}
		})
	}
}

func TestCancelledJobRetainsSuccessfulAttemptResult(t *testing.T) {
	requestedAt := time.Unix(1_700_000_000, 0).UTC()
	finalizedAt := requestedAt.Add(time.Second)
	authorizedAt := requestedAt.Add(-time.Second)
	result := domain.Payload("completed")
	record := domain.NewJobRecord(domain.Job{
		ID:                "job-1",
		Status:            domain.JobCancelled,
		CurrentAttemptID:  "attempt-1",
		CancelRequestedAt: &requestedAt,
		FinalizedAt:       &finalizedAt,
	}, []domain.Attempt{{
		ID:         "attempt-1",
		JobID:      "job-1",
		Generation: domain.InitialGeneration,
		Status:     domain.AttemptSucceeded,
		Bindings: []domain.AttemptBinding{{
			Revision:             1,
			AgentInstanceID:      "agent-1",
			IntentRecordedAt:     authorizedAt.Add(-time.Second),
			DispatchAuthorizedAt: &authorizedAt,
		}},
		Termination: &domain.AttemptTermination{
			DecidedAt: finalizedAt,
			Result:    &result,
		},
	}}, nil)

	job := record.Job()
	if _, ok := job.SuccessfulAttemptID(); ok {
		t.Error("cancelled job exposes a successful job result")
	}
	if at, ok := job.CancelCompletedAt(); !ok || !at.Equal(finalizedAt) {
		t.Errorf("cancellation completion = (%v, %t), want (%v, true)", at, ok, finalizedAt)
	}
	attempt, ok := record.CurrentAttempt()
	if !ok || attempt.Status != domain.AttemptSucceeded || attempt.Termination == nil || attempt.Termination.Result == nil {
		t.Fatalf("current attempt = (%+v, %t), want a succeeded attempt with its result", attempt, ok)
	}
	if got := *attempt.Termination.Result; got != result {
		t.Errorf("attempt result = %q, want %q", got, result)
	}
}
