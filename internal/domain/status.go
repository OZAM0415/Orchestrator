package domain

// JobStatus is the recorded state of a Job.
type JobStatus string

const (
	JobQueued     JobStatus = "QUEUED"
	JobRunning    JobStatus = "RUNNING"
	JobRetryWait  JobStatus = "RETRY_WAIT"
	JobCancelling JobStatus = "CANCELLING"
	JobSucceeded  JobStatus = "SUCCEEDED"
	JobFailed     JobStatus = "FAILED"
	JobTimedOut   JobStatus = "TIMED_OUT"
	JobCancelled  JobStatus = "CANCELLED"
)

// IsValid reports whether s is a defined Job status.
func (s JobStatus) IsValid() bool {
	switch s {
	case JobQueued, JobRunning, JobRetryWait, JobCancelling:
		return true
	default:
		return s.IsTerminal()
	}
}

// IsTerminal reports whether s is a defined terminal Job status.
func (s JobStatus) IsTerminal() bool {
	switch s {
	case JobSucceeded, JobFailed, JobTimedOut, JobCancelled:
		return true
	default:
		return false
	}
}

// AttemptStatus is the recorded state of an Attempt.
type AttemptStatus string

const (
	AttemptCreated   AttemptStatus = "CREATED"
	AttemptStarting  AttemptStatus = "STARTING"
	AttemptRunning   AttemptStatus = "RUNNING"
	AttemptSucceeded AttemptStatus = "SUCCEEDED"
	AttemptFailed    AttemptStatus = "FAILED"
	AttemptTimedOut  AttemptStatus = "TIMED_OUT"
	AttemptCancelled AttemptStatus = "CANCELLED"
	AttemptLost      AttemptStatus = "LOST"
)

// IsValid reports whether s is a defined Attempt status.
func (s AttemptStatus) IsValid() bool {
	switch s {
	case AttemptCreated, AttemptStarting, AttemptRunning:
		return true
	default:
		return s.IsTerminal()
	}
}

// IsTerminal reports whether s is a defined terminal Attempt status.
func (s AttemptStatus) IsTerminal() bool {
	switch s {
	case AttemptSucceeded, AttemptFailed, AttemptTimedOut, AttemptCancelled, AttemptLost:
		return true
	default:
		return false
	}
}
