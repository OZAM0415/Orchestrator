package domain_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestPlanAttemptObservationDirectCompletion(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	current := fixture.attempts[0]
	record := fixture.record()
	at := current.UpdatedAt.Add(time.Minute)
	report := jobTerminalObservation(current, domain.AttemptSucceeded, at)
	job, attempt, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, at)
	if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != domain.JobSucceeded ||
		attempt.Status != domain.AttemptSucceeded || attempt.Bindings[0].Admission != nil ||
		job.FinalizedAt == nil || !job.FinalizedAt.Equal(at) || !attempt.Termination.DecidedAt.Equal(at) {
		t.Fatalf("completion = (%+v, %+v, %v, %v), want direct successful transition", job, attempt, effect, err)
	}
	if err := domain.NewJobRecord(job, record.Attempts(), record.Events()).Validate(); err == nil {
		t.Fatal("a job candidate alone should not form a valid completed snapshot")
	}
	events := append(record.Events(), domain.Event{
		ID: "result", JobID: job.ID, AttemptID: &attempt.ID,
		Kind: domain.EventJobStatusChanged, JobStatus: job.Status, AttemptStatus: attempt.Status, RecordedAt: at,
	})
	if err := domain.NewJobRecord(job, []domain.Attempt{attempt}, events).Validate(); err != nil {
		t.Fatalf("assembled terminal snapshot: %v", err)
	}
	*job.FinalizedAt = time.Time{}
	if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) ||
		!reflect.DeepEqual(record.Events(), fixture.events) {
		t.Fatal("planning or editing its result changed the source snapshot")
	}
}

func TestPlanAttemptObservationRejectsNoConfirmedAuthorization(t *testing.T) {
	for _, start := range []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting} {
		t.Run(string(start), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, start)
			at := fixture.job.UpdatedAt.Add(time.Minute)
			report := jobTerminalObservation(fixture.attempts[0], domain.AttemptSucceeded, at)
			if start == domain.AttemptStarting {
				fixture.attempts[0].Bindings[0].DispatchAuthorizedAt = nil
			}
			record := fixture.record()
			if err := record.Validate(); err != nil {
				t.Fatalf("invalid fixture: %v", err)
			}
			if _, _, _, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, at); err == nil {
				t.Fatal("remote completion without confirmed authorization was accepted")
			}
			if !reflect.DeepEqual(record.Attempts(), fixture.attempts) {
				t.Fatal("rejected observation changed the original attempt")
			}
		})
	}
}

func TestPlanAttemptObservationEarlierAttempt(t *testing.T) {
	fixture := newRecordValidationHistory()
	current := fixture.attempts[0]
	report := jobTerminalObservation(current, domain.AttemptFailed, current.UpdatedAt)
	record := fixture.record()
	job, attempt, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{})
	if err != nil || effect != domain.ObservationUnchanged || attempt.ID != "" || !reflect.DeepEqual(job, fixture.job) {
		t.Fatalf("previous attempt = (%+v, %+v, %v, %v), want unchanged", job, attempt, effect, err)
	}
	report.Target.AttemptID = "unused-id"
	if _, _, _, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err == nil {
		t.Fatal("unknown attempt with an earlier generation should be rejected")
	}
}

func TestPlanAttemptObservationAdmissionAndAttemptOnlyEffect(t *testing.T) {
	for _, test := range []struct {
		job    domain.JobStatus
		want   domain.JobStatus
		effect domain.ObservationEffect
	}{
		{domain.JobQueued, domain.JobRunning, domain.ObservationJobAndAttempt},
		{domain.JobCancelling, domain.JobCancelling, domain.ObservationAttemptOnly},
	} {
		t.Run(string(test.job), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(test.job, domain.AttemptStarting)
			record := fixture.record()
			current := fixture.attempts[0]
			at := current.UpdatedAt.Add(time.Minute)
			report := domain.AttemptObservation{
				Target:    jobObservationTarget(current),
				Admission: &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at},
			}
			if _, _, _, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err == nil {
				t.Fatal("admission change with a zero Manager time should be rejected")
			}
			job, attempt, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, at)
			if err != nil || job.Status != test.want || attempt.Status != domain.AttemptRunning || effect != test.effect {
				t.Fatalf("admission observation = (%+v, %+v, %v, %v), want %s and effect %v", job, attempt, effect, err, test.want, test.effect)
			}
			if effect == domain.ObservationAttemptOnly && !reflect.DeepEqual(job, fixture.job) {
				t.Fatal("attempt-only change changed job fields")
			}
			assembled := domain.NewJobRecord(job, []domain.Attempt{attempt}, record.Events())
			if err := assembled.Validate(); err != nil {
				t.Fatalf("assembled observation failed validation: %v", err)
			}
			report.Admission.ObservedAt = at.Add(time.Minute)
			if _, _, effect, err := assembled.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged {
				t.Fatalf("same admission facts = (%v, %v), want unchanged", effect, err)
			}
			if job.CancelRequestedAt != nil {
				*job.CancelRequestedAt = time.Time{}
			}
			if !reflect.DeepEqual(record.Job(), fixture.job) {
				t.Fatal("job candidate changed the confirmed cancellation intent")
			}
		})
	}
}

func TestPlanAttemptObservationTerminalJobOutcome(t *testing.T) {
	for _, test := range []struct {
		name     string
		attempt  domain.AttemptStatus
		budget   int64
		decision domain.RetryDecision
		want     domain.JobStatus
	}{
		{"success needs no policy", domain.AttemptSucceeded, 2, domain.RetryUnassessed, domain.JobSucceeded},
		{"failed and eligible", domain.AttemptFailed, 2, domain.RetryAllowed, domain.JobRetryWait},
		{"failed and denied", domain.AttemptFailed, 2, domain.RetryDenied, domain.JobFailed},
		{"failed without budget needs no policy", domain.AttemptFailed, 1, domain.RetryUnassessed, domain.JobFailed},
		{"failed without assessment", domain.AttemptFailed, 2, domain.RetryUnassessed, ""},
		{"timed out and eligible", domain.AttemptTimedOut, 2, domain.RetryAllowed, domain.JobRetryWait},
		{"timed out and denied", domain.AttemptTimedOut, 2, domain.RetryDenied, domain.JobTimedOut},
		{"agent stopped and eligible", domain.AttemptCancelled, 2, domain.RetryAllowed, domain.JobRetryWait},
		{"agent stopped and denied", domain.AttemptCancelled, 2, domain.RetryDenied, domain.JobFailed},
		{"lost and remaining attempts", domain.AttemptLost, 2, domain.RetryUnassessed, domain.JobRetryWait},
		{"lost without budget", domain.AttemptLost, 1, domain.RetryUnassessed, domain.JobFailed},
	} {
		t.Run(test.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			fixture.job.RetryPolicy.MaxAttempts = test.budget
			current := fixture.attempts[0]
			at := current.UpdatedAt.Add(time.Minute)
			report := jobTerminalObservation(current, test.attempt, at.Add(-time.Second))
			retry := domain.RetryAssessment{}
			if test.decision != domain.RetryUnassessed {
				retry = jobObservationRetry(fixture.job, current, test.attempt, *report.Terminal.Reason, test.decision)
			}
			record := fixture.record()
			job, attempt, effect, err := record.PlanAttemptObservation(report, retry, at)
			if test.want == "" {
				if err == nil {
					t.Fatal("expected an error for a missing retry assessment")
				}
				return
			}
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != test.want || attempt.Status != test.attempt {
				t.Fatalf("terminal observation = (%+v, %+v, %v, %v), want %s / %s", job, attempt, effect, err, test.want, test.attempt)
			}
			if test.want == domain.JobRetryWait {
				if job.RetrySchedule == nil || !job.RetrySchedule.DecidedAt.Equal(at) ||
					!job.RetrySchedule.NotBefore.Equal(at.Add(fixture.job.RetryPolicy.Delay)) {
					t.Fatalf("retry schedule = %+v, want Manager decision time and stored delay", job.RetrySchedule)
				}
			}
			assembled := domain.NewJobRecord(job, []domain.Attempt{attempt}, record.Events())
			if err := assembled.Validate(); err != nil {
				t.Fatalf("assembled record failed validation: %v", err)
			}
			unchanged, _, effect, err := assembled.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{})
			if err != nil || effect != domain.ObservationUnchanged || !reflect.DeepEqual(job, unchanged) {
				t.Fatalf("repeated outcome = (%+v, %v, %v), want original job and reservation", unchanged, effect, err)
			}
		})
	}
}

func TestPlanAttemptObservationRejectsMismatchedRetryAssessment(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	current := fixture.attempts[0]
	at := current.UpdatedAt.Add(time.Minute)
	report := jobTerminalObservation(current, domain.AttemptFailed, at)
	for _, mutate := range []func(*domain.RetryAssessment){
		func(a *domain.RetryAssessment) { a.PolicyVersion = "other-policy" },
		func(a *domain.RetryAssessment) { a.Reason.Code = "another-failure" },
	} {
		assessment := jobObservationRetry(fixture.job, current, domain.AttemptFailed, *report.Terminal.Reason, domain.RetryAllowed)
		mutate(&assessment)
		if _, _, _, err := fixture.record().PlanAttemptObservation(report, assessment, at); err == nil {
			t.Fatal("a mismatched retry assessment should be rejected")
		}
	}
}

func TestPlanAttemptObservationTerminatesRunningAttempt(t *testing.T) {
	for _, test := range []struct {
		attempt domain.AttemptStatus
		job     domain.JobStatus
	}{
		{domain.AttemptSucceeded, domain.JobSucceeded},
		{domain.AttemptFailed, domain.JobFailed},
		{domain.AttemptTimedOut, domain.JobTimedOut},
		{domain.AttemptCancelled, domain.JobFailed},
		{domain.AttemptLost, domain.JobFailed},
	} {
		t.Run(string(test.attempt), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
			fixture.job.RetryPolicy.MaxAttempts = 1
			current := fixture.attempts[0]
			at := current.UpdatedAt.Add(time.Minute)
			report := jobTerminalObservation(current, test.attempt, at)
			job, attempt, effect, err := fixture.record().PlanAttemptObservation(report, domain.RetryAssessment{}, at)
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != test.job || attempt.Status != test.attempt {
				t.Fatalf("terminal observation = (%+v, %+v, %v, %v), want %s / %s", job, attempt, effect, err, test.job, test.attempt)
			}
			if !reflect.DeepEqual(attempt.Bindings, current.Bindings) {
				t.Fatal("the terminal result changed confirmed execution evidence")
			}
		})
	}
}

func TestPlanAttemptObservationCompletesNewCancellation(t *testing.T) {
	for _, start := range []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting, domain.AttemptRunning} {
		t.Run(string(start), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobCancelling, start)
			record := fixture.record()
			current := fixture.attempts[0]
			at := current.UpdatedAt.Add(time.Minute)
			report := domain.AttemptObservation{Target: jobObservationTarget(current)}
			expected := domain.AttemptCancelled
			switch start {
			case domain.AttemptCreated:
				report.Terminal = &domain.AttemptTerminalReport{Basis: domain.TerminationBasisNeverDispatched, Facts: []domain.TerminationFact{
					{Kind: domain.TerminationFactNeverDispatched, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager}, ConfirmedAt: at},
				}}
			case domain.AttemptStarting:
				report.Terminal = &domain.AttemptTerminalReport{
					Basis:  domain.TerminationBasisPermanentRejection,
					Reason: &domain.TerminationReason{Kind: domain.TerminationRejectedBeforeStart, Code: "rejected"},
				}
				for _, kind := range []domain.TerminationFactKind{
					domain.TerminationFactPermanentRejection, domain.TerminationFactNeverAccepted, domain.TerminationFactNewAdmissionBlocked,
				} {
					report.Terminal.Facts = append(report.Terminal.Facts, domain.TerminationFact{
						Kind: kind, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: at,
					})
				}
			case domain.AttemptRunning:
				expected = domain.AttemptSucceeded
				report = jobTerminalObservation(current, expected, at)
			}
			job, attempt, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, at)
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != domain.JobCancelled || attempt.Status != expected {
				t.Fatalf("cancellation = (%+v, %+v, %v, %v), want cancellation of job and %s attempt", job, attempt, effect, err, expected)
			}
			if start == domain.AttemptStarting && !reflect.DeepEqual(attempt.Termination.Evidence.Facts, report.Terminal.Facts) {
				t.Fatal("canceling the rejected attempt lost the rejection facts")
			}
			if err := domain.NewJobRecord(job, []domain.Attempt{attempt}, record.Events()).Validate(); err != nil {
				t.Fatalf("assembled cancellation: %v", err)
			}
		})
	}
}

func TestPlanAttemptObservationRejectsAdmissionInRepeatedPreStartCancellation(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobCancelling, domain.AttemptStarting)
	current := fixture.attempts[0]
	at := current.UpdatedAt.Add(time.Minute)
	report := domain.AttemptObservation{
		Target: jobObservationTarget(current),
		Terminal: &domain.AttemptTerminalReport{
			Basis: domain.TerminationBasisAgentStartBlocked,
			Facts: []domain.TerminationFact{
				{Kind: domain.TerminationFactNeverAccepted, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: at},
				{Kind: domain.TerminationFactNewAdmissionBlocked, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: at},
			},
		},
	}
	job, attempt, _, err := fixture.record().PlanAttemptObservation(report, domain.RetryAssessment{}, at)
	if err != nil {
		t.Fatalf("initial cancellation: %v", err)
	}
	record := domain.NewJobRecord(job, []domain.Attempt{attempt}, fixture.events)
	if _, _, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged {
		t.Fatalf("identical cancellation = (%v, %v), want unchanged", effect, err)
	}
	report.Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at}
	if _, _, _, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err == nil {
		t.Fatal("a repeated pre-start cancellation contradicting confirmed non-admission was accepted")
	}
	if got, _ := record.CurrentAttempt(); !reflect.DeepEqual(got, attempt) {
		t.Fatal("contradictory replay changed the confirmed attempt")
	}
}

func TestPlanAttemptObservationReplaysPreStartDecisionsFromEarlierSnapshots(t *testing.T) {
	for _, test := range []struct {
		basis   domain.TerminationBasis
		job     domain.JobStatus
		attempt domain.AttemptStatus
		reason  domain.TerminationReasonKind
	}{
		{domain.TerminationBasisAgentStartBlocked, domain.JobCancelled, domain.AttemptCancelled, domain.TerminationCancelledBeforeStart},
		{domain.TerminationBasisPermanentRejection, domain.JobFailed, domain.AttemptFailed, domain.TerminationRejectedBeforeStart},
	} {
		t.Run(string(test.basis), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(test.job, test.attempt)
			current := &fixture.attempts[0]
			current.Bindings[0].DispatchAuthorizedAt = nil
			facts := []domain.TerminationFact{
				{Kind: domain.TerminationFactNeverAccepted, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: current.UpdatedAt},
				{Kind: domain.TerminationFactNewAdmissionBlocked, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: current.UpdatedAt},
			}
			if test.basis == domain.TerminationBasisPermanentRejection {
				facts = append(facts, domain.TerminationFact{Kind: domain.TerminationFactPermanentRejection, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: current.UpdatedAt})
			}
			current.Termination.Evidence.Basis = test.basis
			current.Termination.Evidence.Facts = facts
			current.Termination.Reason.Kind = test.reason
			record := fixture.record()
			if err := record.Validate(); err != nil {
				t.Fatalf("invalid earlier snapshot: %v", err)
			}
			report := domain.AttemptObservation{
				Target: jobObservationTarget(*current),
				Terminal: &domain.AttemptTerminalReport{
					Basis: test.basis, Reason: current.Termination.Reason, Facts: facts,
				},
			}
			job, attempt, effect, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{})
			if err != nil || effect != domain.ObservationUnchanged || attempt.ID != "" || !reflect.DeepEqual(job, fixture.job) {
				t.Fatalf("identical earlier decision = (%+v, %+v, %v, %v), want unchanged", job, attempt, effect, err)
			}
		})
	}
}

func TestPlanAttemptObservationRejectsConflictingAdmissionInRepeatedRecovery(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobFailed, domain.AttemptLost)
	current := &fixture.attempts[0]
	current.Termination.Evidence.Basis = domain.TerminationBasisLostWithDeliveryEvidence
	current.Bindings[0].Admission = &domain.AdmissionEvidence{
		Kind: domain.AdmissionAccepted, ObservedAt: current.UpdatedAt, AcceptedAt: snapshotPointer(current.CreatedAt.Add(time.Second)),
	}
	record := fixture.record()
	report := jobTerminalObservation(*current, domain.AttemptLost, current.UpdatedAt)
	report.Admission = &domain.AdmissionEvidence{
		Kind: domain.AdmissionAccepted, ObservedAt: current.UpdatedAt, AcceptedAt: snapshotPointer(current.CreatedAt.Add(2 * time.Second)),
	}
	if _, _, _, err := record.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err == nil {
		t.Fatal("repeated recovery with a contradictory acceptance time was accepted")
	}
	if got, _ := record.CurrentAttempt(); !reflect.DeepEqual(got, *current) {
		t.Fatal("contradictory recovery changed the confirmed attempt")
	}
}

func TestPlanAttemptObservationRecoveryKeepsKnownExecutionEnd(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	fixture.job.RetryPolicy.MaxAttempts = 1
	current := &fixture.attempts[0]
	at := current.UpdatedAt.Add(time.Minute)
	endedAt := at.Add(-time.Hour)
	report := jobTerminalObservation(*current, domain.AttemptLost, at)
	report.Recovery.AgentEndedAt = &endedAt
	if _, _, _, err := fixture.record().PlanAttemptObservation(report, domain.RetryAssessment{}, at); err == nil {
		t.Fatal("known execution end must not be used for uncertain dispatch")
	}
	current.Bindings[0].Transmission = &domain.TransmissionEvidence{Kind: domain.TransmissionDelivered, ObservedAt: current.UpdatedAt}
	job, attempt, effect, err := fixture.record().PlanAttemptObservation(report, domain.RetryAssessment{}, at)
	if err != nil || effect != domain.ObservationJobAndAttempt || attempt.Termination.AgentEndedAt == nil ||
		!attempt.Termination.AgentEndedAt.Equal(endedAt) || attempt.Termination.Evidence.Basis != domain.TerminationBasisLostWithDeliveryEvidence {
		t.Fatalf("recovery = (%+v, %v, %v), want loss with delivery evidence and known end time", attempt, effect, err)
	}
	*report.Recovery.AgentEndedAt = endedAt.Add(time.Minute)
	if attempt.Termination.AgentEndedAt.Equal(*report.Recovery.AgentEndedAt) {
		t.Fatal("termination shares the report's actual end time")
	}
	assembled := domain.NewJobRecord(job, []domain.Attempt{attempt}, fixture.events)
	if _, _, _, err := assembled.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err == nil {
		t.Fatal("recovery with a contradictory execution end was accepted")
	}
	report.Recovery.AgentEndedAt = nil
	if _, _, effect, err := assembled.PlanAttemptObservation(report, domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged {
		t.Fatalf("repeat without actual end time = (%v, %v), want unchanged", effect, err)
	}
}

func jobObservationTarget(attempt domain.Attempt) domain.AttemptBindingRef {
	ref := domain.AttemptBindingRef{
		AttemptRef: domain.AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation},
	}
	if binding, exists := attempt.CurrentBinding(); exists {
		ref.BindingRevision = binding.Revision
		ref.AgentInstanceID = binding.AgentInstanceID
	}
	return ref
}

func jobTerminalObservation(attempt domain.Attempt, status domain.AttemptStatus, at time.Time) domain.AttemptObservation {
	term := newRecordValidationAttempt(attempt.JobID, attempt.ID, attempt.Generation, status, attempt.CreatedAt, at).Termination
	report := domain.AttemptObservation{Target: jobObservationTarget(attempt)}
	if status == domain.AttemptLost {
		report.Recovery = &domain.AttemptRecoveryEvidence{Facts: term.Evidence.Facts, TerminalUnavailable: true}
	} else {
		report.Terminal = &domain.AttemptTerminalReport{
			Basis: term.Evidence.Basis, Facts: term.Evidence.Facts, Reason: term.Reason, Result: term.Result,
		}
	}
	return report
}

func jobObservationRetry(job domain.Job, attempt domain.Attempt, status domain.AttemptStatus, reason domain.TerminationReason, decision domain.RetryDecision) domain.RetryAssessment {
	return domain.RetryAssessment{
		Decision: decision, PolicyVersion: job.RetryPolicy.Version, JobID: job.ID,
		AttemptID: attempt.ID, Generation: attempt.Generation, Status: status, Reason: reason,
	}
}
