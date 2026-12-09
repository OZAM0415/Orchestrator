package domain_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestAttemptObservationTransmissionMerge(t *testing.T) {
	tests := []struct {
		name                string
		before, observed    domain.TransmissionKind
		relation            domain.TransmissionRelation
		beforeSent, sent    int
		wantSent            int
		wantChange, wantErr bool
	}{
		{"first positive evidence", "", domain.TransmissionAttempted, domain.TransmissionRelationUnknown, 0, 1, 1, true, false},
		{"same request discovers send time", domain.TransmissionAttempted, domain.TransmissionAttempted, domain.TransmissionSameRequest, 0, 1, 1, true, false},
		{"same request omits known time", domain.TransmissionAttempted, domain.TransmissionAttempted, domain.TransmissionSameRequest, 1, 0, 0, false, false},
		{"same request conflicts with known time", domain.TransmissionAttempted, domain.TransmissionAttempted, domain.TransmissionSameRequest, 1, 2, 0, false, true},
		{"same request upgrades and retains time", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionSameRequest, 1, 0, 1, true, false},
		{"same request upgrade with conflicting time", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionSameRequest, 1, 2, 0, false, true},
		{"another request confirms delivery", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionDifferentRequest, 1, 2, 2, true, false},
		{"another request retains only its own time", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionDifferentRequest, 1, 0, 0, true, false},
		{"same request cannot weaken delivery", domain.TransmissionDelivered, domain.TransmissionAttempted, domain.TransmissionSameRequest, 1, 1, 0, false, false},
		{"another request cannot weaken delivery", domain.TransmissionDelivered, domain.TransmissionAttempted, domain.TransmissionDifferentRequest, 1, 2, 0, false, false},
		{"another request of same strength", domain.TransmissionAttempted, domain.TransmissionAttempted, domain.TransmissionDifferentRequest, 1, 2, 0, false, false},
		{"unknown relation preserves a known time", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionRelationUnknown, 1, 0, 0, false, false},
		{"unknown relation may enrich if time was unknown", domain.TransmissionAttempted, domain.TransmissionDelivered, domain.TransmissionRelationUnknown, 0, 2, 2, true, false},
		{"same time in a different location", domain.TransmissionDelivered, domain.TransmissionDelivered, domain.TransmissionSameRequest, 1, 1, 0, false, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			before := &fixture.attempts[0]
			when := before.UpdatedAt.Add(time.Second)
			zone := time.FixedZone("other", 2*60*60)
			sendTime := func(n int) *time.Time {
				if n == 0 {
					return nil
				}
				return snapshotPointer(before.CreatedAt.Add(time.Duration(n) * time.Second))
			}
			if tc.before != "" {
				before.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: tc.before, ObservedAt: before.UpdatedAt, SentAt: sendTime(tc.beforeSent)}
			}
			record := fixture.record()
			observation := domain.AttemptObservation{
				Target: attemptReportTarget(*before),
				Transmission: &domain.TransmissionObservation{
					Evidence: domain.TransmissionEvidence{Kind: tc.observed, ObservedAt: when, SentAt: sendTime(tc.sent)},
					Relation: tc.relation,
				},
			}
			if observation.Transmission.Evidence.SentAt != nil {
				observation.Transmission.Evidence.SentAt = snapshotPointer(observation.Transmission.Evidence.SentAt.In(zone))
			}
			if tc.relation == domain.TransmissionDifferentRequest {
				// Independent reports may have the same Manager observation time.
				observation.Transmission.Evidence.ObservedAt = before.Bindings[0].Transmission.ObservedAt
			}
			if tc.relation != domain.TransmissionRelationUnknown {
				compared := *before.Bindings[0].Transmission
				compared.ObservedAt = compared.ObservedAt.In(zone)
				if compared.SentAt != nil {
					compared.SentAt = snapshotPointer(compared.SentAt.In(zone))
				}
				observation.Transmission.ComparedWith = &compared
			}
			at := time.Time{}
			if tc.wantChange {
				at = when.Add(time.Second)
			}
			job, candidate, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, at)
			switch {
			case tc.wantErr:
				if err == nil || effect != domain.ObservationUnchanged {
					t.Fatalf("observation effect = %v, error = %v, want conflict", effect, err)
				}
			case !tc.wantChange:
				assertAttemptObservationUnchanged(t, fixture.job, job, candidate, effect, err)
			default:
				if err != nil || effect != domain.ObservationAttemptOnly || candidate.Status != domain.AttemptStarting || !candidate.UpdatedAt.Equal(at) || !reflect.DeepEqual(job, fixture.job) {
					t.Fatalf("candidate = %+v, effect = %v, error = %v, want attempt-only change", candidate, effect, err)
				}
				assertAttemptTransmission(t, candidate.Bindings[0].Transmission, tc.observed, sendTime(tc.wantSent))
				latest := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events())
				if err := latest.Validate(); err != nil {
					t.Fatalf("assembled observation: %v", err)
				}
				replayedJob, replayed, effect, err := latest.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{})
				assertAttemptObservationUnchanged(t, job, replayedJob, replayed, effect, err)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
}

func TestAttemptObservationPendingTransmissionKeepsIndependentFacts(t *testing.T) {
	for _, tc := range []struct {
		name        string
		job         domain.JobStatus
		attempt     domain.AttemptStatus
		observeFact func(*domain.AttemptObservation, time.Time)
	}{
		{"admission", domain.JobRunning, domain.AttemptRunning, func(obs *domain.AttemptObservation, at time.Time) {
			obs.Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at}
		}},
		{"terminal result", domain.JobSucceeded, domain.AttemptSucceeded, func(obs *domain.AttemptObservation, at time.Time) {
			obs.Terminal = &domain.AttemptTerminalReport{
				Basis:  domain.TerminationBasisTerminalObservation,
				Result: snapshotPointer(domain.Payload("result")),
				Facts: []domain.TerminationFact{{
					Kind:        domain.TerminationFactTerminalObserved,
					Source:      domain.TerminationSource{Kind: domain.TerminationSourceAgent, ID: string(obs.Target.AgentInstanceID)},
					ConfirmedAt: at,
				}},
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			before := &fixture.attempts[0]
			transmission := &domain.TransmissionEvidence{
				Kind: domain.TransmissionAttempted, ObservedAt: before.UpdatedAt, SentAt: before.Bindings[0].DispatchAuthorizedAt,
			}
			before.Bindings[0].Transmission = transmission
			record := fixture.record()
			at := before.UpdatedAt.Add(time.Second)
			obs := domain.AttemptObservation{
				Target: attemptReportTarget(*before),
				Transmission: &domain.TransmissionObservation{
					Evidence: domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: at},
					Relation: domain.TransmissionRelationUnknown,
				},
			}
			tc.observeFact(&obs, at)
			job, candidate, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, at)
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != tc.job || candidate.Status != tc.attempt {
				t.Fatalf("composite observation = (%s, %s, %v, %v), want (%s, %s, %v, nil)", job.Status, candidate.Status, effect, err, tc.job, tc.attempt, domain.ObservationJobAndAttempt)
			}
			binding, ok := candidate.CurrentBinding()
			if !ok || !reflect.DeepEqual(binding.Transmission, transmission) {
				t.Fatalf("candidate replaced confirmed transmission: %+v", binding.Transmission)
			}
			if err := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events()).Validate(); err != nil {
				t.Fatalf("assembled composite observation: %v", err)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
}

func TestAttemptObservationTransmissionComparisonGuards(t *testing.T) {
	for _, tc := range []struct {
		name, invariant, path string
		change                func(*domain.AttemptBinding, *domain.TransmissionObservation)
	}{
		{name: "comparison with the current evidence"},
		{"stale comparison", "INV-11", "Observation.Transmission.ComparedWith", func(_ *domain.AttemptBinding, obs *domain.TransmissionObservation) {
			obs.ComparedWith.ObservedAt = obs.ComparedWith.ObservedAt.Add(-time.Second)
		}},
		{"unknown relationship with baseline", "INV-11", "Observation.Transmission.ComparedWith", func(_ *domain.AttemptBinding, obs *domain.TransmissionObservation) {
			obs.Relation = domain.TransmissionRelationUnknown
		}},
		{"invalid relationship", "INV-11", "Observation.Transmission.Relation", func(_ *domain.AttemptBinding, obs *domain.TransmissionObservation) {
			obs.Relation = domain.TransmissionRelation(255)
		}},
		{"same request without baseline", "INV-11", "Observation.Transmission.ComparedWith", func(_ *domain.AttemptBinding, obs *domain.TransmissionObservation) {
			obs.ComparedWith = nil
		}},
		{"no recorded evidence for the baseline", "INV-11", "Observation.Transmission.ComparedWith", func(binding *domain.AttemptBinding, _ *domain.TransmissionObservation) {
			binding.Transmission = nil
		}},
		{"baseline lacks observation time", "INV-13", "Transmission.ObservedAt", func(_ *domain.AttemptBinding, obs *domain.TransmissionObservation) {
			obs.ComparedWith.ObservedAt = time.Time{}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			attempt := &fixture.attempts[0]
			at := attempt.UpdatedAt.Add(time.Second)
			attempt.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionAttempted, ObservedAt: attempt.UpdatedAt}
			compared := *attempt.Bindings[0].Transmission
			observation := domain.AttemptObservation{
				Target: attemptReportTarget(*attempt),
				Transmission: &domain.TransmissionObservation{
					Evidence: domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: at},
					Relation: domain.TransmissionSameRequest, ComparedWith: &compared,
				},
			}
			if tc.change != nil {
				tc.change(&attempt.Bindings[0], observation.Transmission)
			}
			record := fixture.record()
			if err := record.Validate(); err != nil {
				t.Fatalf("invalid source record: %v", err)
			}
			_, candidate, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, at)
			if tc.invariant != "" {
				checkModelValidation(t, err, tc.invariant, tc.path)
				if effect != domain.ObservationUnchanged || !reflect.DeepEqual(candidate, domain.Attempt{}) {
					t.Fatalf("invalid comparison returned effect %v and candidate %+v", effect, candidate)
				}
			} else {
				if err != nil || effect != domain.ObservationAttemptOnly || len(candidate.Bindings) != 1 {
					t.Fatalf("valid comparison returned effect %v, candidate %+v, error %v", effect, candidate, err)
				}
				assertAttemptTransmission(t, candidate.Bindings[0].Transmission, domain.TransmissionDelivered, nil)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
}

func TestAttemptObservationAdmissionPreservation(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
	before := &fixture.attempts[0]
	record := fixture.record()
	observedAt := before.UpdatedAt.Add(time.Second)
	acceptedAt := before.CreatedAt.Add(-time.Minute)
	obs := domain.AttemptObservation{
		Target: attemptReportTarget(*before),
		Admission: &domain.AdmissionEvidence{
			Kind: domain.AdmissionExecutionObserved, ObservedAt: observedAt, AcceptedAt: &acceptedAt,
		},
	}
	job, candidate, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, observedAt)
	binding, hasBinding := candidate.CurrentBinding()
	if err != nil || effect != domain.ObservationAttemptOnly || !reflect.DeepEqual(job, fixture.job) ||
		!hasBinding || binding.Admission == nil || binding.Admission.AcceptedAt == nil || !binding.Admission.AcceptedAt.Equal(acceptedAt) {
		t.Fatalf("admission enrichment effect = %v, error = %v, want accepted time added without a job change", effect, err)
	}
	latest := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events())
	for _, tc := range []struct {
		name    string
		at      *time.Time
		wantErr bool
	}{
		{"actual time omitted", nil, false},
		{"same instant", snapshotPointer(acceptedAt.In(time.FixedZone("east", 8*60*60))), false},
		{"actual time conflicts", snapshotPointer(acceptedAt.Add(time.Second)), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs.Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: observedAt.Add(time.Second), AcceptedAt: tc.at}
			jobNext, next, effect, err := latest.PlanAttemptObservation(obs, domain.RetryAssessment{}, time.Time{})
			if tc.wantErr {
				if err == nil || effect != domain.ObservationUnchanged {
					t.Fatalf("conflicting admission effect = %v, error = %v, want error", effect, err)
				}
			} else {
				assertAttemptObservationUnchanged(t, job, jobNext, next, effect, err)
			}
			stored, _ := latest.CurrentAttempt()
			if !reflect.DeepEqual(stored, candidate) || !reflect.DeepEqual(latest.Job(), job) || !reflect.DeepEqual(latest.Events(), fixture.events) {
				t.Fatal("repeat or conflict modified accepted evidence")
			}
		})
	}
	assertAttemptObservationRecord(t, record, fixture)
}

func TestAttemptObservationAdmissionWithAndWithoutCancellation(t *testing.T) {
	for _, tc := range []struct {
		current, next domain.JobStatus
		effect        domain.ObservationEffect
	}{
		{domain.JobQueued, domain.JobRunning, domain.ObservationJobAndAttempt},
		{domain.JobCancelling, domain.JobCancelling, domain.ObservationAttemptOnly},
	} {
		t.Run(string(tc.current), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(tc.current, domain.AttemptStarting)
			before := fixture.attempts[0]
			record := fixture.record()
			at := before.UpdatedAt.Add(time.Second)
			obs := domain.AttemptObservation{
				Target:    attemptReportTarget(before),
				Admission: &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at},
			}
			job, candidate, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, at)
			if err != nil || effect != tc.effect || job.Status != tc.next || candidate.Status != domain.AttemptRunning {
				t.Fatalf("observation outcome = (%v, %v, %v, %v)", job.Status, candidate.Status, effect, err)
			}
			if tc.current == domain.JobCancelling && !reflect.DeepEqual(job, fixture.job) {
				t.Fatal("attempt-only change changed the cancelling job")
			}
			if err := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events()).Validate(); err != nil {
				t.Fatalf("assembled admission: %v", err)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
}

func TestAttemptObservationRunRefCorrection(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	before := fixture.attempts[0]
	record := fixture.record()
	at := before.UpdatedAt.Add(time.Second)
	ref := attemptReportTarget(before)
	obs := domain.AttemptObservation{Target: ref, RunRef: &domain.RunRefObservation{Value: "first"}}
	job, candidate, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, at)
	binding, hasBinding := candidate.CurrentBinding()
	if err != nil || effect != domain.ObservationAttemptOnly || !reflect.DeepEqual(job, fixture.job) || candidate.Status != domain.AttemptStarting ||
		!hasBinding || binding.Admission != nil || binding.RunRef == nil || *binding.RunRef != "first" {
		t.Fatalf("reference without admission = (%+v, %v, %v)", candidate, effect, err)
	}
	latest := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events())
	for _, tc := range []struct {
		name    string
		update  *domain.RunRefObservation
		wantErr bool
	}{
		{"omitted", nil, false},
		{"identical", &domain.RunRefObservation{Value: "first"}, false},
		{"unproven change", &domain.RunRefObservation{Value: "second"}, true},
		{"wrong previous value", &domain.RunRefObservation{Value: "second", Replaces: snapshotPointer(domain.RunRef("wrong"))}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			obs.RunRef = tc.update
			jobNext, next, effect, err := latest.PlanAttemptObservation(obs, domain.RetryAssessment{}, time.Time{})
			if tc.wantErr {
				if err == nil || effect != domain.ObservationUnchanged {
					t.Fatalf("conflicting reference effect = %v, error = %v, want error", effect, err)
				}
			} else {
				assertAttemptObservationUnchanged(t, job, jobNext, next, effect, err)
			}
		})
	}
	obs.RunRef = &domain.RunRefObservation{Value: "second", Replaces: snapshotPointer(domain.RunRef("first"))}
	_, corrected, effect, err := latest.PlanAttemptObservation(obs, domain.RetryAssessment{}, at.Add(time.Second))
	binding, hasBinding = corrected.CurrentBinding()
	if err != nil || effect != domain.ObservationAttemptOnly || !hasBinding || binding.RunRef == nil || *binding.RunRef != "second" {
		t.Fatalf("reference correction = (%+v, %v, %v)", corrected, effect, err)
	}
	stored, _ := latest.CurrentAttempt()
	if !reflect.DeepEqual(stored, candidate) {
		t.Fatal("reference correction modified confirmed attempt")
	}
	assertAttemptObservationRecord(t, record, fixture)
}

func TestAttemptObservationMatchesStoredHistory(t *testing.T) {
	fixture := newRecordValidationBindingHistory()
	before := &fixture.attempts[0]
	before.Bindings[0].AgentInstanceID = before.Bindings[1].AgentInstanceID
	matching := attemptReportTarget(*before)
	for _, tc := range []struct {
		name    string
		modify  func(*domain.AttemptBindingRef)
		wantErr bool
	}{
		{"current target", func(*domain.AttemptBindingRef) {}, false},
		{"old revision on same agent", func(ref *domain.AttemptBindingRef) { ref.BindingRevision = 1 }, false},
		{"unknown revision", func(ref *domain.AttemptBindingRef) { ref.BindingRevision = 2 }, true},
		{"future revision", func(ref *domain.AttemptBindingRef) { ref.BindingRevision = 4 }, true},
		{"wrong agent for previous binding", func(ref *domain.AttemptBindingRef) { ref.BindingRevision = 1; ref.AgentInstanceID = "wrong" }, true},
		{"unknown job", func(ref *domain.AttemptBindingRef) { ref.JobID = "unknown" }, true},
		{"unknown attempt", func(ref *domain.AttemptBindingRef) { ref.AttemptID = "unknown" }, true},
		{"wrong generation", func(ref *domain.AttemptBindingRef) { ref.Generation++ }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			record := fixture.record()
			ref := matching
			tc.modify(&ref)
			job, candidate, effect, err := record.PlanAttemptObservation(domain.AttemptObservation{Target: ref}, domain.RetryAssessment{}, time.Time{})
			if tc.wantErr {
				if err == nil || effect != domain.ObservationUnchanged {
					t.Fatalf("target effect = %v, error = %v, want invalid identity", effect, err)
				}
			} else {
				assertAttemptObservationUnchanged(t, fixture.job, job, candidate, effect, err)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
	prior := newRecordValidationHistory()
	previous := prior.attempts[0]
	record := prior.record()
	job, candidate, effect, err := record.PlanAttemptObservation(domain.AttemptObservation{Target: attemptReportTarget(previous)}, domain.RetryAssessment{}, time.Time{})
	assertAttemptObservationUnchanged(t, prior.job, job, candidate, effect, err)
	assertAttemptObservationRecord(t, record, prior)
}

func TestAttemptObservationRequiresConfirmedAuthorization(t *testing.T) {
	for _, status := range []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting} {
		t.Run(string(status), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, status)
			before := &fixture.attempts[0]
			if status == domain.AttemptStarting {
				before.Bindings[0].DispatchAuthorizedAt = nil
			}
			record := fixture.record()
			at := before.UpdatedAt.Add(time.Second)
			obs := domain.AttemptObservation{
				Target:    attemptReportTarget(*before),
				Admission: &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at},
			}
			if _, _, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, at); err == nil || effect != domain.ObservationUnchanged {
				t.Fatalf("unauthorized observation effect = %v, error = %v, want error", effect, err)
			}
			assertAttemptObservationRecord(t, record, fixture)
		})
	}
}

func TestAttemptObservationNewFactRequiresManagerTime(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	before := fixture.attempts[0]
	record := fixture.record()
	obs := domain.AttemptObservation{
		Target: attemptReportTarget(before),
		Admission: &domain.AdmissionEvidence{
			Kind: domain.AdmissionAccepted, ObservedAt: before.UpdatedAt,
		},
	}
	if _, _, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, time.Time{}); err == nil || effect != domain.ObservationUnchanged {
		t.Fatalf("new admission without Manager time = (%v, %v), want error", effect, err)
	}
	assertAttemptObservationRecord(t, record, fixture)
}

func TestAttemptObservationOwnsMergedEvidence(t *testing.T) {
	fixture := newRecordValidationBindingHistory()
	before := fixture.attempts[0]
	record := fixture.record()
	at := before.UpdatedAt.Add(time.Second)
	sent, accepted := before.CreatedAt, before.CreatedAt.Add(time.Second)
	obs := domain.AttemptObservation{
		Target: attemptReportTarget(before),
		Transmission: &domain.TransmissionObservation{
			Evidence: domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: at, SentAt: &sent},
		},
		Admission: &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at, AcceptedAt: &accepted},
		RunRef:    &domain.RunRefObservation{Value: "execution-ref"},
	}
	_, candidate, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, at)
	if err != nil || effect != domain.ObservationAttemptOnly {
		t.Fatalf("observation effect = %v, error = %v, want attempt-only change", effect, err)
	}
	current := &candidate.Bindings[1]
	wantSent, wantAccepted := sent, accepted
	sent, accepted = time.Time{}, time.Time{}
	obs.Transmission.Evidence.Kind = domain.TransmissionAttempted
	obs.RunRef.Value = "changed"
	if !current.Transmission.SentAt.Equal(wantSent) || !current.Admission.AcceptedAt.Equal(wantAccepted) || current.Transmission.Kind != domain.TransmissionDelivered || *current.RunRef != "execution-ref" {
		t.Fatalf("report mutation changed candidate: %+v", current)
	}
	candidate.Bindings[0].AgentInstanceID = "modified"
	*current.DispatchAuthorizedAt = time.Time{}
	*current.Transmission.SentAt = time.Time{}
	*current.Admission.AcceptedAt = time.Time{}
	*current.RunRef = "modified"
	assertAttemptObservationRecord(t, record, fixture)
}

func attemptReportTarget(attempt domain.Attempt) domain.AttemptBindingRef {
	ref := domain.AttemptBindingRef{AttemptRef: domain.AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation}}
	if binding, ok := attempt.CurrentBinding(); ok {
		ref.BindingRevision, ref.AgentInstanceID = binding.Revision, binding.AgentInstanceID
	}
	return ref
}

func assertAttemptTransmission(t *testing.T, actual *domain.TransmissionEvidence, kind domain.TransmissionKind, sentAt *time.Time) {
	t.Helper()
	if actual == nil || actual.Kind != kind || (actual.SentAt == nil) != (sentAt == nil) || (sentAt != nil && !actual.SentAt.Equal(*sentAt)) {
		t.Fatalf("transmission = %+v, want %s at %v", actual, kind, sentAt)
	}
}

func assertAttemptObservationUnchanged(t *testing.T, want, actual domain.Job, candidate domain.Attempt, effect domain.ObservationEffect, err error) {
	t.Helper()
	if err != nil || effect != domain.ObservationUnchanged || !reflect.DeepEqual(candidate, domain.Attempt{}) || !reflect.DeepEqual(actual, want) {
		t.Fatalf("observation = (%+v, %+v, %v, %v), want unchanged", actual, candidate, effect, err)
	}
}

func assertAttemptObservationRecord(t *testing.T, record domain.JobRecord, fixture recordValidationSnapshot) {
	t.Helper()
	if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) || !reflect.DeepEqual(record.Events(), fixture.events) {
		t.Fatal("observation modified the confirmed record")
	}
}
