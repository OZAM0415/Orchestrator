package domain_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestCurrentBindingPreservesReselectionHistory(t *testing.T) {
	authorizedAt := time.Unix(10, 0)
	sentAt := time.Unix(11, 0)
	acceptedAt := time.Unix(12, 0)
	observedAt := time.Unix(20, 0)
	attempt := domain.Attempt{
		ID: "attempt",
		Bindings: []domain.AttemptBinding{
			{Revision: 1, AgentInstanceID: "agent-a", IntentRecordedAt: time.Unix(1, 0)},
			{Revision: 2, AgentInstanceID: "agent-b", IntentRecordedAt: time.Unix(2, 0)},
			{
				Revision:             3,
				AgentInstanceID:      "agent-a",
				IntentRecordedAt:     time.Unix(3, 0),
				DispatchAuthorizedAt: &authorizedAt,
				Transmission: &domain.TransmissionEvidence{
					Kind:       domain.TransmissionDelivered,
					ObservedAt: observedAt,
					SentAt:     &sentAt,
				},
				Admission: &domain.AdmissionEvidence{
					Kind:       domain.AdmissionExecutionObserved,
					ObservedAt: observedAt.Add(time.Second),
					AcceptedAt: &acceptedAt,
				},
			},
		},
	}
	record := domain.NewJobRecord(domain.Job{CurrentAttemptID: "attempt"}, []domain.Attempt{attempt}, nil)
	current, ok := record.CurrentAttempt()
	if !ok {
		t.Fatal("current attempt missing")
	}
	if !reflect.DeepEqual(current.Bindings, attempt.Bindings) {
		t.Fatal("binding history did not preserve revisions and evidence in order")
	}
	binding, ok := current.CurrentBinding()
	if !ok || binding.Revision != 3 || binding.AgentInstanceID != "agent-a" {
		t.Fatalf("current binding = (%+v, %t), want agent-a at revision 3", binding, ok)
	}
	if !reflect.DeepEqual(binding, attempt.Bindings[2]) {
		t.Fatalf("current binding = %+v, want the latest binding with confirmed admission and no run reference", binding)
	}
	*binding.DispatchAuthorizedAt = time.Time{}
	*binding.Transmission.SentAt = time.Time{}
	*binding.Admission.AcceptedAt = time.Time{}
	if !reflect.DeepEqual(current.Bindings, attempt.Bindings) {
		t.Error("mutating the returned binding changed the attempt's binding history")
	}
}

func TestCurrentBindingWithRunRefAndUnconfirmedAdmission(t *testing.T) {
	authorizedAt := time.Unix(10, 0)
	attempt := domain.Attempt{Status: domain.AttemptStarting, Bindings: []domain.AttemptBinding{{
		Revision:             1,
		AgentInstanceID:      "agent-a",
		IntentRecordedAt:     time.Unix(1, 0),
		DispatchAuthorizedAt: &authorizedAt,
		RunRef:               snapshotPointer(domain.RunRef("run-a")),
	}}}
	binding, ok := attempt.CurrentBinding()
	if !ok || binding.DispatchAuthorizedAt == nil || binding.RunRef == nil || binding.Transmission != nil || binding.Admission != nil {
		t.Fatalf("current binding = (%+v, %t), want authorization and a reference with unconfirmed transmission and admission", binding, ok)
	}
	*binding.RunRef = "changed"
	if got := *attempt.Bindings[0].RunRef; got != "run-a" {
		t.Errorf("stored run reference = %q, want run-a", got)
	}
}

func TestCurrentAttemptKeepsActualAndObservedTimesSeparate(t *testing.T) {
	sentAt := time.Unix(10, 0)
	acceptedAt := time.Unix(20, 0)
	endedAt := time.Unix(30, 0)
	observedAt := time.Unix(40, 0)
	decidedAt := time.Unix(50, 0)
	for _, reportsTimes := range []bool{true, false} {
		name := "actual times known"
		if !reportsTimes {
			name = "actual times unknown"
		}
		t.Run(name, func(t *testing.T) {
			transmission := &domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: observedAt}
			admission := &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: observedAt}
			termination := &domain.AttemptTermination{DecidedAt: decidedAt, ObservedAt: &observedAt}
			if reportsTimes {
				transmission.SentAt = &sentAt
				admission.AcceptedAt = &acceptedAt
				termination.AgentEndedAt = &endedAt
			}
			record := domain.NewJobRecord(domain.Job{CurrentAttemptID: "attempt"}, []domain.Attempt{{
				ID:          "attempt",
				Bindings:    []domain.AttemptBinding{{Revision: 1, Transmission: transmission, Admission: admission}},
				Termination: termination,
			}}, nil)
			attempt, ok := record.CurrentAttempt()
			if !ok {
				t.Fatal("current attempt missing")
			}
			binding, ok := attempt.CurrentBinding()
			if !ok || !reflect.DeepEqual(binding.Transmission, transmission) || !reflect.DeepEqual(binding.Admission, admission) {
				t.Fatalf("current binding = (%+v, %t), want distinct transmission and admission times", binding, ok)
			}
			if !reflect.DeepEqual(attempt.Termination, termination) {
				t.Fatalf("termination = %+v, want separate observed, decided, and optional ended times", attempt.Termination)
			}
		})
	}
}

func TestCurrentAttemptPreservesResultPresence(t *testing.T) {
	decidedAt := time.Unix(50, 0)
	for _, tt := range []struct {
		name        string
		status      domain.AttemptStatus
		termination *domain.AttemptTermination
	}{
		{name: "pending execution", status: domain.AttemptCreated},
		{
			name:   "cancelled before start",
			status: domain.AttemptCancelled,
			termination: &domain.AttemptTermination{
				DecidedAt: decidedAt,
				Reason:    &domain.TerminationReason{Kind: domain.TerminationCancelledBeforeStart},
			},
		},
		{
			name:        "succeeded with empty output",
			status:      domain.AttemptSucceeded,
			termination: &domain.AttemptTermination{DecidedAt: decidedAt, Result: snapshotPointer(domain.Payload(""))},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := domain.NewJobRecord(domain.Job{CurrentAttemptID: "attempt"}, []domain.Attempt{{
				ID: "attempt", Status: tt.status, Termination: tt.termination,
			}}, nil)
			attempt, ok := record.CurrentAttempt()
			if !ok || attempt.Status != tt.status || !reflect.DeepEqual(attempt.Termination, tt.termination) {
				t.Fatalf("current attempt = (%+v, %t), want status %q and termination %+v", attempt, ok, tt.status, tt.termination)
			}
		})
	}
}

func TestLostAttemptRetainsConfirmedAdmission(t *testing.T) {
	authorizedAt := time.Unix(10, 0)
	acceptedAt := time.Unix(20, 0)
	decidedAt := time.Unix(40, 0)
	record := domain.NewJobRecord(domain.Job{CurrentAttemptID: "attempt"}, []domain.Attempt{{
		ID:     "attempt",
		Status: domain.AttemptLost,
		Bindings: []domain.AttemptBinding{{
			Revision:             1,
			AgentInstanceID:      "agent-a",
			IntentRecordedAt:     time.Unix(1, 0),
			DispatchAuthorizedAt: &authorizedAt,
			Admission: &domain.AdmissionEvidence{
				Kind:       domain.AdmissionAccepted,
				ObservedAt: acceptedAt.Add(time.Second),
				AcceptedAt: &acceptedAt,
			},
		}},
		Termination: &domain.AttemptTermination{
			DecidedAt: decidedAt,
			Reason:    &domain.TerminationReason{Kind: domain.TerminationExecutionLost},
		},
	}}, nil)
	attempt, ok := record.CurrentAttempt()
	if !ok || attempt.Status != domain.AttemptLost || attempt.Termination == nil || attempt.Termination.AgentEndedAt != nil {
		t.Fatalf("current attempt = (%+v, %t), want a lost attempt with unknown execution end time", attempt, ok)
	}
	binding, ok := attempt.CurrentBinding()
	if !ok || binding.Admission == nil || binding.Admission.AcceptedAt == nil || !binding.Admission.AcceptedAt.Equal(acceptedAt) {
		t.Fatalf("current binding = (%+v, %t), want the known acceptance time", binding, ok)
	}
}

func TestCurrentBindingWithoutHistory(t *testing.T) {
	var attempt domain.Attempt
	if binding, ok := attempt.CurrentBinding(); ok {
		t.Fatalf("zero attempt has current binding %+v", binding)
	}
}

func TestJobRecordPreservesTerminationEvidence(t *testing.T) {
	confirmedAt := time.Unix(100, 0).UTC()
	fact := func(kind domain.TerminationFactKind, source domain.TerminationSourceKind) domain.TerminationFact {
		return domain.TerminationFact{
			Kind:        kind,
			Source:      domain.TerminationSource{Kind: source},
			ConfirmedAt: confirmedAt,
		}
	}
	neverAccepted := fact(domain.TerminationFactNeverAccepted, domain.TerminationSourceAgent)
	agentBlocked := fact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceAgent)
	operationalBlock := fact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceOperator)
	tests := []struct {
		name   string
		status domain.AttemptStatus
		proof  domain.TerminationEvidence
	}{
		{
			name:   "cancelled before any binding",
			status: domain.AttemptCancelled,
			proof: domain.TerminationEvidence{
				Basis: domain.TerminationBasisNeverDispatched,
				Facts: []domain.TerminationFact{fact(domain.TerminationFactNeverDispatched, domain.TerminationSourceManager)},
			},
		},
		{
			name:   "agent blocked the start",
			status: domain.AttemptCancelled,
			proof: domain.TerminationEvidence{
				Basis: domain.TerminationBasisAgentStartBlocked, BindingRevision: 1,
				Facts: []domain.TerminationFact{neverAccepted, agentBlocked},
			},
		},
		{
			name:   "permanently rejected before start",
			status: domain.AttemptFailed,
			proof: domain.TerminationEvidence{
				Basis: domain.TerminationBasisPermanentRejection, BindingRevision: 1,
				Facts: []domain.TerminationFact{fact(domain.TerminationFactPermanentRejection, domain.TerminationSourceAgent), neverAccepted, agentBlocked},
			},
		},
		{
			name:   "terminal execution observed",
			status: domain.AttemptSucceeded,
			proof: domain.TerminationEvidence{
				Basis: domain.TerminationBasisTerminalObservation, BindingRevision: 1,
				Facts: []domain.TerminationFact{fact(domain.TerminationFactTerminalObserved, domain.TerminationSourceAgent)},
			},
		},
		{
			name:   "lost with delivery evidence",
			status: domain.AttemptLost,
			proof: domain.TerminationEvidence{
				Basis: domain.TerminationBasisLostWithDeliveryEvidence, BindingRevision: 1,
				Facts: []domain.TerminationFact{fact(domain.TerminationFactExecutionRecordLost, domain.TerminationSourceAgent), operationalBlock},
			},
		},
		{
			name:   "lost with uncertain dispatch",
			status: domain.AttemptLost,
			proof:  uncertainDispatchEvidence(),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Partial records exercise evidence preservation before transition validation exists.
			attempt := domain.Attempt{
				ID: "attempt", Status: tt.status,
				Termination: &domain.AttemptTermination{Evidence: &tt.proof},
			}
			if tt.proof.BindingRevision != 0 {
				attempt.Bindings = []domain.AttemptBinding{{
					Revision: tt.proof.BindingRevision, AgentInstanceID: "agent-a",
					DispatchAuthorizedAt: snapshotPointer(confirmedAt.Add(-time.Second)),
				}}
			}
			if tt.proof.Basis == domain.TerminationBasisLostWithDeliveryEvidence {
				attempt.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted}
			}
			record := domain.NewJobRecord(domain.Job{CurrentAttemptID: attempt.ID}, []domain.Attempt{attempt}, nil)
			got, ok := record.CurrentAttempt()
			if !ok || got.Termination == nil || !reflect.DeepEqual(got.Termination.Evidence, &tt.proof) {
				t.Fatalf("current attempt = (%+v, %t), want evidence %+v", got, ok, tt.proof)
			}
			if !reflect.DeepEqual(got.Bindings, attempt.Bindings) {
				t.Errorf("bindings = %+v, want unchanged bindings %+v", got.Bindings, attempt.Bindings)
			}
		})
	}
}

func TestJobRecordCopiesTerminationEvidence(t *testing.T) {
	input := uncertainDispatchEvidence()
	attempt := domain.Attempt{ID: "attempt", Termination: &domain.AttemptTermination{Evidence: &input}}
	record := domain.NewJobRecord(domain.Job{CurrentAttemptID: attempt.ID}, []domain.Attempt{attempt}, nil)
	input.BindingRevision = 0
	input.Facts[0].Source.ID = "changed"
	input.Facts[1].ConfirmedAt = time.Time{}

	view := record.Attempts()[0].Termination.Evidence
	want := uncertainDispatchEvidence()
	if !reflect.DeepEqual(view, &want) {
		t.Fatalf("evidence after input mutation = %+v, want %+v", view, want)
	}
	view.Basis = domain.TerminationBasisNeverDispatched
	view.Facts[2].Kind = domain.TerminationFactNeverDispatched
	view.Facts[2].Source.Kind = domain.TerminationSourceManager

	current, ok := record.CurrentAttempt()
	if !ok || current.Termination == nil || !reflect.DeepEqual(current.Termination.Evidence, &want) {
		t.Fatalf("current attempt after read mutation = (%+v, %t), want evidence %+v", current, ok, want)
	}
	current.Termination.Evidence.BindingRevision = 0
	current.Termination.Evidence.Facts[0].Source.ID = "changed"
	if got := record.Attempts()[0].Termination.Evidence; !reflect.DeepEqual(got, &want) {
		t.Errorf("evidence after current attempt mutation = %+v, want %+v", got, want)
	}
}

func TestJobRecordPreservesEmptyTerminationFacts(t *testing.T) {
	for _, tt := range []struct {
		name  string
		facts []domain.TerminationFact
	}{
		{name: "nil"},
		{name: "non-nil empty", facts: []domain.TerminationFact{}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			attempt := domain.Attempt{Termination: &domain.AttemptTermination{
				Evidence: &domain.TerminationEvidence{Facts: tt.facts},
			}}
			record := domain.NewJobRecord(domain.Job{}, []domain.Attempt{attempt}, nil)
			if got := record.Attempts()[0].Termination.Evidence.Facts; !reflect.DeepEqual(got, tt.facts) {
				t.Errorf("Facts = %#v, want %#v", got, tt.facts)
			}
		})
	}
}

func uncertainDispatchEvidence() domain.TerminationEvidence {
	confirmedAt := time.Unix(100, 0).UTC()
	return domain.TerminationEvidence{
		Basis:           domain.TerminationBasisLostWithUncertainDispatch,
		BindingRevision: 2,
		Facts: []domain.TerminationFact{
			{
				Kind:        domain.TerminationFactAgentRetired,
				Source:      domain.TerminationSource{Kind: domain.TerminationSourceOperator, ID: "deployment-controller"},
				ConfirmedAt: confirmedAt,
			},
			{
				Kind:        domain.TerminationFactExecutionRecordUnrecoverable,
				Source:      domain.TerminationSource{Kind: domain.TerminationSourceOperator, ID: "record-administrator"},
				ConfirmedAt: confirmedAt.Add(time.Second),
			},
			{
				Kind:        domain.TerminationFactNewAdmissionBlocked,
				Source:      domain.TerminationSource{Kind: domain.TerminationSourceOperator, ID: "deployment-controller"},
				ConfirmedAt: confirmedAt.Add(2 * time.Second),
			},
		},
	}
}

func snapshotPointer[T any](value T) *T { return &value }
