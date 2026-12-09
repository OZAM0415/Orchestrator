package domain_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestAttemptValidateDirectTerminalObservation(t *testing.T) {
	attempt := validationAttempt(domain.TerminationBasisTerminalObservation)
	if err := attempt.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for a first observation of success", err)
	}
	attempt.Termination.Result = nil
	checkAttemptValidationError(t, attempt, "INV-12", "Termination.Result")
}

func TestAttemptValidateBindingHistory(t *testing.T) {
	scenario := func() domain.Attempt {
		attempt := validationAttempt("")
		attempt.Status = domain.AttemptStarting
		attempt.Bindings = []domain.AttemptBinding{
			{Revision: 1, AgentInstanceID: "agent-a", IntentRecordedAt: attempt.CreatedAt},
			{Revision: 3, AgentInstanceID: "agent-b", IntentRecordedAt: attempt.CreatedAt},
			{Revision: 5, AgentInstanceID: "agent-a", IntentRecordedAt: attempt.CreatedAt, RunRef: snapshotPointer(domain.RunRef("ref"))},
		}
		return attempt
	}

	if err := scenario().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for reselection with an unconfirmed reference", err)
	}
	tests := []struct {
		name, invariant, path string
		change                func(*domain.Attempt)
	}{
		{"first revision must be one", "INV-11", "Revision", func(a *domain.Attempt) { a.Bindings[0].Revision = 2 }},
		{"duplicate revision", "INV-11", "Revision", func(a *domain.Attempt) { a.Bindings[2].Revision = 3 }},
		{"decreasing revision", "INV-11", "Revision", func(a *domain.Attempt) { a.Bindings[2].Revision = 2 }},
		{"previous binding has authorization", "INV-17", "Bindings[0]", func(a *domain.Attempt) { a.Bindings[0].DispatchAuthorizedAt = &a.CreatedAt }},
		{"created has bindings", "INV-11", "Bindings", func(a *domain.Attempt) { a.Status = domain.AttemptCreated }},
		{"starting lacks binding", "INV-11", "Bindings", func(a *domain.Attempt) { a.Bindings = nil }},
		{"running reference is not admission", "INV-11", "Bindings", func(a *domain.Attempt) { a.Status = domain.AttemptRunning }},
		{"empty run reference", "INV-11", "RunRef", func(a *domain.Attempt) { a.Bindings[2].RunRef = snapshotPointer(domain.RunRef("")) }},
		{"missing target", "INV-01", "AgentInstanceID", func(a *domain.Attempt) { a.Bindings[2].AgentInstanceID = "" }},
		{"missing intent time", "INV-13", "IntentRecordedAt", func(a *domain.Attempt) { a.Bindings[2].IntentRecordedAt = time.Time{} }},
		{"zero authorization time", "INV-13", "DispatchAuthorizedAt", func(a *domain.Attempt) {
			a.Bindings[2].DispatchAuthorizedAt = snapshotPointer(time.Time{})
		}},
		{"transmission without authorization", "INV-11", "DispatchAuthorizedAt", func(a *domain.Attempt) {
			a.Bindings[2].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: a.UpdatedAt}
		}},
		{"admission without authorization", "INV-11", "DispatchAuthorizedAt", func(a *domain.Attempt) {
			a.Bindings[2].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt}
		}},
		{"authorization is not admission", "INV-11", "Bindings", func(a *domain.Attempt) {
			a.Status = domain.AttemptRunning
			a.Bindings[2].DispatchAuthorizedAt = &a.CreatedAt
		}},
		{"starting cannot be admitted", "INV-11", "Bindings", func(a *domain.Attempt) {
			a.Bindings[2].DispatchAuthorizedAt = &a.CreatedAt
			a.Bindings[2].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt}
		}},
		{"active termination", "INV-12", "Termination", func(a *domain.Attempt) { a.Termination = &domain.AttemptTermination{} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempt := scenario()
			tt.change(&attempt)
			checkAttemptValidationError(t, attempt, tt.invariant, tt.path)
		})
	}
}

func TestAttemptValidateAdmissionAndTransmission(t *testing.T) {
	scenario := func() domain.Attempt {
		attempt := validationAttempt(domain.TerminationBasisTerminalObservation)
		attempt.Status = domain.AttemptRunning
		attempt.Termination = nil
		attempt.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionExecutionObserved, ObservedAt: attempt.UpdatedAt}
		return attempt
	}
	if err := scenario().Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for admission with unknown acceptance time", err)
	}
	tests := []struct {
		name, invariant, path string
		change                func(*domain.AttemptBinding)
	}{
		{"unknown admission", "INV-11", "Admission.Kind", func(b *domain.AttemptBinding) { b.Admission.Kind = "unknown" }},
		{"missing admission observation", "INV-13", "Admission.ObservedAt", func(b *domain.AttemptBinding) { b.Admission.ObservedAt = time.Time{} }},
		{"zero acceptance time", "INV-13", "Admission.AcceptedAt", func(b *domain.AttemptBinding) { b.Admission.AcceptedAt = snapshotPointer(time.Time{}) }},
		{"unknown transmission", "INV-11", "Transmission.Kind", func(b *domain.AttemptBinding) { b.Transmission.Kind = "unknown" }},
		{"missing transmission observation", "INV-13", "Transmission.ObservedAt", func(b *domain.AttemptBinding) {
			b.Transmission.ObservedAt = time.Time{}
		}},
		{"zero sent time", "INV-13", "Transmission.SentAt", func(b *domain.AttemptBinding) {
			b.Transmission.SentAt = snapshotPointer(time.Time{})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempt := scenario()
			attempt.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionAttempted, ObservedAt: attempt.UpdatedAt}
			tt.change(&attempt.Bindings[0])
			checkAttemptValidationError(t, attempt, tt.invariant, tt.path)
		})
	}
}

func TestAttemptValidateTerminalBasisAndRequiredFacts(t *testing.T) {
	bases := []domain.TerminationBasis{
		domain.TerminationBasisNeverDispatched, domain.TerminationBasisAgentStartBlocked, domain.TerminationBasisPermanentRejection,
		domain.TerminationBasisTerminalObservation, domain.TerminationBasisLostWithDeliveryEvidence, domain.TerminationBasisLostWithUncertainDispatch,
	}
	for _, basis := range bases {
		t.Run(string(basis), func(t *testing.T) {
			if err := validationAttempt(basis).Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil for valid termination", err)
			}
			for i, fact := range validationAttempt(basis).Termination.Evidence.Facts {
				t.Run("missing "+string(fact.Kind), func(t *testing.T) {
					attempt := validationAttempt(basis)
					e := attempt.Termination.Evidence
					e.Facts = slices.Delete(e.Facts, i, i+1)
					checkAttemptValidationError(t, attempt, "INV-12", "Termination.Evidence.Facts")
					if err := attempt.Validate(); !strings.Contains(err.Error(), string(fact.Kind)) {
						t.Fatalf("Validate() = %v, want missing %s to be named", err, fact.Kind)
					}
				})
			}
		})
	}
}

func TestAttemptValidateReasonMatchesTerminalObservation(t *testing.T) {
	tests := []struct {
		status domain.AttemptStatus
		reason domain.TerminationReasonKind
	}{
		{domain.AttemptFailed, domain.TerminationExecutionFailed},
		{domain.AttemptTimedOut, domain.TerminationExecutionTimedOut},
		{domain.AttemptCancelled, domain.TerminationStoppedByRequest},
		{domain.AttemptCancelled, domain.TerminationStoppedByAgent},
	}
	for _, tt := range tests {
		t.Run(string(tt.reason), func(t *testing.T) {
			attempt := validationAttempt(domain.TerminationBasisTerminalObservation)
			attempt.Status = tt.status
			attempt.Termination.Result = nil
			attempt.Termination.Reason = &domain.TerminationReason{Kind: tt.reason}
			if err := attempt.Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil for observed %s", err, tt.status)
			}
			attempt.Termination.Reason.Kind = "unknown"
			checkAttemptValidationError(t, attempt, "INV-12", "Termination.Reason.Kind")
		})
	}
}

func TestAttemptValidateLossAlternativeEvidenceAndKnownTimes(t *testing.T) {
	attempt := validationAttempt(domain.TerminationBasisLostWithDeliveryEvidence)
	attempt.Bindings[0].Transmission = nil
	attempt.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: attempt.UpdatedAt,
		AcceptedAt: snapshotPointer(attempt.UpdatedAt.Add(time.Hour))}
	attempt.Termination.AgentEndedAt = snapshotPointer(attempt.UpdatedAt.Add(2 * time.Hour))
	attempt.Termination.Evidence.Facts[0] = domain.TerminationFact{
		Kind: domain.TerminationFactExecutionRecordLost, ConfirmedAt: attempt.UpdatedAt,
		Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
	}
	if err := attempt.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want admission and record loss to suffice with blocked future admissions", err)
	}
	attempt.Termination.Evidence.Facts = attempt.Termination.Evidence.Facts[1:]
	checkAttemptValidationError(t, attempt, "INV-12", "Termination.Evidence.Facts")
}

func TestAttemptValidateRejectsFactsThatResolveUncertainExecution(t *testing.T) {
	for _, basis := range []domain.TerminationBasis{
		domain.TerminationBasisLostWithDeliveryEvidence, domain.TerminationBasisLostWithUncertainDispatch,
	} {
		t.Run(string(basis)+"/confirmed never accepted", func(t *testing.T) {
			attempt := validationAttempt(basis)
			attempt.Termination.Evidence.Facts = append(attempt.Termination.Evidence.Facts, domain.TerminationFact{
				Kind: domain.TerminationFactNeverAccepted, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
				ConfirmedAt: attempt.UpdatedAt,
			})
			checkModelValidation(t, attempt.Validate(), "INV-12", "Termination.Evidence.Facts")
		})
	}
	t.Run("uncertain dispatch with confirmed execution end", func(t *testing.T) {
		attempt := validationAttempt(domain.TerminationBasisLostWithUncertainDispatch)
		attempt.Termination.AgentEndedAt = &attempt.CreatedAt
		checkModelValidation(t, attempt.Validate(), "INV-12", "Termination.AgentEndedAt")
	})
}

func TestAttemptValidateCancellationPreservesRejectionFact(t *testing.T) {
	attempt := validationAttempt(domain.TerminationBasisAgentStartBlocked)
	attempt.Termination.Evidence.Facts = append(attempt.Termination.Evidence.Facts, domain.TerminationFact{
		Kind: domain.TerminationFactPermanentRejection, ConfirmedAt: attempt.UpdatedAt,
		Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent},
	})
	if err := attempt.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for cancelled attempt preserving pre-start rejection", err)
	}
}

func TestAttemptValidateUnboundCancellationFacts(t *testing.T) {
	attempt := validationAttempt(domain.TerminationBasisNeverDispatched)
	evidence := attempt.Termination.Evidence
	evidence.Facts = append(evidence.Facts, domain.TerminationFact{
		Kind: domain.TerminationFactNeverAccepted, ConfirmedAt: attempt.UpdatedAt,
		Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
	})
	if err := attempt.Validate(); err != nil {
		t.Fatalf("Validate() = %v, want nil for local non-admission fact", err)
	}
	evidence.Facts = append(evidence.Facts, domain.TerminationFact{
		Kind: domain.TerminationFactAgentRetired, ConfirmedAt: attempt.UpdatedAt,
		Source: domain.TerminationSource{Kind: domain.TerminationSourceOperator, ID: "validation-operator"},
	})
	checkAttemptValidationError(t, attempt, "INV-12", "Termination.Evidence.Facts[2]")
}

func TestAttemptValidateTerminalEvidenceConflicts(t *testing.T) {
	tests := []struct {
		name, path string
		basis      domain.TerminationBasis
		change     func(*domain.Attempt)
	}{
		{"operator ID missing", "Source.ID", domain.TerminationBasisLostWithUncertainDispatch, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Source.ID = ""
		}},
		{"agent ID points elsewhere", "Source.ID", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Source.ID = "another-agent"
		}},
		{"retirement from agent", "Source.Kind", domain.TerminationBasisLostWithUncertainDispatch, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Source.Kind = domain.TerminationSourceAgent
		}},
		{"unknown fact", "Kind", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Kind = "unknown"
		}},
		{"unknown source", "Source.Kind", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Source.Kind = "unknown"
		}},
		{"old binding of same agent", "Termination.Evidence.BindingRevision", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			current := &a.Bindings[0]
			a.Bindings = append([]domain.AttemptBinding{{Revision: 1, AgentInstanceID: current.AgentInstanceID,
				IntentRecordedAt: current.IntentRecordedAt}}, *current)
			a.Bindings[1].Revision = 3
		}},
		{"remote terminal observation without a binding", "Termination.Evidence.BindingRevision", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Bindings = nil
		}},
		{"bound terminal observation without a revision", "Termination.Evidence.BindingRevision", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Evidence.BindingRevision = 0
		}},
		{"bound terminal observation without authorization", "Termination.Evidence", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Bindings[0].DispatchAuthorizedAt = nil
		}},
		{"unbound local cancellation with a binding revision", "Termination.Evidence.BindingRevision", domain.TerminationBasisNeverDispatched, func(a *domain.Attempt) {
			a.Termination.Evidence.BindingRevision = 1
		}},
		{"unbound non-dispatch fact from an agent", "Source.ID", domain.TerminationBasisNeverDispatched, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[0].Source.Kind = domain.TerminationSourceAgent
		}},
		{"authorization conflicts with never dispatched", "Termination.Evidence.Facts", domain.TerminationBasisNeverDispatched, func(a *domain.Attempt) {
			a.Bindings = validationAttempt(domain.TerminationBasisTerminalObservation).Bindings
			a.Termination.Evidence.BindingRevision = 1
		}},
		{"admission conflicts with never accepted", "Termination.Evidence.Facts", domain.TerminationBasisAgentStartBlocked, func(a *domain.Attempt) {
			a.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt}
		}},
		{"only manager reports agent start blocking", "Termination.Evidence.Facts", domain.TerminationBasisAgentStartBlocked, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts[1].Source = domain.TerminationSource{Kind: domain.TerminationSourceManager}
		}},
		{"end time conflicts with pre-start rejection", "Termination.Evidence.Facts", domain.TerminationBasisPermanentRejection, func(a *domain.Attempt) {
			a.Termination.AgentEndedAt = &a.UpdatedAt
		}},
		{"loss conflicts with trusted terminal observation", "Termination.Evidence.Facts", domain.TerminationBasisLostWithDeliveryEvidence, func(a *domain.Attempt) {
			a.Termination.Evidence.Facts = append(a.Termination.Evidence.Facts, validationAttempt(domain.TerminationBasisTerminalObservation).Termination.Evidence.Facts[0])
		}},
		{"uncertain loss has confirmed transmission", "Termination.Evidence", domain.TerminationBasisLostWithUncertainDispatch, func(a *domain.Attempt) {
			a.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionAttempted, ObservedAt: a.UpdatedAt}
		}},
		{"uncertain loss has confirmed admission", "Termination.Evidence", domain.TerminationBasisLostWithUncertainDispatch, func(a *domain.Attempt) {
			a.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt}
		}},
		{"uncertain loss lacks authorization", "Termination.Evidence", domain.TerminationBasisLostWithUncertainDispatch, func(a *domain.Attempt) {
			a.Bindings[0].DispatchAuthorizedAt = nil
		}},
		{"delivery loss has only a run reference", "Termination.Evidence", domain.TerminationBasisLostWithDeliveryEvidence, func(a *domain.Attempt) {
			a.Bindings[0].Transmission = nil
			a.Bindings[0].RunRef = snapshotPointer(domain.RunRef("ref"))
		}},
		{"unknown basis", "Termination.Evidence.Basis", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Evidence.Basis = "unknown"
		}},
		{"reason and basis disagree", "Termination.Evidence.Basis", domain.TerminationBasisAgentStartBlocked, func(a *domain.Attempt) {
			a.Termination.Reason.Kind = domain.TerminationStoppedByAgent
		}},
		{"missing termination", "Termination", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) { a.Termination = nil }},
		{"missing evidence", "Termination.Evidence", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) { a.Termination.Evidence = nil }},
		{"successful reason", "Termination.Reason", domain.TerminationBasisTerminalObservation, func(a *domain.Attempt) {
			a.Termination.Reason = &domain.TerminationReason{Kind: domain.TerminationExecutionFailed}
		}},
		{"failed result", "Termination.Result", domain.TerminationBasisPermanentRejection, func(a *domain.Attempt) {
			a.Termination.Result = snapshotPointer(domain.Payload("private result"))
		}},
		{"failed reason missing", "Termination.Reason", domain.TerminationBasisPermanentRejection, func(a *domain.Attempt) {
			a.Termination.Reason = nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempt := validationAttempt(tt.basis)
			tt.change(&attempt)
			checkModelValidation(t, attempt.Validate(), "INV-12", tt.path)
		})
	}
}

func TestAttemptValidateRequiredTimesAndIdentity(t *testing.T) {
	var zero domain.Attempt
	checkAttemptValidationError(t, zero, "INV-01", "ID")
	tests := []struct {
		invariant, path string
		change          func(*domain.Attempt)
	}{
		{"INV-01", "JobID", func(a *domain.Attempt) { a.JobID = "" }},
		{"INV-03", "Generation", func(a *domain.Attempt) { a.Generation = 0 }},
		{"INV-06", "Status", func(a *domain.Attempt) { a.Status = "" }},
		{"INV-13", "CreatedAt", func(a *domain.Attempt) { a.CreatedAt = time.Time{} }},
		{"INV-13", "UpdatedAt", func(a *domain.Attempt) { a.UpdatedAt = time.Time{} }},
		{"INV-13", "Termination.DecidedAt", func(a *domain.Attempt) { a.Termination.DecidedAt = time.Time{} }},
		{"INV-13", "Termination.ObservedAt", func(a *domain.Attempt) { a.Termination.ObservedAt = snapshotPointer(time.Time{}) }},
		{"INV-13", "Termination.AgentEndedAt", func(a *domain.Attempt) { a.Termination.AgentEndedAt = snapshotPointer(time.Time{}) }},
		{"INV-13", "ConfirmedAt", func(a *domain.Attempt) { a.Termination.Evidence.Facts[0].ConfirmedAt = time.Time{} }},
	}
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			attempt := validationAttempt(domain.TerminationBasisTerminalObservation)
			tt.change(&attempt)
			checkAttemptValidationError(t, attempt, tt.invariant, tt.path)
		})
	}
}

func validationAttempt(basis domain.TerminationBasis) domain.Attempt {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	attempt := domain.Attempt{
		ID: "validation-attempt", JobID: "validation-job", Generation: domain.InitialGeneration,
		Status: domain.AttemptCreated, CreatedAt: now, UpdatedAt: now,
	}
	if basis == "" {
		return attempt
	}
	binding := domain.AttemptBinding{
		Revision: 1, AgentInstanceID: "validation-agent", IntentRecordedAt: now, DispatchAuthorizedAt: &now,
	}
	attempt.Bindings = []domain.AttemptBinding{binding}
	attempt.Termination = &domain.AttemptTermination{
		DecidedAt: now,
		Evidence:  &domain.TerminationEvidence{Basis: basis, BindingRevision: binding.Revision},
	}
	addFact := func(kind domain.TerminationFactKind, source domain.TerminationSourceKind, id string) {
		attempt.Termination.Evidence.Facts = append(attempt.Termination.Evidence.Facts, domain.TerminationFact{
			Kind: kind, ConfirmedAt: now, Source: domain.TerminationSource{Kind: source, ID: id},
		})
	}
	reason := func(kind domain.TerminationReasonKind) {
		attempt.Termination.Reason = &domain.TerminationReason{Kind: kind}
	}
	switch basis {
	case domain.TerminationBasisNeverDispatched:
		attempt.Status = domain.AttemptCancelled
		attempt.Bindings = nil
		attempt.Termination.Evidence.BindingRevision = 0
		reason(domain.TerminationCancelledBeforeStart)
		addFact(domain.TerminationFactNeverDispatched, domain.TerminationSourceManager, "")
	case domain.TerminationBasisAgentStartBlocked:
		attempt.Status = domain.AttemptCancelled
		reason(domain.TerminationCancelledBeforeStart)
		addFact(domain.TerminationFactNeverAccepted, domain.TerminationSourceAgent, "")
		addFact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceAgent, string(binding.AgentInstanceID))
	case domain.TerminationBasisPermanentRejection:
		attempt.Status = domain.AttemptFailed
		reason(domain.TerminationRejectedBeforeStart)
		addFact(domain.TerminationFactPermanentRejection, domain.TerminationSourceAgent, "")
		addFact(domain.TerminationFactNeverAccepted, domain.TerminationSourceAgent, "")
		addFact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceAgent, "")
	case domain.TerminationBasisTerminalObservation:
		attempt.Status = domain.AttemptSucceeded
		attempt.Termination.Result = snapshotPointer(domain.Payload(""))
		addFact(domain.TerminationFactTerminalObserved, domain.TerminationSourceAgent, "")
	case domain.TerminationBasisLostWithDeliveryEvidence, domain.TerminationBasisLostWithUncertainDispatch:
		attempt.Status = domain.AttemptLost
		reason(domain.TerminationExecutionLost)
		addFact(domain.TerminationFactAgentRetired, domain.TerminationSourceOperator, "validation-operator")
		addFact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceOperator, "validation-operator")
		if basis == domain.TerminationBasisLostWithDeliveryEvidence {
			attempt.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionAttempted, ObservedAt: now}
		} else {
			addFact(domain.TerminationFactExecutionRecordUnrecoverable, domain.TerminationSourceOperator, "validation-operator")
		}
	}
	return attempt
}

func checkAttemptValidationError(t *testing.T, attempt domain.Attempt, invariant, path string) {
	t.Helper()
	err := attempt.Validate()
	if err == nil || !strings.Contains(err.Error(), invariant) || !strings.Contains(err.Error(), path) {
		t.Fatalf("Validate() = %v, want %s for %s", err, invariant, path)
	}
}
