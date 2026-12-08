package domain

import (
	"slices"
	"time"
)

// Attempt records the Manager's view of one execution try for a job.
type Attempt struct {
	ID          AttemptID
	JobID       JobID
	Generation  Generation
	Status      AttemptStatus
	Bindings    []AttemptBinding // In confirmation order, with the current binding last.
	Termination *AttemptTermination
	CreatedAt   time.Time
	UpdatedAt   time.Time // When the latest change to this attempt was recorded.
}

// BindingRevision identifies a binding within an attempt, even if a target is selected again.
// Revisions start at 1. Zero is invalid as a binding and represents an absent reference.
type BindingRevision uint64

// AttemptBinding records the intent to execute an attempt's fixed input on a target instance.
type AttemptBinding struct {
	Revision             BindingRevision
	AgentInstanceID      AgentInstanceID
	IntentRecordedAt     time.Time
	DispatchAuthorizedAt *time.Time // When transmission was authorized for this binding.
	Transmission         *TransmissionEvidence
	Admission            *AdmissionEvidence
	RunRef               *RunRef
}

// RunRef locates an execution on its target instance for lookup or cancellation.
type RunRef string

// TransmissionKind distinguishes confirmed transmit attempts and confirmed delivery.
type TransmissionKind string

const (
	TransmissionAttempted TransmissionKind = "ATTEMPTED"
	TransmissionDelivered TransmissionKind = "DELIVERED"
)

// TransmissionEvidence records a transmission fact confirmed by the Manager.
type TransmissionEvidence struct {
	Kind       TransmissionKind
	ObservedAt time.Time
	SentAt     *time.Time // When the request was sent, if known.
}

// AdmissionKind distinguishes direct acceptance from evidence of execution.
type AdmissionKind string

const (
	AdmissionAccepted          AdmissionKind = "ACCEPTED"
	AdmissionExecutionObserved AdmissionKind = "EXECUTION_OBSERVED"
)

// AdmissionEvidence records the Manager's observation of Agent acceptance or execution.
// It is independent of the execution reference.
type AdmissionEvidence struct {
	Kind       AdmissionKind
	ObservedAt time.Time
	AcceptedAt *time.Time // When the Agent acquired a slot and accepted the attempt, if known.
}

// AttemptTermination records the Manager's determination of an attempt's outcome.
type AttemptTermination struct {
	DecidedAt    time.Time
	ObservedAt   *time.Time // When the Manager observed the terminal report, if available.
	AgentEndedAt *time.Time // When the Agent confirmed execution had ended, if known.
	Result       *Payload   // Nil indicates absence, while a non-nil value may be empty.
	Reason       *TerminationReason
	Evidence     *TerminationEvidence
}

// TerminationBasis identifies the path the Manager used to determine an outcome.
type TerminationBasis string

const (
	TerminationBasisNeverDispatched           TerminationBasis = "NEVER_DISPATCHED"
	TerminationBasisAgentStartBlocked         TerminationBasis = "AGENT_START_BLOCKED"
	TerminationBasisPermanentRejection        TerminationBasis = "PERMANENT_REJECTION"
	TerminationBasisTerminalObservation       TerminationBasis = "TERMINAL_OBSERVATION"
	TerminationBasisLostWithDeliveryEvidence  TerminationBasis = "LOST_WITH_DELIVERY_EVIDENCE"
	TerminationBasisLostWithUncertainDispatch TerminationBasis = "LOST_WITH_UNCERTAIN_DISPATCH"
)

// TerminationEvidence records the basis and supporting facts for a determination.
// For loss with delivery evidence, the referenced binding records confirmed
// transmission, a confirmed transmission attempt, or Agent admission. For loss
// with uncertain dispatch, it records the dispatch authorization. A decision
// before any binding uses a zero revision.
type TerminationEvidence struct {
	Basis           TerminationBasis
	BindingRevision BindingRevision
	Facts           []TerminationFact
}

// TerminationFactKind identifies a fact that can support a terminal decision.
type TerminationFactKind string

const (
	// TerminationFactNeverDispatched also rules out prior send authority and delayed delivery.
	TerminationFactNeverDispatched              TerminationFactKind = "NEVER_DISPATCHED"
	TerminationFactNeverAccepted                TerminationFactKind = "NEVER_ACCEPTED"
	TerminationFactNewAdmissionBlocked          TerminationFactKind = "NEW_ADMISSION_BLOCKED"
	TerminationFactPermanentRejection           TerminationFactKind = "PERMANENT_REJECTION"
	TerminationFactTerminalObserved             TerminationFactKind = "TERMINAL_OBSERVED"
	TerminationFactAgentRetired                 TerminationFactKind = "AGENT_RETIRED"
	TerminationFactExecutionRecordLost          TerminationFactKind = "EXECUTION_RECORD_LOST"
	TerminationFactExecutionRecordUnrecoverable TerminationFactKind = "EXECUTION_RECORD_UNRECOVERABLE"
)

// TerminationFact records a confirmed fact about the binding referenced by its evidence.
type TerminationFact struct {
	Kind        TerminationFactKind
	Source      TerminationSource
	ConfirmedAt time.Time // When the Manager confirmed the fact from the source.
}

// TerminationSourceKind identifies the origin of a confirmed fact.
type TerminationSourceKind string

const (
	TerminationSourceManager  TerminationSourceKind = "MANAGER"
	TerminationSourceAgent    TerminationSourceKind = "AGENT"
	TerminationSourceOperator TerminationSourceKind = "OPERATOR" // An operational controller or administrator.
)

// TerminationSource identifies the origin, with an ID when it needs to be recorded explicitly.
type TerminationSource struct {
	Kind TerminationSourceKind
	ID   string
}

// TerminationReasonKind distinguishes the reasons for an unsuccessful outcome.
type TerminationReasonKind string

const (
	TerminationExecutionFailed      TerminationReasonKind = "EXECUTION_FAILED"
	TerminationRejectedBeforeStart  TerminationReasonKind = "REJECTED_BEFORE_START"
	TerminationExecutionTimedOut    TerminationReasonKind = "EXECUTION_TIMED_OUT"
	TerminationCancelledBeforeStart TerminationReasonKind = "CANCELLED_BEFORE_START"
	TerminationStoppedByRequest     TerminationReasonKind = "STOPPED_BY_REQUEST"
	TerminationStoppedByAgent       TerminationReasonKind = "STOPPED_BY_AGENT"
	TerminationExecutionLost        TerminationReasonKind = "EXECUTION_LOST"
)

// TerminationReason records a reason and any stable, meaningful details.
type TerminationReason struct {
	Kind    TerminationReasonKind
	Code    string
	Details *Payload
}

// CurrentBinding returns a detached copy of the latest binding, if present.
func (a Attempt) CurrentBinding() (AttemptBinding, bool) {
	if len(a.Bindings) == 0 {
		return AttemptBinding{}, false
	}
	return a.Bindings[len(a.Bindings)-1].clone(), true
}

func (a Attempt) clone() Attempt {
	a.Bindings = slices.Clone(a.Bindings)
	for i, binding := range a.Bindings {
		a.Bindings[i] = binding.clone()
	}
	a.Termination = clonePtr(a.Termination)
	if terminal := a.Termination; terminal != nil {
		terminal.ObservedAt = clonePtr(terminal.ObservedAt)
		terminal.AgentEndedAt = clonePtr(terminal.AgentEndedAt)
		terminal.Result = clonePtr(terminal.Result)
		terminal.Reason = clonePtr(terminal.Reason)
		if terminal.Reason != nil {
			terminal.Reason.Details = clonePtr(terminal.Reason.Details)
		}
		terminal.Evidence = clonePtr(terminal.Evidence)
		if terminal.Evidence != nil {
			terminal.Evidence.Facts = slices.Clone(terminal.Evidence.Facts)
		}
	}
	return a
}

func (b AttemptBinding) clone() AttemptBinding {
	b.DispatchAuthorizedAt = clonePtr(b.DispatchAuthorizedAt)
	b.Transmission = clonePtr(b.Transmission)
	if b.Transmission != nil {
		b.Transmission.SentAt = clonePtr(b.Transmission.SentAt)
	}
	b.Admission = clonePtr(b.Admission)
	if b.Admission != nil {
		b.Admission.AcceptedAt = clonePtr(b.Admission.AcceptedAt)
	}
	b.RunRef = clonePtr(b.RunRef)
	return b
}
