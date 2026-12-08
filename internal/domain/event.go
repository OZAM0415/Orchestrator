package domain

import "time"

// EventKind identifies a domain fact recorded by the Manager.
type EventKind string

const (
	EventJobAccepted               EventKind = "JOB_ACCEPTED"
	EventAttemptCreated            EventKind = "ATTEMPT_CREATED"
	EventAttemptBindingReselected  EventKind = "ATTEMPT_BINDING_RESELECTED"
	EventAttemptDispatchAuthorized EventKind = "ATTEMPT_DISPATCH_AUTHORIZED"
	EventJobStatusChanged          EventKind = "JOB_STATUS_CHANGED"
	EventAttemptStatusChanged      EventKind = "ATTEMPT_STATUS_CHANGED"
	EventJobCancellationRequested  EventKind = "JOB_CANCELLATION_REQUESTED"
)

// Event records a fact about a job or one of its attempts.
type Event struct {
	ID              EventID
	JobID           JobID
	AttemptID       *AttemptID // Nil for a fact about the job alone.
	Kind            EventKind
	JobStatus       JobStatus       // The recorded job status, if relevant to the fact.
	AttemptStatus   AttemptStatus   // The recorded attempt status, if relevant to the fact.
	BindingRevision BindingRevision // The recorded binding, if relevant to the fact.
	RecordedAt      time.Time       // Record order is independent of this timestamp.
}
