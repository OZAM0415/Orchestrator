package domain

import "fmt"

// Validate checks the structure and recorded evidence of the attempt.
func (a Attempt) Validate() error {
	switch {
	case !a.ID.IsValid():
		return invalid("INV-01", "ID", "must be nonempty")
	case !a.JobID.IsValid():
		return invalid("INV-01", "JobID", "must be nonempty")
	case !a.Generation.IsValid():
		return invalid("INV-03", "Generation", "must be positive")
	case !a.Status.IsValid():
		return invalid("INV-06", "Status", "must be a known attempt status")
	case a.CreatedAt.IsZero():
		return invalid("INV-13", "CreatedAt", "must be set")
	case a.UpdatedAt.IsZero():
		return invalid("INV-13", "UpdatedAt", "must be set")
	}

	var current *AttemptBinding
	for i := range a.Bindings {
		binding := &a.Bindings[i]
		if current == nil && binding.Revision != 1 {
			return invalid("INV-11", "Bindings[0].Revision", "must start at 1")
		}
		if current != nil && binding.Revision <= current.Revision {
			return invalid("INV-11", fmt.Sprintf("Bindings[%d].Revision", i), "must be greater than the previous revision")
		}
		if i < len(a.Bindings)-1 && (binding.DispatchAuthorizedAt != nil || binding.Transmission != nil || binding.Admission != nil) {
			return invalid("INV-17", fmt.Sprintf("Bindings[%d]", i), "a prior binding cannot retain dispatch authorization, transmission, or admission")
		}
		if err := binding.validate(); err != nil {
			return fmt.Errorf("Bindings[%d]: %w", i, err)
		}
		current = binding
	}

	switch a.Status {
	case AttemptCreated:
		if current != nil {
			return invalid("INV-11", "Bindings", "must be empty in CREATED")
		}
	case AttemptStarting:
		if current == nil || current.Admission != nil {
			return invalid("INV-11", "Bindings", "STARTING requires a binding without confirmed admission")
		}
	case AttemptRunning:
		if current == nil || current.Admission == nil {
			return invalid("INV-11", "Bindings", "RUNNING requires confirmed admission on the current binding")
		}
	}
	if a.Status.IsTerminal() {
		return a.validateTermination(current)
	}
	if a.Termination != nil {
		return invalid("INV-12", "Termination", "must be absent while the attempt is active")
	}
	return nil
}

func (b AttemptBinding) validate() error {
	switch {
	case !b.AgentInstanceID.IsValid():
		return invalid("INV-01", "AgentInstanceID", "must be nonempty")
	case b.IntentRecordedAt.IsZero():
		return invalid("INV-13", "IntentRecordedAt", "must be set")
	case b.DispatchAuthorizedAt != nil && b.DispatchAuthorizedAt.IsZero():
		return invalid("INV-13", "DispatchAuthorizedAt", "must be set when provided")
	case b.DispatchAuthorizedAt == nil && (b.Transmission != nil || b.Admission != nil):
		return invalid("INV-11", "DispatchAuthorizedAt", "is required for confirmed transmission or admission")
	case b.RunRef != nil && *b.RunRef == "":
		return invalid("INV-11", "RunRef", "must be nonempty when provided")
	}
	if transmission := b.Transmission; transmission != nil {
		switch {
		case transmission.Kind != TransmissionAttempted && transmission.Kind != TransmissionDelivered:
			return invalid("INV-11", "Transmission.Kind", "must be a known transmission kind")
		case transmission.ObservedAt.IsZero():
			return invalid("INV-13", "Transmission.ObservedAt", "must be set")
		case transmission.SentAt != nil && transmission.SentAt.IsZero():
			return invalid("INV-13", "Transmission.SentAt", "must be set when provided")
		}
	}
	if admission := b.Admission; admission != nil {
		switch {
		case admission.Kind != AdmissionAccepted && admission.Kind != AdmissionExecutionObserved:
			return invalid("INV-11", "Admission.Kind", "must be a known admission kind")
		case admission.ObservedAt.IsZero():
			return invalid("INV-13", "Admission.ObservedAt", "must be set")
		case admission.AcceptedAt != nil && admission.AcceptedAt.IsZero():
			return invalid("INV-13", "Admission.AcceptedAt", "must be set when provided")
		}
	}
	return nil
}

func (a Attempt) validateTermination(binding *AttemptBinding) error {
	t := a.Termination
	switch {
	case t == nil:
		return invalid("INV-12", "Termination", "is required in a terminal status")
	case t.DecidedAt.IsZero():
		return invalid("INV-13", "Termination.DecidedAt", "must be set")
	case t.ObservedAt != nil && t.ObservedAt.IsZero():
		return invalid("INV-13", "Termination.ObservedAt", "must be set when provided")
	case t.AgentEndedAt != nil && t.AgentEndedAt.IsZero():
		return invalid("INV-13", "Termination.AgentEndedAt", "must be set when provided")
	case a.Status == AttemptSucceeded && t.Result == nil:
		return invalid("INV-12", "Termination.Result", "is required for success")
	case a.Status == AttemptSucceeded && t.Reason != nil:
		return invalid("INV-12", "Termination.Reason", "must be absent for success")
	case a.Status != AttemptSucceeded && t.Result != nil:
		return invalid("INV-12", "Termination.Result", "must be absent for an unsuccessful attempt")
	case a.Status != AttemptSucceeded && t.Reason == nil:
		return invalid("INV-12", "Termination.Reason", "is required for an unsuccessful attempt")
	case t.Evidence == nil:
		return invalid("INV-12", "Termination.Evidence", "is required in a terminal status")
	}

	var reason TerminationReasonKind
	if t.Reason != nil {
		reason = t.Reason.Kind
		if !attemptStatusAllowsReason(a.Status, reason) {
			return invalid("INV-12", "Termination.Reason.Kind", "does not match the attempt status")
		}
	}
	return t.validateEvidence(binding, reason)
}

func attemptStatusAllowsReason(status AttemptStatus, reason TerminationReasonKind) bool {
	switch status {
	case AttemptFailed:
		return reason == TerminationExecutionFailed || reason == TerminationRejectedBeforeStart
	case AttemptTimedOut:
		return reason == TerminationExecutionTimedOut
	case AttemptCancelled:
		return reason == TerminationCancelledBeforeStart || reason == TerminationStoppedByRequest || reason == TerminationStoppedByAgent
	case AttemptLost:
		return reason == TerminationExecutionLost
	default:
		return false
	}
}

func (t AttemptTermination) validateEvidence(binding *AttemptBinding, reason TerminationReasonKind) error {
	e := t.Evidence
	if binding == nil {
		if e.Basis != TerminationBasisNeverDispatched || e.BindingRevision != 0 {
			return invalid("INV-12", "Termination.Evidence.BindingRevision", "requires the current binding except when cancelled before any binding")
		}
	} else if e.BindingRevision != binding.Revision {
		return invalid("INV-12", "Termination.Evidence.BindingRevision", "must refer to the current binding")
	}

	facts := make(map[TerminationFactKind]bool)
	agentBlocked := false
	for i, fact := range e.Facts {
		if err := fact.validate(binding); err != nil {
			return fmt.Errorf("Termination.Evidence.Facts[%d]: %w", i, err)
		}
		facts[fact.Kind] = true
		if fact.Kind == TerminationFactNewAdmissionBlocked && fact.Source.Kind == TerminationSourceAgent {
			agentBlocked = true
		}
	}
	authorized := binding != nil && binding.DispatchAuthorizedAt != nil
	delivered := binding != nil && (binding.Transmission != nil || binding.Admission != nil)
	executed := t.AgentEndedAt != nil || facts[TerminationFactTerminalObserved] || (binding != nil && binding.Admission != nil)
	switch {
	case facts[TerminationFactNeverDispatched] && (authorized || delivered || executed):
		return invalid("INV-12", "Termination.Evidence.Facts", "NEVER_DISPATCHED conflicts with dispatch or execution evidence")
	case (facts[TerminationFactNeverAccepted] || facts[TerminationFactPermanentRejection]) && executed:
		return invalid("INV-12", "Termination.Evidence.Facts", "pre-start facts conflict with confirmed admission or execution")
	case reason == TerminationExecutionLost && facts[TerminationFactTerminalObserved]:
		return invalid("INV-12", "Termination.Evidence.Facts", "a confirmed terminal observation conflicts with LOST")
	case reason == TerminationExecutionLost && facts[TerminationFactNeverAccepted] && facts[TerminationFactNewAdmissionBlocked]:
		return invalid("INV-12", "Termination.Evidence.Facts", "confirmed non-admission and a start block conflict with LOST")
	}

	switch e.Basis {
	case TerminationBasisNeverDispatched:
		if reason == TerminationCancelledBeforeStart {
			return requireTerminationFacts(facts, TerminationFactNeverDispatched)
		}
	case TerminationBasisAgentStartBlocked:
		if reason == TerminationCancelledBeforeStart {
			if err := requireTerminationFacts(facts, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked); err != nil {
				return err
			}
			if !agentBlocked {
				return invalid("INV-12", "Termination.Evidence.Facts", "start blocking requires an agent source")
			}
			return nil
		}
	case TerminationBasisPermanentRejection:
		if reason == TerminationRejectedBeforeStart {
			return requireTerminationFacts(facts, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked)
		}
	case TerminationBasisTerminalObservation:
		switch reason {
		case "", TerminationExecutionFailed, TerminationExecutionTimedOut, TerminationStoppedByRequest, TerminationStoppedByAgent:
			if !authorized {
				return invalid("INV-12", "Termination.Evidence", "terminal observation requires recorded dispatch authorization")
			}
			return requireTerminationFacts(facts, TerminationFactTerminalObserved)
		}
	case TerminationBasisLostWithDeliveryEvidence:
		if reason == TerminationExecutionLost {
			if !authorized || !delivered {
				return invalid("INV-12", "Termination.Evidence", "delivery-based loss requires dispatch authorization and confirmed transmission or admission")
			}
			if err := requireTerminationFacts(facts, TerminationFactNewAdmissionBlocked); err != nil {
				return err
			}
			if !facts[TerminationFactAgentRetired] && !facts[TerminationFactExecutionRecordLost] {
				return invalid("INV-12", "Termination.Evidence.Facts", "delivery-based loss requires AGENT_RETIRED or EXECUTION_RECORD_LOST")
			}
			return nil
		}
	case TerminationBasisLostWithUncertainDispatch:
		if reason == TerminationExecutionLost {
			if t.AgentEndedAt != nil {
				return invalid("INV-12", "Termination.AgentEndedAt", "a confirmed execution end conflicts with uncertain dispatch")
			}
			if !authorized || delivered {
				return invalid("INV-12", "Termination.Evidence", "uncertain dispatch requires recorded authorization without confirmed transmission or admission")
			}
			return requireTerminationFacts(facts, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable)
		}
	default:
		return invalid("INV-12", "Termination.Evidence.Basis", "must be a known termination basis")
	}
	return invalid("INV-12", "Termination.Evidence.Basis", "does not match the recorded outcome")
}

func requireTerminationFacts(facts map[TerminationFactKind]bool, required ...TerminationFactKind) error {
	for _, kind := range required {
		if !facts[kind] {
			return invalid("INV-12", "Termination.Evidence.Facts", "missing "+string(kind))
		}
	}
	return nil
}

func (f TerminationFact) validate(binding *AttemptBinding) error {
	switch f.Kind {
	case TerminationFactNeverDispatched, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked,
		TerminationFactPermanentRejection, TerminationFactTerminalObserved, TerminationFactAgentRetired,
		TerminationFactExecutionRecordLost, TerminationFactExecutionRecordUnrecoverable:
	default:
		return invalid("INV-12", "Kind", "must be a known termination fact")
	}
	if binding == nil && f.Kind != TerminationFactNeverDispatched && f.Kind != TerminationFactNeverAccepted {
		return invalid("INV-12", "Kind", "requires a binding")
	}
	if f.ConfirmedAt.IsZero() {
		return invalid("INV-13", "ConfirmedAt", "must be set")
	}
	if f.Kind == TerminationFactAgentRetired && f.Source.Kind != TerminationSourceOperator {
		return invalid("INV-12", "Source.Kind", "retirement requires an operator source")
	}
	switch f.Source.Kind {
	case TerminationSourceManager:
	case TerminationSourceAgent:
		if binding == nil || (f.Source.ID != "" && AgentInstanceID(f.Source.ID) != binding.AgentInstanceID) {
			return invalid("INV-12", "Source.ID", "agent source must refer to the agent on the current binding")
		}
	case TerminationSourceOperator:
		if f.Source.ID == "" {
			return invalid("INV-12", "Source.ID", "must be nonempty for an operator source")
		}
	default:
		return invalid("INV-12", "Source.Kind", "must be a known termination source")
	}
	return nil
}
