package domain

import (
	"fmt"
	"time"
)

// ObservationEffect describes which models a later integration step would apply.
type ObservationEffect uint8

const (
	ObservationUnchanged ObservationEffect = iota
	ObservationAttemptOnly
	ObservationJobAndAttempt
)

// PlanAttemptObservation returns detached change candidates from verified facts.
// An unchanged observation returns no attempt candidate. On error, discard
// both candidates. A change still requires integration and storage confirmation.
func (r JobRecord) PlanAttemptObservation(obs AttemptObservation, retry RetryAssessment, at time.Time) (Job, Attempt, ObservationEffect, error) {
	if err := r.Validate(); err != nil {
		return Job{}, Attempt{}, ObservationUnchanged, fmt.Errorf("confirmed record: %w", err)
	}
	confirmed, historical, err := r.observationTarget(obs)
	if err != nil {
		return Job{}, Attempt{}, ObservationUnchanged, err
	}
	if historical {
		return r.Job(), Attempt{}, ObservationUnchanged, nil
	}
	proposed, changed, err := planObservedAttempt(r.job, *confirmed, obs, at)
	if err != nil {
		return Job{}, Attempt{}, ObservationUnchanged, fmt.Errorf("attempt observation: %w", err)
	}
	if !changed {
		return r.Job(), Attempt{}, ObservationUnchanged, nil
	}

	target := r.job.Status
	if proposed.Status.IsTerminal() {
		target, err = jobStatusFromTermination(r.job, proposed, retry)
		if err != nil {
			return Job{}, Attempt{}, ObservationUnchanged, err
		}
	} else if target == JobQueued && proposed.Status == AttemptRunning {
		target = JobRunning
	}
	if target == r.job.Status {
		if err := r.validateCurrentAttempt(&proposed); err != nil {
			return Job{}, Attempt{}, ObservationUnchanged, fmt.Errorf("candidate job and attempt: %w", err)
		}
		return r.Job(), proposed, ObservationAttemptOnly, nil
	}
	job, effect, err := r.jobObservationCandidate(proposed, target, at)
	if err != nil {
		return Job{}, Attempt{}, ObservationUnchanged, err
	}
	return job, proposed, effect, nil
}

func jobStatusFromTermination(job Job, proposed Attempt, retry RetryAssessment) (JobStatus, error) {
	if job.Status == JobCancelling {
		if proposed.Status == AttemptFailed && proposed.Termination.Reason.Kind == TerminationRejectedBeforeStart {
			return "", invalid("INV-08", "Observation.Proposed.Termination.Reason", "a pre-start rejection after cancellation requires a cancelled attempt candidate")
		}
		return JobCancelled, nil
	}
	if proposed.Status == AttemptSucceeded {
		return JobSucceeded, nil
	}
	if proposed.Status == AttemptCancelled && proposed.Termination.Reason.Kind != TerminationStoppedByAgent {
		return "", invalid("INV-08", "Observation.Proposed.Termination.Reason", "user cancellation requires a confirmed cancellation intent")
	}
	if int64(proposed.Generation) < job.RetryPolicy.MaxAttempts {
		allowed, err := retryEligible(job, proposed, retry)
		if err != nil {
			return "", err
		}
		if allowed {
			return JobRetryWait, nil
		}
	}
	if proposed.Status == AttemptTimedOut {
		return JobTimedOut, nil
	}
	return JobFailed, nil
}

func (r JobRecord) jobObservationCandidate(proposed Attempt, target JobStatus, at time.Time) (Job, ObservationEffect, error) {
	next, err := transitionJob(r.job, target, at)
	if err != nil {
		return Job{}, ObservationUnchanged, err
	}
	if target == JobRetryWait {
		decidedAt := proposed.Termination.DecidedAt
		next.RetrySchedule = &RetrySchedule{DecidedAt: decidedAt, NotBefore: decidedAt.Add(next.RetryPolicy.Delay)}
	}
	if err := next.Validate(); err != nil {
		return Job{}, ObservationUnchanged, fmt.Errorf("candidate job: %w", err)
	}
	if err := (JobRecord{job: next}).validateCurrentAttempt(&proposed); err != nil {
		return Job{}, ObservationUnchanged, fmt.Errorf("candidate job and attempt: %w", err)
	}
	return next, ObservationJobAndAttempt, nil
}
