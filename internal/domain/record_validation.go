package domain

import (
	"cmp"
	"fmt"
	"slices"
)

// Validate checks the models and relationships in a job snapshot.
func (r JobRecord) Validate() error {
	if err := r.job.Validate(); err != nil {
		return fmt.Errorf("Job: %w", err)
	}
	attempts, err := r.validateAttempts()
	if err != nil {
		return err
	}
	current := attempts[r.job.CurrentAttemptID]
	if current == nil {
		return invalid("INV-02", "Job.CurrentAttemptID", "must refer to an attempt in this job")
	}
	if current.Generation != Generation(len(r.attempts)) {
		return invalid("INV-03", "Job.CurrentAttemptID", "must refer to the latest generation")
	}
	if err := r.validateCurrentAttempt(current); err != nil {
		return err
	}
	return r.validateEvents(attempts)
}

func (r JobRecord) validateAttempts() (map[AttemptID]*Attempt, error) {
	count := len(r.attempts)
	if count == 0 {
		return nil, invalid("INV-02", "Attempts", "must contain the first attempt")
	}
	if int64(count) > r.job.RetryPolicy.MaxAttempts {
		return nil, invalid("INV-03", "Job.RetryPolicy.MaxAttempts", "is exceeded by the attempt history")
	}
	byID := make(map[AttemptID]*Attempt, count)
	generations := make(map[Generation]struct{}, count)
	for i := range r.attempts {
		attempt := &r.attempts[i]
		if err := attempt.Validate(); err != nil {
			return nil, fmt.Errorf("Attempts[%d]: %w", i, err)
		}
		if attempt.JobID != r.job.ID {
			return nil, invalid("INV-02", fmt.Sprintf("Attempts[%d].JobID", i), "must match the job")
		}
		if _, exists := byID[attempt.ID]; exists {
			return nil, invalid("INV-01", fmt.Sprintf("Attempts[%d].ID", i), "duplicates an attempt ID in this job")
		}
		if _, exists := generations[attempt.Generation]; exists {
			return nil, invalid("INV-03", fmt.Sprintf("Attempts[%d].Generation", i), "duplicates a generation in this job")
		}
		if attempt.Generation > Generation(count) {
			return nil, invalid("INV-03", fmt.Sprintf("Attempts[%d].Generation", i), "falls outside the contiguous generation range")
		}
		if attempt.Generation < Generation(count) {
			if !attempt.Status.IsTerminal() || attempt.Status == AttemptSucceeded {
				return nil, invalid("INV-04", fmt.Sprintf("Attempts[%d].Status", i), "an earlier attempt must have a terminal outcome other than success")
			}
			if attempt.Status == AttemptCancelled && attempt.Termination.Reason.Kind != TerminationStoppedByAgent {
				return nil, invalid("INV-04", fmt.Sprintf("Attempts[%d].Termination.Reason.Kind", i), "user cancellation cannot precede another attempt")
			}
		}
		byID[attempt.ID] = attempt
		generations[attempt.Generation] = struct{}{}
	}
	return byID, nil
}

func (r JobRecord) validateCurrentAttempt(attempt *Attempt) error {
	job := r.job
	if !allowsCurrentAttemptStatus(job.Status, attempt.Status) {
		return invalid("INV-06", "CurrentAttempt.Status", "is incompatible with the job status")
	}
	if attempt.Status == AttemptCancelled && job.Status != JobCancelled && attempt.Termination.Reason.Kind != TerminationStoppedByAgent {
		return invalid("INV-08", "CurrentAttempt.Termination.Reason.Kind", "user cancellation requires a cancelled job")
	}

	hasAttemptsLeft := int64(attempt.Generation) < job.RetryPolicy.MaxAttempts
	if job.Status == JobRetryWait || (job.Status == JobCancelling && attempt.Status.IsTerminal()) {
		if !hasAttemptsLeft {
			return invalid("INV-07", "Job.RetryPolicy.MaxAttempts", "must allow another attempt for a retryable outcome awaiting retry or cancellation")
		}
	}
	if job.Status == JobFailed && attempt.Status == AttemptLost && hasAttemptsLeft {
		return invalid("INV-07", "Job.Status", "a lost attempt requires retry while attempts remain")
	}
	if job.Status == JobCancelled && attempt.Status == AttemptFailed &&
		attempt.Termination.Reason.Kind == TerminationRejectedBeforeStart && !hasAttemptsLeft {
		return invalid("INV-08", "Job.Status", "cancellation can preserve a pre-start rejection only when the attempt could enter retry wait")
	}
	if job.Status == JobRetryWait {
		schedule := job.RetrySchedule
		if !schedule.DecidedAt.Equal(attempt.Termination.DecidedAt) {
			return invalid("INV-07", "Job.RetrySchedule.DecidedAt", "must equal the current attempt's termination decision time")
		}
		if !schedule.NotBefore.Equal(schedule.DecidedAt.Add(job.RetryPolicy.Delay)) {
			return invalid("INV-07", "Job.RetrySchedule.NotBefore", "must equal the decision time plus the stored retry delay")
		}
	}
	return nil
}

func allowsCurrentAttemptStatus(job JobStatus, attempt AttemptStatus) bool {
	switch job {
	case JobQueued:
		return attempt == AttemptCreated || attempt == AttemptStarting
	case JobRunning:
		return attempt == AttemptRunning
	case JobRetryWait:
		return isRetryWaitAttemptStatus(attempt)
	case JobCancelling:
		return attempt == AttemptCreated || attempt == AttemptStarting || attempt == AttemptRunning || isRetryWaitAttemptStatus(attempt)
	case JobSucceeded:
		return attempt == AttemptSucceeded
	case JobFailed:
		return attempt == AttemptFailed || attempt == AttemptLost || attempt == AttemptCancelled
	case JobTimedOut:
		return attempt == AttemptTimedOut
	case JobCancelled:
		return attempt.IsTerminal()
	default:
		return false
	}
}

func isRetryWaitAttemptStatus(attempt AttemptStatus) bool {
	return attempt == AttemptFailed || attempt == AttemptTimedOut || attempt == AttemptLost || attempt == AttemptCancelled
}

func (r JobRecord) validateEvents(attempts map[AttemptID]*Attempt) error {
	seen := make(map[EventID]struct{}, len(r.events))
	created := make(map[AttemptID]struct{}, len(attempts))
	accepted := false
	for i, event := range r.events {
		if err := event.Validate(); err != nil {
			return fmt.Errorf("Events[%d]: %w", i, err)
		}
		if event.JobID != r.job.ID {
			return invalid("INV-14", fmt.Sprintf("Events[%d].JobID", i), "must match the job")
		}
		if _, exists := seen[event.ID]; exists {
			return invalid("INV-01", fmt.Sprintf("Events[%d].ID", i), "duplicates an event ID in this job")
		}
		seen[event.ID] = struct{}{}
		if event.AttemptID != nil {
			attempt := attempts[*event.AttemptID]
			if attempt == nil {
				return invalid("INV-14", fmt.Sprintf("Events[%d].AttemptID", i), "must refer to an attempt in this job")
			}
			if event.Kind == EventJobAccepted && attempt.Generation != InitialGeneration {
				return invalid("INV-14", fmt.Sprintf("Events[%d].AttemptID", i), "job acceptance can only refer to the first attempt")
			}
			if event.BindingRevision != 0 {
				if err := validateEventBinding(event, attempt); err != nil {
					return fmt.Errorf("Events[%d]: %w", i, err)
				}
			}
			if event.AttemptStatus.IsTerminal() && event.AttemptStatus != attempt.Status {
				return invalid("INV-10", fmt.Sprintf("Events[%d].AttemptStatus", i), "terminal event status must match the referenced attempt's status")
			}
			if event.Kind == EventAttemptCreated {
				created[attempt.ID] = struct{}{}
			}
		}
		// Job.Validate ties the presence of cancellation intent to the job status.
		if event.Kind == EventJobCancellationRequested && r.job.CancelRequestedAt == nil {
			return invalid("INV-08", fmt.Sprintf("Events[%d].Kind", i), "cancellation event requires the job's recorded cancellation intent")
		}
		if event.JobStatus.IsTerminal() && event.JobStatus != r.job.Status {
			return invalid("INV-10", fmt.Sprintf("Events[%d].JobStatus", i), "terminal event status must match the job's status")
		}
		if event.Kind == EventJobAccepted {
			accepted = true
		}
	}
	if !accepted {
		return invalid("INV-14", "Events", "must contain a job acceptance event")
	}
	for i, attempt := range r.attempts {
		if _, exists := created[attempt.ID]; !exists {
			return invalid("INV-14", "Events", fmt.Sprintf("must contain a creation event for Attempts[%d]", i))
		}
	}
	return nil
}

func validateEventBinding(event Event, attempt *Attempt) error {
	index, found := slices.BinarySearchFunc(attempt.Bindings, event.BindingRevision, func(binding AttemptBinding, revision BindingRevision) int {
		return cmp.Compare(binding.Revision, revision)
	})
	if !found {
		return invalid("INV-14", "BindingRevision", "must refer to a binding in the attempt history")
	}
	switch event.Kind {
	case EventAttemptBindingReselected:
		if index == 0 {
			return invalid("INV-14", "BindingRevision", "a reselection must refer to a binding after the initial one")
		}
	case EventAttemptDispatchAuthorized:
		if attempt.Bindings[index].DispatchAuthorizedAt == nil {
			return invalid("INV-14", "BindingRevision", "must refer to a binding with dispatch authorization")
		}
	}
	return nil
}
