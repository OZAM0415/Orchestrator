package domain

import "time"

// Job records the Manager's state for one admitted request.
type Job struct {
	ID                JobID
	Status            JobStatus
	Execution         ExecutionSpec
	RetryPolicy       RetryPolicy
	CurrentAttemptID  AttemptID
	RetrySchedule     *RetrySchedule
	CancelRequestedAt *time.Time // When the Manager recorded the cancellation intent.
	FinalizedAt       *time.Time // When the Manager determined the terminal job status.
	CreatedAt         time.Time
	UpdatedAt         time.Time // When the latest change to this job was recorded.
}

// RetrySchedule records an approved retry for the current attempt's outcome.
type RetrySchedule struct {
	DecidedAt time.Time
	NotBefore time.Time
}

// SuccessfulAttemptID returns the result reference for a succeeded job.
func (j Job) SuccessfulAttemptID() (AttemptID, bool) {
	if j.Status != JobSucceeded || !j.CurrentAttemptID.IsValid() {
		return "", false
	}
	return j.CurrentAttemptID, true
}

// CancelCompletedAt returns the recorded cancellation completion time, if available.
func (j Job) CancelCompletedAt() (time.Time, bool) {
	if j.Status != JobCancelled || j.FinalizedAt == nil {
		return time.Time{}, false
	}
	return *j.FinalizedAt, true
}
