package domain

import (
	"fmt"
	"slices"
	"time"
)

// AttemptTerminalReport describes a verified terminal report or pre-start decision.
// Its receipt and actual completion times are optional. The Manager supplies
// the decision time separately when planning a new change.
type AttemptTerminalReport struct {
	Basis        TerminationBasis
	ObservedAt   *time.Time
	AgentEndedAt *time.Time
	Result       *Payload
	Reason       *TerminationReason
	Facts        []TerminationFact
	Equivalence  *TerminalValueEquivalence
}

// TerminalValueEquivalence attests that the exact confirmed and reported
// payloads are equivalent under the module contract. It compares a success
// result or unsuccessful reason details, with their target and outcome context.
type TerminalValueEquivalence struct {
	Target     AttemptBindingRef
	Status     AttemptStatus
	ReasonKind TerminationReasonKind // Empty for a successful result.
	ReasonCode string                // Empty for a successful result.
	Confirmed  Payload
	Reported   Payload
}

// AttemptRecoveryEvidence describes verified facts about the original binding.
// TerminalUnavailable records that reconciliation found no trustworthy result to use.
type AttemptRecoveryEvidence struct {
	Facts               []TerminationFact
	TerminalUnavailable bool
	AgentEndedAt        *time.Time // An independently verified end time, when the outcome is unavailable.
}

func planAttemptTermination(job Job, confirmed, merged Attempt, obs AttemptObservation, at time.Time) (AttemptStatus, *AttemptTermination, error) {
	binding := terminationBinding(confirmed)
	if obs.Terminal != nil {
		if !obs.Terminal.isLocal() && (binding == nil || binding.DispatchAuthorizedAt == nil) {
			return "", nil, invalid("INV-17", "Observation.Terminal", "requires dispatch authorization in the confirmed snapshot")
		}
		return terminalReportCandidate(job.CancelRequestedAt != nil, merged, *obs.Terminal, at)
	}
	if obs.Recovery != nil {
		return planAttemptLoss(binding, merged, *obs.Recovery, at)
	}
	return "", nil, nil
}

func (r AttemptTerminalReport) isLocal() bool {
	return r.Basis == TerminationBasisNeverDispatched ||
		(r.Basis == TerminationBasisPermanentRejection && hasTerminationFact(r.Facts, TerminationFactNeverDispatched))
}

func terminalReportCandidate(cancelled bool, merged Attempt, report AttemptTerminalReport, at time.Time) (AttemptStatus, *AttemptTermination, error) {
	status, reason, err := terminalReportOutcome(report, cancelled)
	if err != nil {
		return "", nil, err
	}
	binding := terminationBinding(merged)
	if report.Basis == TerminationBasisPermanentRejection && binding == nil {
		return "", nil, invalid("INV-12", "Observation.Terminal", "permanent rejection requires a binding")
	}
	terminal := newAttemptTermination(report.Basis, binding, report.Facts, at)
	terminal.ObservedAt = clonePtr(report.ObservedAt)
	terminal.AgentEndedAt = clonePtr(report.AgentEndedAt)
	terminal.Result = clonePtr(report.Result)
	terminal.Reason = clonePtr(report.Reason)
	if terminal.Reason != nil {
		terminal.Reason.Details = clonePtr(terminal.Reason.Details)
	} else if reason != "" {
		terminal.Reason = &TerminationReason{Kind: reason}
	}
	merged.Status, merged.Termination = status, terminal
	if err := merged.validateTermination(binding); err != nil {
		return "", nil, fmt.Errorf("terminal report: %w", err)
	}
	if cancelled && report.Basis == TerminationBasisPermanentRejection {
		if report.isLocal() {
			terminal.Evidence.Basis = TerminationBasisNeverDispatched
		} else {
			terminal.Evidence.Basis = TerminationBasisAgentStartBlocked
		}
		terminal.Reason = &TerminationReason{Kind: TerminationCancelledBeforeStart}
		merged.Status = AttemptCancelled
		if err := merged.validateTermination(binding); err != nil {
			return "", nil, fmt.Errorf("terminal report after cancellation: %w", err)
		}
	}
	return merged.Status, terminal, nil
}

func terminalReportOutcome(report AttemptTerminalReport, cancelled bool) (AttemptStatus, TerminationReasonKind, error) {
	var reason TerminationReasonKind
	if report.Reason != nil {
		reason = report.Reason.Kind
	}
	switch report.Basis {
	case TerminationBasisNeverDispatched, TerminationBasisAgentStartBlocked:
		if !cancelled {
			return "", "", invalid("INV-08", "Job.CancelRequestedAt", "pre-start cancellation requires a confirmed cancellation intent")
		}
		if report.Reason == nil || reason == TerminationCancelledBeforeStart {
			return AttemptCancelled, TerminationCancelledBeforeStart, nil
		}
	case TerminationBasisPermanentRejection:
		if report.Reason == nil || reason == TerminationRejectedBeforeStart {
			return AttemptFailed, TerminationRejectedBeforeStart, nil
		}
	case TerminationBasisTerminalObservation:
		if report.Reason == nil {
			return AttemptSucceeded, "", nil
		}
		switch reason {
		case TerminationExecutionFailed:
			return AttemptFailed, reason, nil
		case TerminationExecutionTimedOut:
			return AttemptTimedOut, reason, nil
		case TerminationStoppedByRequest:
			if !cancelled {
				return "", "", invalid("INV-08", "Job.CancelRequestedAt", "stopping by user request requires a confirmed cancellation intent")
			}
			return AttemptCancelled, reason, nil
		case TerminationStoppedByAgent:
			return AttemptCancelled, reason, nil
		}
	}
	return "", "", invalid("INV-12", "Observation.Terminal", "basis and reason do not describe an allowed terminal outcome")
}

func planAttemptLoss(confirmed *AttemptBinding, merged Attempt, recovery AttemptRecoveryEvidence, at time.Time) (AttemptStatus, *AttemptTermination, error) {
	if confirmed == nil || confirmed.DispatchAuthorizedAt == nil {
		return "", nil, invalid("INV-17", "Observation.Recovery", "requires dispatch authorization in the confirmed snapshot")
	}
	binding := terminationBinding(merged)
	deliveryKnown := binding.Transmission != nil || binding.Admission != nil
	facts := make(map[TerminationFactKind]bool, len(recovery.Facts))
	for i, fact := range recovery.Facts {
		if err := fact.validate(binding); err != nil {
			return "", nil, fmt.Errorf("Observation.Recovery.Facts[%d]: %w", i, err)
		}
		facts[fact.Kind] = true
	}
	switch {
	case recovery.AgentEndedAt != nil && recovery.AgentEndedAt.IsZero():
		return "", nil, invalid("INV-13", "Observation.Recovery.AgentEndedAt", "must be set when provided")
	case recovery.AgentEndedAt != nil && !deliveryKnown:
		return "", nil, invalid("INV-12", "Observation.Recovery.AgentEndedAt", "a confirmed execution end conflicts with uncertain dispatch")
	case facts[TerminationFactTerminalObserved]:
		return "", nil, invalid("INV-12", "Observation.Recovery.Facts", "a terminal observation requires its result or failure reason")
	case facts[TerminationFactNeverDispatched]:
		return "", nil, invalid("INV-12", "Observation.Recovery.Facts", "NEVER_DISPATCHED conflicts with dispatch authorization")
	case facts[TerminationFactNeverAccepted] && facts[TerminationFactNewAdmissionBlocked]:
		return "", nil, invalid("INV-12", "Observation.Recovery.Facts", "confirmed non-admission and a start block conflict with LOST")
	case (facts[TerminationFactNeverAccepted] || facts[TerminationFactPermanentRejection]) && (binding.Admission != nil || recovery.AgentEndedAt != nil):
		return "", nil, invalid("INV-12", "Observation.Recovery.Facts", "pre-start facts conflict with confirmed admission or execution")
	}
	if !recovery.TerminalUnavailable || !facts[TerminationFactNewAdmissionBlocked] {
		return "", nil, nil
	}
	var basis TerminationBasis
	if deliveryKnown {
		if facts[TerminationFactAgentRetired] || facts[TerminationFactExecutionRecordLost] {
			basis = TerminationBasisLostWithDeliveryEvidence
		}
	} else if facts[TerminationFactAgentRetired] && facts[TerminationFactExecutionRecordUnrecoverable] {
		basis = TerminationBasisLostWithUncertainDispatch
	}
	if basis == "" {
		return "", nil, nil
	}
	terminal := newAttemptTermination(basis, binding, recovery.Facts, at)
	terminal.Reason = &TerminationReason{Kind: TerminationExecutionLost}
	terminal.AgentEndedAt = clonePtr(recovery.AgentEndedAt)
	merged.Status, merged.Termination = AttemptLost, terminal
	if err := merged.validateTermination(binding); err != nil {
		return "", nil, fmt.Errorf("recovery evaluation: %w", err)
	}
	return AttemptLost, terminal, nil
}

func checkTerminalObservation(confirmed Attempt, obs AttemptObservation) error {
	before := confirmed.Termination
	binding := terminationBinding(confirmed)
	if obs.Terminal == nil {
		if obs.Recovery == nil || confirmed.Status != AttemptLost {
			return nil
		}
		if knownObservationTimesConflict(before.AgentEndedAt, obs.Recovery.AgentEndedAt) {
			return invalid("INV-10", "Observation.Recovery.AgentEndedAt", "conflicts with the confirmed execution end time")
		}
		_, _, err := planAttemptLoss(binding, confirmed, *obs.Recovery, before.DecidedAt)
		return err
	}
	// A prior user cancellation can normalize a repeated rejection into the
	// same pre-start cancellation. Cancellation recorded later does not do so.
	cancelled := before.Reason != nil && (before.Reason.Kind == TerminationCancelledBeforeStart || before.Reason.Kind == TerminationStoppedByRequest)
	status, after, err := terminalReportCandidate(cancelled, confirmed, *obs.Terminal, before.DecidedAt)
	if err != nil {
		return err
	}
	if status != confirmed.Status || before.Evidence.Basis != after.Evidence.Basis ||
		!sameTerminalValues(obs.Target, status, *before, *after, obs.Terminal.Equivalence) ||
		knownObservationTimesConflict(before.AgentEndedAt, after.AgentEndedAt) {
		return invalid("INV-10", "Observation.Terminal", "conflicts with the confirmed terminal result")
	}
	return nil
}

func sameTerminalValues(target AttemptBindingRef, status AttemptStatus, before, after AttemptTermination, equivalence *TerminalValueEquivalence) bool {
	confirmed, reported := before.Result, after.Result
	if (before.Reason == nil) != (after.Reason == nil) {
		return false
	}
	expected := TerminalValueEquivalence{Target: target, Status: status}
	if before.Reason != nil {
		if before.Reason.Kind != after.Reason.Kind || before.Reason.Code != after.Reason.Code {
			return false
		}
		expected.ReasonKind, expected.ReasonCode = before.Reason.Kind, before.Reason.Code
		confirmed, reported = before.Reason.Details, after.Reason.Details
	}
	if confirmed == nil || reported == nil {
		return confirmed == reported
	}
	if *confirmed == *reported {
		return true
	}
	expected.Confirmed, expected.Reported = *confirmed, *reported
	return equivalence != nil && *equivalence == expected
}

func newAttemptTermination(basis TerminationBasis, binding *AttemptBinding, facts []TerminationFact, at time.Time) *AttemptTermination {
	evidence := &TerminationEvidence{Basis: basis, Facts: slices.Clone(facts)}
	if binding != nil {
		evidence.BindingRevision = binding.Revision
	}
	return &AttemptTermination{DecidedAt: at, Evidence: evidence}
}

func terminationBinding(attempt Attempt) *AttemptBinding {
	if len(attempt.Bindings) == 0 {
		return nil
	}
	return &attempt.Bindings[len(attempt.Bindings)-1]
}

func hasTerminationFact(facts []TerminationFact, kind TerminationFactKind) bool {
	return slices.ContainsFunc(facts, func(fact TerminationFact) bool { return fact.Kind == kind })
}
