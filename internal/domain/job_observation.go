package domain

import (
	"fmt"
	"slices"
	"time"
)

// AttemptObservation describes an observation whose evidence and proposed attempt
// change were reviewed before planning its effect on the job. The separate
// identifiers belong to the original report. A local cancellation before any
// binding uses revision zero and an empty agent instance ID.
type AttemptObservation struct {
	JobID           JobID
	AttemptID       AttemptID
	Generation      Generation
	BindingRevision BindingRevision
	AgentInstanceID AgentInstanceID
	Proposed        Attempt
	Comparison      ObservationComparison
}

// ObservationComparison records the caller's comparison with confirmed facts.
type ObservationComparison uint8

const (
	ObservationNew ObservationComparison = iota
	ObservationEquivalent
	ObservationConflicting
)

// ObservationEffect describes which models a later integration step would apply.
type ObservationEffect uint8

const (
	ObservationUnchanged ObservationEffect = iota
	ObservationAttemptOnly
	ObservationJobAndAttempt
)

// PlanAttemptObservation returns a detached job and the proposed observation
// effect. With an error, the caller must discard the candidate. A change still
// requires integration with the attempt and events and confirmation by storage.
func (r JobRecord) PlanAttemptObservation(obs AttemptObservation, retry RetryAssessment, at time.Time) (Job, ObservationEffect, error) {
	if err := r.Validate(); err != nil {
		return Job{}, ObservationUnchanged, fmt.Errorf("confirmed record: %w", err)
	}
	confirmed, historical, err := r.observationTarget(obs)
	if err != nil {
		return Job{}, ObservationUnchanged, err
	}
	if historical {
		return r.Job(), ObservationUnchanged, nil
	}
	proposed := obs.Proposed
	if err := proposed.Validate(); err != nil {
		return Job{}, ObservationUnchanged, fmt.Errorf("proposed attempt: %w", err)
	}
	if confirmed.Status.IsTerminal() {
		if !proposed.Status.IsTerminal() || agreesWithConfirmedTermination(*confirmed, proposed, obs.Comparison) {
			return r.Job(), ObservationUnchanged, nil
		}
		return Job{}, ObservationUnchanged, invalid("INV-10", "Observation.Proposed.Termination", "conflicts with the confirmed terminal result")
	}
	if err := checkObservationChange(*confirmed, obs); err != nil {
		return Job{}, ObservationUnchanged, err
	}
	if obs.Comparison == ObservationEquivalent ||
		(proposed.Status == confirmed.Status && slices.EqualFunc(proposed.Bindings, confirmed.Bindings, sameObservationBinding)) {
		return r.Job(), ObservationUnchanged, nil
	}
	if !proposed.Status.IsTerminal() {
		if r.job.Status == JobQueued && proposed.Status == AttemptRunning {
			return r.jobObservationCandidate(proposed, JobRunning, at)
		}
		if !allowsCurrentAttemptStatus(r.job.Status, proposed.Status) {
			return Job{}, ObservationUnchanged, invalid("INV-06", "Observation.Proposed.Status", "is incompatible with the current job status")
		}
		if at.IsZero() {
			return Job{}, ObservationUnchanged, invalid("INV-13", "At", "is required when planning an observation change")
		}
		return r.Job(), ObservationAttemptOnly, nil
	}

	target, err := jobStatusFromTermination(r.job, proposed, retry)
	if err != nil {
		return Job{}, ObservationUnchanged, err
	}
	return r.jobObservationCandidate(proposed, target, at)
}

func (r JobRecord) observationTarget(obs AttemptObservation) (*Attempt, bool, error) {
	switch {
	case obs.JobID != r.job.ID || obs.Proposed.JobID != obs.JobID:
		return nil, false, invalid("INV-02", "Observation.JobID", "must match the job and the proposed attempt")
	case obs.Proposed.ID != obs.AttemptID:
		return nil, false, invalid("INV-10", "Observation.AttemptID", "must match the proposed attempt")
	case obs.Proposed.Generation != obs.Generation:
		return nil, false, invalid("INV-03", "Observation.Generation", "must match the proposed attempt")
	}
	confirmed := r.findJobAttempt(obs.AttemptID)
	if confirmed == nil {
		return nil, false, invalid("INV-02", "Observation.AttemptID", "was not found in this job")
	}
	if confirmed.Generation != obs.Generation {
		return nil, false, invalid("INV-03", "Observation.Generation", "does not match the recorded attempt")
	}
	historical := confirmed.ID != r.job.CurrentAttemptID
	if obs.BindingRevision == 0 {
		term := obs.Proposed.Termination
		if obs.AgentInstanceID != "" || len(confirmed.Bindings) != 0 || len(obs.Proposed.Bindings) != 0 ||
			obs.Proposed.Status != AttemptCancelled || term == nil || term.Evidence == nil ||
			term.Evidence.Basis != TerminationBasisNeverDispatched {
			return nil, false, invalid("INV-11", "Observation.BindingRevision", "an absent binding is only valid for local cancellation before dispatch")
		}
		return confirmed, historical, nil
	}
	if len(obs.Proposed.Bindings) == 0 {
		return nil, false, invalid("INV-11", "Observation.Proposed.Bindings", "must contain the observed binding")
	}
	latest := obs.Proposed.Bindings[len(obs.Proposed.Bindings)-1]
	if latest.Revision != obs.BindingRevision || latest.AgentInstanceID != obs.AgentInstanceID {
		return nil, false, invalid("INV-10", "Observation.Proposed.Bindings", "must match the reported binding and agent instance")
	}
	for i, binding := range confirmed.Bindings {
		if binding.Revision != obs.BindingRevision {
			continue
		}
		if binding.AgentInstanceID != obs.AgentInstanceID {
			return nil, false, invalid("INV-10", "Observation.AgentInstanceID", "must match the recorded binding")
		}
		return confirmed, historical || i != len(confirmed.Bindings)-1, nil
	}
	return nil, false, invalid("INV-10", "Observation.BindingRevision", "was not found in the attempt history")
}

func checkObservationChange(confirmed Attempt, obs AttemptObservation) error {
	proposed := obs.Proposed
	switch obs.Comparison {
	case ObservationNew:
	case ObservationEquivalent:
		if confirmed.Status != proposed.Status {
			return invalid("INV-10", "Observation.Proposed.Status", "conflicts with the equivalence of the observation")
		}
	case ObservationConflicting:
		return invalid("INV-10", "Observation.Comparison", "conflicts with confirmed attempt facts")
	default:
		return invalid("INV-10", "Observation.Comparison", "is not a known observation comparison")
	}
	if !proposed.CreatedAt.Equal(confirmed.CreatedAt) {
		return invalid("INV-13", "Observation.Proposed.CreatedAt", "must preserve the attempt creation time")
	}
	if confirmed.Status == AttemptRunning && !proposed.Status.IsTerminal() && proposed.Status != AttemptRunning {
		return invalid("INV-06", "Observation.Proposed.Status", "cannot put a running attempt back into a pre-start status")
	}
	if len(confirmed.Bindings) != len(proposed.Bindings) {
		return invalid("INV-17", "Observation.Proposed.Bindings", "cannot add or remove a binding")
	}
	if len(confirmed.Bindings) == 0 {
		return nil
	}
	last := len(confirmed.Bindings) - 1
	if !slices.EqualFunc(confirmed.Bindings[:last], proposed.Bindings[:last], sameObservationBinding) {
		return invalid("INV-17", "Observation.Proposed.Bindings", "must preserve prior bindings")
	}
	current, next := confirmed.Bindings[last], proposed.Bindings[last]
	if !current.IntentRecordedAt.Equal(next.IntentRecordedAt) {
		return invalid("INV-17", "Observation.Proposed.Bindings", "must preserve the recorded intent")
	}
	if observationRequiresDispatch(proposed) && current.DispatchAuthorizedAt == nil {
		return invalid("INV-17", "Observation.Proposed.Bindings", "requires dispatch authorization in the confirmed snapshot")
	}
	if !sameObservationTime(current.DispatchAuthorizedAt, next.DispatchAuthorizedAt) {
		return invalid("INV-17", "Observation.Proposed.Bindings", "must preserve the recorded dispatch authorization")
	}
	return checkObservationEvidence(current, next)
}

func checkObservationEvidence(current, next AttemptBinding) error {
	if (current.Admission != nil && next.Admission == nil) || (current.Transmission != nil && next.Transmission == nil) {
		return invalid("INV-11", "Observation.Proposed.Bindings", "must preserve confirmed admission and transmission")
	}
	if current.Admission != nil && current.Admission.AcceptedAt != nil &&
		!sameObservationTime(current.Admission.AcceptedAt, next.Admission.AcceptedAt) {
		return invalid("INV-13", "Observation.Proposed.Bindings.Admission.AcceptedAt", "must preserve the confirmed agent acceptance time")
	}
	if before, after := current.Transmission, next.Transmission; before != nil {
		if before.Kind == TransmissionDelivered && after.Kind == TransmissionAttempted {
			return invalid("INV-11", "Observation.Proposed.Bindings.Transmission.Kind", "must preserve confirmed delivery")
		}
		if before.Kind == after.Kind && before.ObservedAt.Equal(after.ObservedAt) && before.SentAt != nil && after.SentAt == nil {
			return invalid("INV-13", "Observation.Proposed.Bindings.Transmission.SentAt", "must preserve the known send time for the same observation")
		}
	}
	return nil
}

func observationRequiresDispatch(proposed Attempt) bool {
	if proposed.Status == AttemptRunning {
		return true
	}
	if proposed.Termination == nil {
		return false
	}
	switch proposed.Termination.Evidence.Basis {
	case TerminationBasisTerminalObservation, TerminationBasisLostWithDeliveryEvidence, TerminationBasisLostWithUncertainDispatch:
		return true
	default:
		return false
	}
}

func sameObservationTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

func sameObservationBinding(a, b AttemptBinding) bool {
	if a.Revision != b.Revision || a.AgentInstanceID != b.AgentInstanceID ||
		!a.IntentRecordedAt.Equal(b.IntentRecordedAt) || !sameObservationTime(a.DispatchAuthorizedAt, b.DispatchAuthorizedAt) {
		return false
	}
	if (a.RunRef == nil) != (b.RunRef == nil) || (a.RunRef != nil && *a.RunRef != *b.RunRef) {
		return false
	}
	return sameObservationTransmission(a.Transmission, b.Transmission) && sameObservationAdmission(a.Admission, b.Admission)
}

func sameObservationTransmission(a, b *TransmissionEvidence) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.ObservedAt.Equal(b.ObservedAt) && sameObservationTime(a.SentAt, b.SentAt)
}

func sameObservationAdmission(a, b *AdmissionEvidence) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Kind == b.Kind && a.ObservedAt.Equal(b.ObservedAt) && sameObservationTime(a.AcceptedAt, b.AcceptedAt)
}

func agreesWithConfirmedTermination(confirmed, proposed Attempt, comparison ObservationComparison) bool {
	if comparison != ObservationEquivalent || confirmed.Status != proposed.Status {
		return false
	}
	before, after := confirmed.Termination, proposed.Termination
	if (before.Result == nil) != (after.Result == nil) || (before.Reason == nil) != (after.Reason == nil) {
		return false
	}
	if before.Reason != nil && (before.Reason.Kind != after.Reason.Kind || before.Reason.Code != after.Reason.Code) {
		return false
	}
	if knownObservationTimesConflict(before.AgentEndedAt, after.AgentEndedAt) {
		return false
	}
	if len(confirmed.Bindings) != 0 {
		priorAdmission := confirmed.Bindings[len(confirmed.Bindings)-1].Admission
		newAdmission := proposed.Bindings[len(proposed.Bindings)-1].Admission
		if priorAdmission != nil && newAdmission != nil && knownObservationTimesConflict(priorAdmission.AcceptedAt, newAdmission.AcceptedAt) {
			return false
		}
	}
	return true
}

func knownObservationTimesConflict(a, b *time.Time) bool {
	return a != nil && b != nil && !a.Equal(*b)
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
