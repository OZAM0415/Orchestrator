package domain

import "slices"

// JobRecord is an owned snapshot of a job and its attempt and event histories.
type JobRecord struct {
	job      Job
	attempts []Attempt
	events   []Event
}

// NewJobRecord snapshots the supplied data in its existing order without validating it.
func NewJobRecord(job Job, attempts []Attempt, events []Event) JobRecord {
	return JobRecord{job: cloneJob(job), attempts: cloneAttempts(attempts), events: cloneEvents(events)}
}

// Job returns a detached copy of the job.
func (r JobRecord) Job() Job {
	return cloneJob(r.job)
}

// Attempts returns detached copies of the attempts in their stored order.
func (r JobRecord) Attempts() []Attempt {
	return cloneAttempts(r.attempts)
}

// Events returns detached copies of the events in their stored order.
func (r JobRecord) Events() []Event {
	return cloneEvents(r.events)
}

// CurrentAttempt returns a detached copy of the attempt identified by the job's current reference.
func (r JobRecord) CurrentAttempt() (Attempt, bool) {
	if id := r.job.CurrentAttemptID; id.IsValid() {
		for _, attempt := range r.attempts {
			if attempt.ID == id {
				return attempt.clone(), true
			}
		}
	}
	return Attempt{}, false
}

func cloneJob(job Job) Job {
	job.RetrySchedule = clonePtr(job.RetrySchedule)
	job.CancelRequestedAt = clonePtr(job.CancelRequestedAt)
	job.FinalizedAt = clonePtr(job.FinalizedAt)
	return job
}

func cloneAttempts(attempts []Attempt) []Attempt {
	cloned := slices.Clone(attempts)
	for i, attempt := range cloned {
		cloned[i] = attempt.clone()
	}
	return cloned
}

func cloneEvents(events []Event) []Event {
	cloned := slices.Clone(events)
	for i := range cloned {
		cloned[i].AttemptID = clonePtr(cloned[i].AttemptID)
	}
	return cloned
}

func clonePtr[T any](value *T) *T {
	if value == nil {
		return nil
	}
	clone := *value
	return &clone
}
