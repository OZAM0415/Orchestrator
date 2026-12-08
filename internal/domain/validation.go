package domain

import "fmt"

// Validate checks the execution fields shared by module contracts.
func (spec ExecutionSpec) Validate() error {
	switch {
	case spec.Module == "":
		return invalid("INV-05", "Module", "is required")
	case spec.ModuleVersion == "":
		return invalid("INV-05", "ModuleVersion", "is required")
	case spec.Backend == "":
		return invalid("INV-05", "Backend", "is required")
	case spec.Timeout <= 0:
		return invalid("INV-05", "Timeout", "must be positive")
	default:
		return nil
	}
}

// Validate checks the persisted policy fields without interpreting policy versions.
func (policy RetryPolicy) Validate() error {
	switch {
	case policy.Version == "":
		return invalid("INV-05", "Version", "is required")
	case policy.MaxAttempts < 1:
		return invalid("INV-05", "MaxAttempts", "must include at least the initial attempt")
	case policy.Delay < 0:
		return invalid("INV-05", "Delay", "must be nonnegative")
	default:
		return nil
	}
}

// Validate checks the job's own fields and their consistency with its status.
func (job Job) Validate() error {
	switch {
	case !job.ID.IsValid():
		return invalid("INV-01", "ID", "is required")
	case !job.Status.IsValid():
		return invalid("INV-06", "Status", "must be a defined job status")
	case !job.CurrentAttemptID.IsValid():
		return invalid("INV-02", "CurrentAttemptID", "is required")
	}
	if err := job.Execution.Validate(); err != nil {
		return fmt.Errorf("Execution: %w", err)
	}
	if err := job.RetryPolicy.Validate(); err != nil {
		return fmt.Errorf("RetryPolicy: %w", err)
	}

	hasCancellation := job.Status == JobCancelling || job.Status == JobCancelled
	switch {
	case job.CreatedAt.IsZero():
		return invalid("INV-13", "CreatedAt", "is required")
	case job.UpdatedAt.IsZero():
		return invalid("INV-13", "UpdatedAt", "is required")
	case hasCancellation && job.CancelRequestedAt == nil:
		return invalid("INV-08", "CancelRequestedAt", "is required for a cancelling or cancelled job")
	case !hasCancellation && job.CancelRequestedAt != nil:
		return invalid("INV-08", "CancelRequestedAt", "is only allowed for a cancelling or cancelled job")
	case job.CancelRequestedAt != nil && job.CancelRequestedAt.IsZero():
		return invalid("INV-13", "CancelRequestedAt", "must be nonzero when provided")
	case job.Status.IsTerminal() && job.FinalizedAt == nil:
		return invalid("INV-06", "FinalizedAt", "is required for a terminal job")
	case !job.Status.IsTerminal() && job.FinalizedAt != nil:
		return invalid("INV-06", "FinalizedAt", "is only allowed for a terminal job")
	case job.FinalizedAt != nil && job.FinalizedAt.IsZero():
		return invalid("INV-13", "FinalizedAt", "must be nonzero when provided")
	}

	schedule := job.RetrySchedule
	switch {
	case job.Status == JobRetryWait && schedule == nil:
		return invalid("INV-07", "RetrySchedule", "is required in retry wait")
	case job.Status != JobRetryWait && schedule != nil:
		return invalid("INV-07", "RetrySchedule", "is only allowed in retry wait")
	case schedule == nil:
		return nil
	case schedule.DecidedAt.IsZero():
		return invalid("INV-07", "RetrySchedule.DecidedAt", "is required")
	case schedule.NotBefore.IsZero():
		return invalid("INV-07", "RetrySchedule.NotBefore", "is required")
	case schedule.NotBefore.Before(schedule.DecidedAt):
		return invalid("INV-07", "RetrySchedule.NotBefore", "must be at or after the retry decision")
	default:
		return nil
	}
}

// Validate checks an event's fields. JobRecord validates its references.
func (event Event) Validate() error {
	switch {
	case !event.ID.IsValid():
		return invalid("INV-01", "ID", "is required")
	case !event.JobID.IsValid():
		return invalid("INV-01", "JobID", "is required")
	case event.RecordedAt.IsZero():
		return invalid("INV-13", "RecordedAt", "is required")
	}

	needsAttempt := event.AttemptStatus != "" || event.BindingRevision != 0
	switch event.Kind {
	case EventAttemptCreated, EventAttemptBindingReselected, EventAttemptDispatchAuthorized, EventAttemptStatusChanged:
		needsAttempt = true
	case EventJobAccepted, EventJobStatusChanged, EventJobCancellationRequested:
	default:
		return invalid("INV-14", "Kind", "must be a defined event kind")
	}

	switch {
	case needsAttempt && event.AttemptID == nil:
		return invalid("INV-14", "AttemptID", "is required for an attempt event or reference")
	case event.AttemptID != nil && !event.AttemptID.IsValid():
		return invalid("INV-01", "AttemptID", "must be nonempty when provided")
	case (event.Kind == EventAttemptBindingReselected || event.Kind == EventAttemptDispatchAuthorized) && event.BindingRevision == 0:
		return invalid("INV-14", "BindingRevision", "is required for a binding event")
	case (event.Kind == EventJobStatusChanged || event.JobStatus != "") && !event.JobStatus.IsValid():
		return invalid("INV-14", "JobStatus", "must be a defined job status")
	case (event.Kind == EventAttemptStatusChanged || event.AttemptStatus != "") && !event.AttemptStatus.IsValid():
		return invalid("INV-14", "AttemptStatus", "must be a defined attempt status")
	}
	switch event.Kind {
	case EventJobAccepted, EventAttemptCreated:
		switch {
		case event.JobStatus != "" && event.JobStatus != JobQueued:
			return invalid("INV-14", "JobStatus", "must be QUEUED when recorded at job acceptance or attempt creation")
		case event.AttemptStatus != "" && event.AttemptStatus != AttemptCreated:
			return invalid("INV-14", "AttemptStatus", "must be CREATED when recorded at job acceptance or attempt creation")
		case event.BindingRevision != 0:
			return invalid("INV-14", "BindingRevision", "must be absent at job acceptance or attempt creation")
		}
	case EventAttemptBindingReselected, EventAttemptDispatchAuthorized:
		switch {
		case event.JobStatus != "" && event.JobStatus != JobQueued:
			return invalid("INV-14", "JobStatus", "must be QUEUED when recorded for binding reselection or dispatch authorization")
		case event.AttemptStatus != "" && event.AttemptStatus != AttemptStarting:
			return invalid("INV-14", "AttemptStatus", "must be STARTING when recorded for binding reselection or dispatch authorization")
		}
	}
	return nil
}

func invalid(inv, path, reason string) error {
	return fmt.Errorf("%s %s: %s", inv, path, reason)
}
