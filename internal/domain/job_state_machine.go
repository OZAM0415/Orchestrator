package domain

import (
	"fmt"
	"time"
)

// InitialJobInput supplies the identifiers, policy, and Manager time for a new job.
type InitialJobInput struct {
	JobID                 JobID
	AttemptID             AttemptID
	JobAcceptedEventID    EventID
	AttemptCreatedEventID EventID
	Execution             ExecutionSpec
	RetryPolicy           RetryPolicy
	At                    time.Time
}

// NewInitialJobRecord returns a validated admission candidate with its first attempt and events.
func NewInitialJobRecord(input InitialJobInput) (JobRecord, error) {
	job := Job{
		ID: input.JobID, Status: JobQueued, CurrentAttemptID: input.AttemptID,
		Execution: input.Execution, RetryPolicy: input.RetryPolicy,
		CreatedAt: input.At, UpdatedAt: input.At,
	}
	attempt := newCreatedAttempt(input.JobID, input.AttemptID, InitialGeneration, input.At)
	events := []Event{
		{ID: input.JobAcceptedEventID, JobID: input.JobID, Kind: EventJobAccepted,
			JobStatus: JobQueued, RecordedAt: input.At},
		{ID: input.AttemptCreatedEventID, JobID: input.JobID, AttemptID: &attempt.ID, Kind: EventAttemptCreated,
			JobStatus: JobQueued, AttemptStatus: AttemptCreated, RecordedAt: input.At},
	}
	record := NewJobRecord(job, []Attempt{attempt}, events)
	if err := record.Validate(); err != nil {
		return JobRecord{}, fmt.Errorf("initial job record: %w", err)
	}
	return record, nil
}

// RetryDecision is the outcome of classifying an attempt under a retry policy.
type RetryDecision uint8

const (
	RetryUnassessed RetryDecision = iota
	RetryAllowed
	RetryDenied
)

// RetryAssessment ties a policy decision to the terminal attempt it classified.
type RetryAssessment struct {
	Decision      RetryDecision
	PolicyVersion string
	JobID         JobID
	AttemptID     AttemptID
	Generation    Generation
	Status        AttemptStatus
	Reason        TerminationReason
}

// PlanCancelRequest returns a job candidate and whether it records the first cancellation intent.
// On error the candidate must be discarded.
func (r JobRecord) PlanCancelRequest(at time.Time) (Job, bool, error) {
	if err := r.Validate(); err != nil {
		return Job{}, false, err
	}
	if r.job.Status.IsTerminal() || r.job.Status == JobCancelling {
		return r.Job(), false, nil
	}
	job, err := transitionJob(r.job, JobCancelling, at)
	if err != nil {
		return Job{}, false, err
	}
	job.CancelRequestedAt = &at
	job.RetrySchedule = nil
	if err := job.Validate(); err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

// PlanCancelCompletion completes cancellation from a terminal attempt already in the snapshot.
// A newly observed terminal result is handled by PlanAttemptObservation. On error discard the candidate.
func (r JobRecord) PlanCancelCompletion(at time.Time) (Job, bool, error) {
	if err := r.Validate(); err != nil {
		return Job{}, false, err
	}
	if r.job.Status == JobCancelled {
		return r.Job(), false, nil
	}
	if r.job.Status != JobCancelling {
		return Job{}, false, invalid("INV-08", "Job.Status", "cancellation completion requires a cancelling job")
	}
	if !r.findJobAttempt(r.job.CurrentAttemptID).Status.IsTerminal() {
		return Job{}, false, invalid("INV-08", "CurrentAttempt.Status", "cancellation completion requires an already terminal attempt")
	}
	job, err := transitionJob(r.job, JobCancelled, at)
	if err != nil {
		return Job{}, false, err
	}
	if err := job.Validate(); err != nil {
		return Job{}, false, err
	}
	return job, true, nil
}

// PlanRetry returns a queued job and its new attempt as one proposed change.
// On error both candidates must be discarded.
func (r JobRecord) PlanRetry(expectedID AttemptID, expectedGeneration Generation, newID AttemptID, retry RetryAssessment, at time.Time) (Job, Attempt, error) {
	if err := r.Validate(); err != nil {
		return Job{}, Attempt{}, err
	}
	if r.job.Status != JobRetryWait {
		return Job{}, Attempt{}, invalid("INV-07", "Job.Status", "retry requires a job in retry wait")
	}
	current := r.findJobAttempt(r.job.CurrentAttemptID)
	if current.ID != expectedID || current.Generation != expectedGeneration {
		return Job{}, Attempt{}, invalid("INV-03", "CurrentAttempt", "must match the expected attempt and generation")
	}
	if at.IsZero() {
		return Job{}, Attempt{}, invalid("INV-13", "At", "must be set for a retry")
	}
	if at.Before(r.job.RetrySchedule.NotBefore) {
		return Job{}, Attempt{}, invalid("INV-07", "Job.RetrySchedule.NotBefore", "the retry is not due")
	}
	generation, err := nextRetryGeneration(current.Generation, r.job.RetryPolicy.MaxAttempts)
	if err != nil {
		return Job{}, Attempt{}, err
	}
	eligible, err := retryEligible(r.job, *current, retry)
	if err != nil {
		return Job{}, Attempt{}, err
	}
	if !eligible {
		return Job{}, Attempt{}, invalid("INV-07", "RetryAssessment.Decision", "the current outcome does not permit retry")
	}
	if !newID.IsValid() || r.findJobAttempt(newID) != nil {
		return Job{}, Attempt{}, invalid("INV-01", "NewAttemptID", "must be nonempty and unused in the job history")
	}
	job, err := transitionJob(r.job, JobQueued, at)
	if err != nil {
		return Job{}, Attempt{}, err
	}
	job.CurrentAttemptID = newID
	job.RetrySchedule = nil
	if err := job.Validate(); err != nil {
		return Job{}, Attempt{}, err
	}
	return job, newCreatedAttempt(job.ID, newID, generation, at), nil
}

// CheckStartEligibility checks job-level eligibility for the current attempt.
// The caller must check binding and dispatch guards before authorizing any execution.
func (r JobRecord) CheckStartEligibility(expectedID AttemptID, expectedGeneration Generation) error {
	if err := r.Validate(); err != nil {
		return err
	}
	_, err := r.startEligibleAttempt(expectedID, expectedGeneration)
	return err
}

// startEligibleAttempt expects a validated snapshot and returns a read-only view.
func (r JobRecord) startEligibleAttempt(expectedID AttemptID, expectedGeneration Generation) (*Attempt, error) {
	if r.job.Status != JobQueued {
		return nil, invalid("INV-17", "Job.Status", "start requires a queued job without cancellation intent")
	}
	current := r.findJobAttempt(r.job.CurrentAttemptID)
	if current.ID != expectedID || current.Generation != expectedGeneration {
		return nil, invalid("INV-17", "CurrentAttempt", "must match the expected attempt and generation")
	}
	return current, nil
}

func (r JobRecord) findJobAttempt(id AttemptID) *Attempt {
	for i := range r.attempts {
		if r.attempts[i].ID == id {
			return &r.attempts[i]
		}
	}
	return nil
}

func newCreatedAttempt(jobID JobID, id AttemptID, generation Generation, at time.Time) Attempt {
	return Attempt{ID: id, JobID: jobID, Generation: generation, Status: AttemptCreated, CreatedAt: at, UpdatedAt: at}
}

func nextRetryGeneration(current Generation, maxAttempts int64) (Generation, error) {
	if !current.IsValid() {
		return 0, invalid("INV-03", "CurrentAttempt.Generation", "must be positive")
	}
	if int64(current) >= maxAttempts {
		return 0, invalid("INV-07", "Job.RetryPolicy.MaxAttempts", "the attempt budget is exhausted")
	}
	return current + 1, nil
}

func retryEligible(job Job, attempt Attempt, assessment RetryAssessment) (bool, error) {
	if int64(attempt.Generation) >= job.RetryPolicy.MaxAttempts {
		return false, nil
	}
	if attempt.Status == AttemptLost {
		return true, nil
	}
	if attempt.Termination == nil || attempt.Termination.Reason == nil || !isRetryWaitAttemptStatus(attempt.Status) {
		return false, invalid("INV-07", "CurrentAttempt.Termination", "retry assessment requires a failure outcome")
	}
	reason := attempt.Termination.Reason
	if attempt.Status == AttemptCancelled && reason.Kind != TerminationStoppedByAgent {
		return false, nil
	}
	if assessment.Decision != RetryAllowed && assessment.Decision != RetryDenied {
		return false, invalid("INV-07", "RetryAssessment.Decision", "must contain an explicit retry decision")
	}
	if assessment.PolicyVersion != job.RetryPolicy.Version {
		return false, invalid("INV-05", "RetryAssessment.PolicyVersion", "must match the job's stored policy version")
	}
	if assessment.JobID != job.ID || assessment.AttemptID != attempt.ID || assessment.Generation != attempt.Generation ||
		assessment.Status != attempt.Status || !matchesAssessedReason(assessment.Reason, *reason) {
		return false, invalid("INV-07", "RetryAssessment", "must refer to the current attempt and its terminal outcome")
	}
	return assessment.Decision == RetryAllowed, nil
}

func matchesAssessedReason(assessed, actual TerminationReason) bool {
	if assessed.Kind != actual.Kind || assessed.Code != actual.Code {
		return false
	}
	if assessed.Details == nil || actual.Details == nil {
		return assessed.Details == nil && actual.Details == nil
	}
	return *assessed.Details == *actual.Details
}

func transitionJob(job Job, target JobStatus, at time.Time) (Job, error) {
	if !allowsJobTransition(job.Status, target) {
		return Job{}, invalid("INV-06", "Job.Status", "does not permit the requested transition")
	}
	if at.IsZero() {
		return Job{}, invalid("INV-13", "At", "must be set for a job state change")
	}
	job = cloneJob(job)
	job.Status = target
	job.UpdatedAt = at
	if target.IsTerminal() {
		job.FinalizedAt = &at
	}
	return job, nil
}

func allowsJobTransition(from, to JobStatus) bool {
	switch from {
	case JobQueued:
		return to == JobRunning || to == JobSucceeded || to == JobRetryWait ||
			to == JobFailed || to == JobTimedOut || to == JobCancelling
	case JobRunning:
		return to == JobSucceeded || to == JobRetryWait || to == JobFailed ||
			to == JobTimedOut || to == JobCancelling
	case JobRetryWait:
		return to == JobQueued || to == JobCancelling
	case JobCancelling:
		return to == JobCancelled
	default:
		return false
	}
}
