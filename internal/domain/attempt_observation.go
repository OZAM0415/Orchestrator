package domain

import "time"

// AttemptObservation carries facts verified by the caller, scoped to the original target.
// A local cancellation before the first binding uses revision zero and an empty agent ID.
type AttemptObservation struct {
	Target       AttemptBindingRef
	Transmission *TransmissionObservation
	Admission    *AdmissionEvidence
	RunRef       *RunRefObservation
	Terminal     *AttemptTerminalReport
	Recovery     *AttemptRecoveryEvidence
}

// TransmissionRelation describes how a verified transmission relates to the recorded one.
type TransmissionRelation uint8

const (
	TransmissionRelationUnknown TransmissionRelation = iota
	TransmissionSameRequest
	TransmissionDifferentRequest
)

// TransmissionObservation identifies the representative evidence used in a request comparison.
// ComparedWith is required for a known relation and must match the current evidence.
type TransmissionObservation struct {
	Evidence     TransmissionEvidence
	Relation     TransmissionRelation
	ComparedWith *TransmissionEvidence
}

// RunRefObservation carries a reference for the execution on the original target.
// Replaces records the expected old reference for a verified correction of that same execution.
type RunRefObservation struct {
	Value    RunRef
	Replaces *RunRef
}

func (r JobRecord) observationTarget(obs AttemptObservation) (*Attempt, bool, error) {
	ref := obs.Target
	if ref.JobID != r.job.ID {
		return nil, false, invalid("INV-02", "Observation.Target.JobID", "must match the job")
	}
	confirmed := r.findJobAttempt(ref.AttemptID)
	if confirmed == nil {
		return nil, false, invalid("INV-02", "Observation.Target.AttemptID", "was not found in this job")
	}
	if confirmed.Generation != ref.Generation {
		return nil, false, invalid("INV-03", "Observation.Target.Generation", "does not match the recorded attempt")
	}

	historical := confirmed.ID != r.job.CurrentAttemptID
	if ref.BindingRevision == 0 {
		if ref.AgentInstanceID != "" || len(confirmed.Bindings) != 0 || obs.Terminal == nil ||
			obs.Terminal.Basis != TerminationBasisNeverDispatched || obs.Recovery != nil {
			return nil, false, invalid("INV-11", "Observation.Target.BindingRevision", "an absent binding requires local cancellation before dispatch")
		}
		return confirmed, historical, nil
	}
	for i, binding := range confirmed.Bindings {
		if binding.Revision == ref.BindingRevision {
			if binding.AgentInstanceID != ref.AgentInstanceID {
				return nil, false, invalid("INV-10", "Observation.Target.AgentInstanceID", "must match the recorded binding")
			}
			return confirmed, historical || i != len(confirmed.Bindings)-1, nil
		}
	}
	return nil, false, invalid("INV-10", "Observation.Target.BindingRevision", "was not found in the attempt history")
}

func planObservedAttempt(job Job, confirmed Attempt, obs AttemptObservation, at time.Time) (Attempt, bool, error) {
	if confirmed.Status.IsTerminal() && obs.Terminal == nil && (obs.Recovery == nil || confirmed.Status != AttemptLost) {
		return Attempt{}, false, nil
	}

	proposed := confirmed.clone()
	changed, err := mergeAttemptEvidence(&proposed, obs)
	if err != nil {
		return Attempt{}, false, err
	}
	if confirmed.Status.IsTerminal() {
		return Attempt{}, false, checkTerminalObservation(proposed, obs)
	}

	status, termination, err := planAttemptTermination(job, confirmed, proposed, obs, at)
	if err != nil {
		return Attempt{}, false, err
	}
	if termination != nil {
		proposed.Status, proposed.Termination = status, termination
	} else if proposed.Status == AttemptStarting && proposed.Bindings[len(proposed.Bindings)-1].Admission != nil {
		proposed.Status = AttemptRunning
	}

	if proposed.Status == confirmed.Status && !changed {
		return Attempt{}, false, nil
	}
	if proposed.Status != confirmed.Status && !allowsAttemptTransition(confirmed.Status, proposed.Status) {
		return Attempt{}, false, invalid("INV-06", "Observation.Status", "the attempt does not allow this transition")
	}
	if at.IsZero() {
		return Attempt{}, false, invalid("INV-13", "At", "must be set for an attempt change")
	}
	proposed.UpdatedAt = at
	if err := proposed.Validate(); err != nil {
		return Attempt{}, false, err
	}
	return proposed, true, nil
}

func mergeAttemptEvidence(candidate *Attempt, obs AttemptObservation) (bool, error) {
	if obs.Transmission == nil && obs.Admission == nil && obs.RunRef == nil {
		return false, nil
	}
	if len(candidate.Bindings) == 0 {
		return false, invalid("INV-11", "Observation.Target.BindingRevision", "execution evidence requires a binding")
	}
	binding := &candidate.Bindings[len(candidate.Bindings)-1]
	if binding.DispatchAuthorizedAt == nil && !candidate.Status.IsTerminal() {
		return false, invalid("INV-17", "Observation.Target.BindingRevision", "execution evidence requires confirmed dispatch authorization")
	}

	// Validate incoming facts even when the existing evidence will be retained.
	incoming := *binding
	if obs.Transmission != nil {
		incoming.Transmission = &obs.Transmission.Evidence
	}
	if obs.Admission != nil {
		incoming.Admission = obs.Admission
	}
	if obs.RunRef != nil {
		incoming.RunRef = &obs.RunRef.Value
	}
	if err := incoming.validate(); err != nil {
		return false, err
	}

	var err error
	next := *binding
	if obs.Transmission != nil {
		if obs.Transmission.ComparedWith != nil {
			baseline := *binding
			baseline.Transmission = obs.Transmission.ComparedWith
			if err := baseline.validate(); err != nil {
				return false, err
			}
		}
		next.Transmission, err = mergeTransmission(binding.Transmission, *obs.Transmission)
		if err != nil {
			return false, err
		}
	}
	if obs.Admission != nil {
		next.Admission, err = mergeAdmission(binding.Admission, *obs.Admission)
		if err != nil {
			return false, err
		}
	}
	if obs.RunRef != nil {
		next.RunRef, err = mergeRunRef(binding.RunRef, *obs.RunRef)
		if err != nil {
			return false, err
		}
	}
	changed := next.Transmission != binding.Transmission || next.Admission != binding.Admission || next.RunRef != binding.RunRef
	*binding = next
	return changed, nil
}

func mergeTransmission(current *TransmissionEvidence, obs TransmissionObservation) (*TransmissionEvidence, error) {
	report := obs.Evidence
	switch obs.Relation {
	case TransmissionRelationUnknown:
		if obs.ComparedWith != nil {
			return nil, invalid("INV-11", "Observation.Transmission.ComparedWith", "requires a known transmission relation")
		}
		if current == nil || (current.SentAt == nil && report.Kind == TransmissionDelivered && current.Kind == TransmissionAttempted) {
			report.SentAt = clonePtr(report.SentAt)
			return &report, nil
		}
		return current, nil
	case TransmissionSameRequest, TransmissionDifferentRequest:
		if current == nil || obs.ComparedWith == nil {
			return nil, invalid("INV-11", "Observation.Transmission.ComparedWith", "requires recorded transmission evidence")
		}
	default:
		return nil, invalid("INV-11", "Observation.Transmission.Relation", "is not a known transmission relation")
	}

	merged, err := mergeComparedTransmission(*obs.ComparedWith, report, obs.Relation)
	if err != nil {
		return nil, err
	}
	if sameObservationTransmission(current, &merged) {
		// The same merge may already have been applied.
		return current, nil
	}
	if !sameObservationTransmission(current, obs.ComparedWith) {
		return nil, invalid("INV-11", "Observation.Transmission.ComparedWith", "must match the current transmission evidence")
	}
	merged.SentAt = clonePtr(merged.SentAt)
	return &merged, nil
}

func mergeComparedTransmission(recorded, report TransmissionEvidence, relation TransmissionRelation) (TransmissionEvidence, error) {
	improved := recorded.Kind == TransmissionAttempted && report.Kind == TransmissionDelivered
	if relation == TransmissionDifferentRequest {
		if improved {
			return report, nil
		}
		return recorded, nil
	}
	if knownObservationTimesConflict(recorded.SentAt, report.SentAt) {
		return TransmissionEvidence{}, invalid("INV-13", "Observation.Transmission.SentAt", "conflicts with the confirmed send time for this request")
	}
	if improved {
		recorded.Kind = report.Kind
		recorded.ObservedAt = report.ObservedAt
	}
	if recorded.SentAt == nil {
		recorded.SentAt = report.SentAt
	}
	return recorded, nil
}

func mergeAdmission(current *AdmissionEvidence, report AdmissionEvidence) (*AdmissionEvidence, error) {
	if current == nil {
		report.AcceptedAt = clonePtr(report.AcceptedAt)
		return &report, nil
	}
	if knownObservationTimesConflict(current.AcceptedAt, report.AcceptedAt) {
		return nil, invalid("INV-13", "Observation.Admission.AcceptedAt", "conflicts with the confirmed agent acceptance time")
	}
	if current.AcceptedAt != nil || report.AcceptedAt == nil {
		return current, nil
	}
	next := *current
	next.AcceptedAt = clonePtr(report.AcceptedAt)
	return &next, nil
}

func mergeRunRef(current *RunRef, report RunRefObservation) (*RunRef, error) {
	if current != nil && *current == report.Value {
		return current, nil
	}
	if (current == nil && report.Replaces != nil) ||
		(current != nil && (report.Replaces == nil || *current != *report.Replaces)) {
		return nil, invalid("INV-11", "Observation.RunRef.Replaces", "must match the reference being corrected")
	}
	return &report.Value, nil
}

func knownObservationTimesConflict(a, b *time.Time) bool {
	return a != nil && b != nil && !a.Equal(*b)
}

func sameObservationTransmission(a, b *TransmissionEvidence) bool {
	return a.Kind == b.Kind && a.ObservedAt.Equal(b.ObservedAt) && sameObservationTime(a.SentAt, b.SentAt)
}

func sameObservationTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}
