package domain

import (
	"fmt"
	"slices"
	"time"
)

// WithAttemptIntent proposes the first binding and its status event.
func (r JobRecord) WithAttemptIntent(ref AttemptRef, target AgentInstanceID, at time.Time, eventIDs ...EventID) (JobRecord, error) {
	attempt, err := r.PlanAttemptIntent(ref, target, at)
	if err != nil {
		return JobRecord{}, err
	}
	binding := AttemptBindingRef{AttemptRef: ref, BindingRevision: 1, AgentInstanceID: target}
	return r.withBindingChange(attempt, binding, EventAttemptStatusChanged, "", at, eventIDs)
}

// WithAttemptReselection proposes a new binding and preserves the previous ones.
func (r JobRecord) WithAttemptReselection(ref AttemptBindingRef, newTarget AgentInstanceID, proof AttemptReselectionProof, at time.Time, eventIDs ...EventID) (JobRecord, error) {
	attempt, err := r.PlanAttemptReselection(ref, newTarget, proof, at)
	if err != nil {
		return JobRecord{}, err
	}
	binding := AttemptBindingRef{AttemptRef: ref.AttemptRef, BindingRevision: bindingRevision(attempt), AgentInstanceID: newTarget}
	return r.withBindingChange(attempt, binding, EventAttemptBindingReselected, r.job.Status, at, eventIDs)
}

// WithAttemptDispatchAuthorization proposes the first authorization and its event.
// Changed reports a candidate change. Sending requires confirmed storage.
func (r JobRecord) WithAttemptDispatchAuthorization(ref AttemptBindingRef, at time.Time, eventIDs ...EventID) (JobRecord, bool, error) {
	attempt, changed, err := r.PlanAttemptDispatchAuthorization(ref, at)
	if err != nil {
		return JobRecord{}, false, err
	}
	if !changed {
		return r.detachedCopy(), false, nil
	}
	record, err := r.withBindingChange(attempt, ref, EventAttemptDispatchAuthorized, r.job.Status, at, eventIDs)
	return record, err == nil, err
}

// WithAttemptObservation proposes a complete record using the planner's effect.
// Always check the error before interpreting ObservationUnchanged.
func (r JobRecord) WithAttemptObservation(obs AttemptObservation, retry RetryAssessment, at time.Time, eventIDs ...EventID) (JobRecord, ObservationEffect, error) {
	job, attempt, effect, err := r.PlanAttemptObservation(obs, retry, at)
	if err != nil {
		return JobRecord{}, ObservationUnchanged, err
	}
	if effect == ObservationUnchanged {
		return r.detachedCopy(), effect, nil
	}
	attempts, err := r.replaceCurrentAttempt(attempt, obs.Target)
	if err != nil {
		return JobRecord{}, ObservationUnchanged, err
	}

	var events []Event
	if attempt.Status != r.findJobAttempt(r.job.CurrentAttemptID).Status {
		events = append(events, Event{
			Kind: EventAttemptStatusChanged, AttemptID: &attempt.ID,
			AttemptStatus: attempt.Status, BindingRevision: obs.Target.BindingRevision,
		})
	}
	if job.Status != r.job.Status {
		events = append(events, Event{Kind: EventJobStatusChanged, AttemptID: &attempt.ID, JobStatus: job.Status})
	}
	record, err := r.assembleChange(job, attempts, at, eventIDs, events...)
	if err != nil {
		return JobRecord{}, ObservationUnchanged, err
	}
	return record, effect, nil
}

// WithCancelRequest proposes the cancellation intent and its transition to CANCELLING.
func (r JobRecord) WithCancelRequest(at time.Time, eventIDs ...EventID) (JobRecord, bool, error) {
	job, changed, err := r.PlanCancelRequest(at)
	if err != nil {
		return JobRecord{}, false, err
	}
	if !changed {
		return r.detachedCopy(), false, nil
	}
	record, err := r.assembleChange(job, r.attempts, at, eventIDs,
		Event{Kind: EventJobCancellationRequested, JobStatus: job.Status})
	return record, err == nil, err
}

// WithCancelCompletion proposes completion using the existing terminal attempt.
func (r JobRecord) WithCancelCompletion(at time.Time, eventIDs ...EventID) (JobRecord, bool, error) {
	job, changed, err := r.PlanCancelCompletion(at)
	if err != nil {
		return JobRecord{}, false, err
	}
	if !changed {
		return r.detachedCopy(), false, nil
	}
	record, err := r.assembleChange(job, r.attempts, at, eventIDs,
		Event{Kind: EventJobStatusChanged, AttemptID: &job.CurrentAttemptID, JobStatus: job.Status})
	return record, err == nil, err
}

// WithRetry proposes a new attempt and the job's transition to QUEUED.
func (r JobRecord) WithRetry(expectedID AttemptID, expectedGeneration Generation, newID AttemptID, retry RetryAssessment, at time.Time, eventIDs ...EventID) (JobRecord, error) {
	job, attempt, err := r.PlanRetry(expectedID, expectedGeneration, newID, retry, at)
	if err != nil {
		return JobRecord{}, err
	}
	attempts := append(slices.Clip(r.attempts), attempt)
	return r.assembleChange(job, attempts, at, eventIDs,
		Event{Kind: EventAttemptCreated, AttemptID: &attempt.ID, JobStatus: job.Status, AttemptStatus: attempt.Status},
		Event{Kind: EventJobStatusChanged, AttemptID: &attempt.ID, JobStatus: job.Status})
}

func (r JobRecord) withBindingChange(attempt Attempt, ref AttemptBindingRef, kind EventKind, jobStatus JobStatus, at time.Time, eventIDs []EventID) (JobRecord, error) {
	attempts, err := r.replaceCurrentAttempt(attempt, ref)
	if err != nil {
		return JobRecord{}, err
	}
	return r.assembleChange(r.job, attempts, at, eventIDs, Event{
		Kind: kind, AttemptID: &attempt.ID, JobStatus: jobStatus,
		AttemptStatus: attempt.Status, BindingRevision: ref.BindingRevision,
	})
}

func (r JobRecord) replaceCurrentAttempt(attempt Attempt, ref AttemptBindingRef) ([]Attempt, error) {
	if attempt.JobID != r.job.ID || attempt.JobID != ref.JobID || attempt.ID != r.job.CurrentAttemptID ||
		attempt.ID != ref.AttemptID || attempt.Generation != ref.Generation {
		return nil, invalid("INV-02", "Candidate.Attempt", "must match the current attempt identity")
	}
	var target AgentInstanceID
	if binding := terminationBinding(attempt); binding != nil {
		target = binding.AgentInstanceID
	}
	if target != ref.AgentInstanceID || bindingRevision(attempt) != ref.BindingRevision {
		return nil, invalid("INV-11", "Candidate.Attempt.Binding", "must match the planned target")
	}
	for i, before := range r.attempts {
		if before.ID == r.job.CurrentAttemptID && before.JobID == attempt.JobID && before.Generation == attempt.Generation {
			attempts := slices.Clone(r.attempts)
			attempts[i] = attempt
			return attempts, nil
		}
	}
	return nil, invalid("INV-02", "Candidate.Attempt", "cannot replace an attempt outside the current history position")
}

func bindingRevision(attempt Attempt) BindingRevision {
	if binding := terminationBinding(attempt); binding != nil {
		return binding.Revision
	}
	return 0
}

func (r JobRecord) detachedCopy() JobRecord {
	return NewJobRecord(r.job, r.attempts, r.events)
}

func (r JobRecord) assembleChange(job Job, attempts []Attempt, at time.Time, eventIDs []EventID, additions ...Event) (JobRecord, error) {
	if len(eventIDs) < len(additions) {
		return JobRecord{}, invalid("INV-14", "EventIDs", "not enough IDs for the generated events")
	}
	events := r.events
	if len(additions) != 0 {
		events = make([]Event, len(r.events), len(r.events)+len(additions))
		copy(events, r.events)
		for i, event := range additions {
			event.ID, event.JobID, event.RecordedAt = eventIDs[i], job.ID, at
			events = append(events, event)
		}
	}
	candidate := NewJobRecord(job, attempts, events)
	if err := candidate.Validate(); err != nil {
		return JobRecord{}, fmt.Errorf("candidate job record: %w", err)
	}
	return candidate, nil
}
