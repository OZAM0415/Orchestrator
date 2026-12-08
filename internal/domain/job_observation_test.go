package domain_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestPlanAttemptObservationDirectCompletion(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	record := fixture.record()
	proposed := observationAttempt(fixture.attempts[0], domain.AttemptSucceeded)
	at := proposed.Termination.DecidedAt
	job, effect, err := record.PlanAttemptObservation(newAttemptObservation(proposed), domain.RetryAssessment{}, at)
	if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != domain.JobSucceeded ||
		job.FinalizedAt == nil || !job.FinalizedAt.Equal(at) || !job.UpdatedAt.Equal(at) {
		t.Fatalf("completion = (%+v, %v, %v), want a direct successful transition", job, effect, err)
	}
	if err := domain.NewJobRecord(job, record.Attempts(), record.Events()).Validate(); err == nil {
		t.Fatal("a job candidate alone should not form a valid completed snapshot")
	}
	events := append(record.Events(), domain.Event{
		ID: "result", JobID: job.ID, AttemptID: &proposed.ID,
		Kind: domain.EventJobStatusChanged, JobStatus: job.Status, AttemptStatus: proposed.Status, RecordedAt: at,
	})
	if err := domain.NewJobRecord(job, []domain.Attempt{proposed}, events).Validate(); err != nil {
		t.Fatalf("assembled terminal snapshot: %v", err)
	}
	*job.FinalizedAt = time.Time{}
	if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) ||
		!reflect.DeepEqual(record.Events(), fixture.events) {
		t.Fatal("planning or editing its result changed the source snapshot")
	}
}

func TestPlanAttemptObservationRejectsInvalidIdentityAndBindings(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*recordValidationSnapshot, *domain.AttemptObservation)
	}{
		{"different job", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.JobID = "foreign" }},
		{"future generation", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.Generation++ }},
		{"unknown attempt", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.AttemptID = "unknown" }},
		{"another reported agent", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.AgentInstanceID = "agent-2" }},
		{"future binding", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.BindingRevision++ }},
		{"other candidate job", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.Proposed.JobID = "foreign" }},
		{"other candidate attempt", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.Proposed.ID = "other" }},
		{"other candidate generation", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) { obs.Proposed.Generation++ }},
		{"reselected candidate", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) {
			obs.Proposed.Bindings[0].AgentInstanceID = "agent-2"
		}},
		{"candidate changed authorized time", func(_ *recordValidationSnapshot, obs *domain.AttemptObservation) {
			obs.Proposed.Bindings[0].DispatchAuthorizedAt = snapshotPointer(obs.Proposed.CreatedAt.Add(5 * time.Second))
		}},
		{"candidate added authorization", func(f *recordValidationSnapshot, _ *domain.AttemptObservation) {
			f.attempts[0].Bindings[0].DispatchAuthorizedAt = nil
		}},
		{"remote completion from created", func(f *recordValidationSnapshot, _ *domain.AttemptObservation) {
			f.attempts[0].Status = domain.AttemptCreated
			f.attempts[0].Bindings = nil
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			observation := newAttemptObservation(observationAttempt(fixture.attempts[0], domain.AttemptSucceeded))
			tt.change(&fixture, &observation)
			record := fixture.record()
			if err := record.Validate(); err != nil {
				t.Fatalf("test fixture: %v", err)
			}
			if _, _, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, fixture.job.UpdatedAt); err == nil {
				t.Fatal("invalid observation should be rejected")
			}
			if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) {
				t.Fatal("rejected observation changed the snapshot")
			}
		})
	}
}

func TestPlanAttemptObservationEarlierHistory(t *testing.T) {
	t.Run("previous attempt", func(t *testing.T) {
		fixture := newRecordValidationHistory()
		observation := newAttemptObservation(fixture.attempts[0])
		record := fixture.record()
		job, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{})
		if err != nil || effect != domain.ObservationUnchanged || !reflect.DeepEqual(job, fixture.job) {
			t.Fatalf("earlier observation = (%+v, %v, %v), want unchanged", job, effect, err)
		}
		observation.AttemptID = "unused-id"
		observation.Proposed.ID = observation.AttemptID
		if _, _, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{}); err == nil {
			t.Fatal("unknown attempt with an earlier generation should be rejected")
		}
	})

	t.Run("previous binding with the same agent", func(t *testing.T) {
		fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
		previous := fixture.attempts[0].Bindings[0]
		previous.DispatchAuthorizedAt = nil
		latest := fixture.attempts[0].Bindings[0]
		latest.Revision = 3
		fixture.attempts[0].Bindings = []domain.AttemptBinding{previous, latest}
		record := fixture.record()
		candidate := observationAttempt(fixture.attempts[0], domain.AttemptSucceeded)
		observation := newAttemptObservation(candidate)
		job, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, candidate.UpdatedAt)
		if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != domain.JobSucceeded {
			t.Fatalf("current binding observation = (%+v, %v, %v), want a job transition", job, effect, err)
		}
		candidate.Bindings = candidate.Bindings[1:]
		candidate.Bindings[0].Revision = 1
		candidate.Termination.Evidence.BindingRevision = 1
		observation = newAttemptObservation(candidate)
		job, effect, err = record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{})
		if err != nil || effect != domain.ObservationUnchanged || !reflect.DeepEqual(job, fixture.job) {
			t.Fatalf("earlier binding observation = (%+v, %v, %v), want unchanged", job, effect, err)
		}
		observation.BindingRevision = 2
		observation.Proposed.Bindings[0].Revision = 2
		observation.Proposed.Termination.Evidence.BindingRevision = 2
		if _, _, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{}); err == nil {
			t.Fatal("missing previous binding revision should be rejected")
		}
	})
}

func TestPlanAttemptObservationRejectsChangedBindingHistory(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	confirmed := &fixture.attempts[0]
	latest := confirmed.Bindings[0]
	latest.Revision = 3
	confirmed.Bindings = []domain.AttemptBinding{
		{Revision: 1, AgentInstanceID: "previous-agent", IntentRecordedAt: confirmed.CreatedAt}, latest,
	}
	record := fixture.record()
	for _, tt := range []struct {
		name   string
		mutate func(*domain.Attempt)
	}{
		{"previous binding changed", func(a *domain.Attempt) {
			a.Bindings[0].AgentInstanceID = "fabricated-agent"
		}},
		{"binding inserted into history", func(a *domain.Attempt) {
			inserted := a.Bindings[0]
			inserted.Revision = 2
			a.Bindings = []domain.AttemptBinding{a.Bindings[0], inserted, a.Bindings[1]}
		}},
		{"latest dispatch authorization removed", func(a *domain.Attempt) { a.Bindings[1].DispatchAuthorizedAt = nil }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate := observationAttempt(*confirmed, domain.AttemptStarting)
			tt.mutate(&candidate)
			if err := candidate.Validate(); err != nil {
				t.Fatalf("candidate model by itself must be valid: %v", err)
			}
			_, _, err := record.PlanAttemptObservation(newAttemptObservation(candidate), domain.RetryAssessment{}, candidate.UpdatedAt)
			requireRecordViolation(t, err, "INV-17", "Bindings")
		})
	}
}

func TestPlanAttemptObservationIgnoresBindingTimestampRepresentation(t *testing.T) {
	zone := time.FixedZone("other offset", 9*60*60)
	t.Run("prior binding keeps the same intent instant", func(t *testing.T) {
		fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
		confirmed := &fixture.attempts[0]
		latest := confirmed.Bindings[0]
		latest.Revision = 3
		confirmed.Bindings = []domain.AttemptBinding{
			{Revision: 1, AgentInstanceID: "previous-agent", IntentRecordedAt: confirmed.CreatedAt}, latest,
		}
		candidate := observationAttempt(*confirmed, domain.AttemptSucceeded)
		candidate.Bindings[0].IntentRecordedAt = candidate.Bindings[0].IntentRecordedAt.In(zone)
		if _, effect, err := fixture.record().PlanAttemptObservation(newAttemptObservation(candidate), domain.RetryAssessment{}, candidate.UpdatedAt); err != nil || effect != domain.ObservationJobAndAttempt {
			t.Fatalf("equivalent prior binding blocked the transition: (%v, %v)", effect, err)
		}
	})

	t.Run("current binding represents the same confirmed facts", func(t *testing.T) {
		fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
		confirmed := &fixture.attempts[0]
		binding := &confirmed.Bindings[0]
		binding.Transmission = &domain.TransmissionEvidence{
			Kind: domain.TransmissionDelivered, ObservedAt: confirmed.UpdatedAt, SentAt: binding.DispatchAuthorizedAt,
		}
		binding.Admission.AcceptedAt = &confirmed.CreatedAt
		candidate := observationAttempt(*confirmed, domain.AttemptRunning)
		proposed := &candidate.Bindings[0]
		proposed.IntentRecordedAt = proposed.IntentRecordedAt.In(zone)
		proposed.DispatchAuthorizedAt = snapshotPointer(proposed.DispatchAuthorizedAt.In(zone))
		proposed.Transmission = &domain.TransmissionEvidence{
			Kind: binding.Transmission.Kind, ObservedAt: binding.Transmission.ObservedAt.In(zone), SentAt: proposed.DispatchAuthorizedAt,
		}
		proposed.Admission = &domain.AdmissionEvidence{
			Kind: binding.Admission.Kind, ObservedAt: binding.Admission.ObservedAt.In(zone), AcceptedAt: snapshotPointer(confirmed.CreatedAt.In(zone)),
		}
		if _, effect, err := fixture.record().PlanAttemptObservation(newAttemptObservation(candidate), domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged {
			t.Fatalf("equivalent binding evidence prompted a change: (%v, %v)", effect, err)
		}
	})
}

func TestPlanAttemptObservationRejectsChangingConfirmedEvidence(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
	confirmed := &fixture.attempts[0]
	binding := &confirmed.Bindings[0]
	binding.Admission.AcceptedAt = snapshotPointer(confirmed.CreatedAt.Add(2 * time.Second))
	binding.Transmission = &domain.TransmissionEvidence{
		Kind: domain.TransmissionDelivered, ObservedAt: confirmed.UpdatedAt,
		SentAt: snapshotPointer(confirmed.CreatedAt.Add(time.Second)),
	}
	record := fixture.record()
	for _, tc := range []struct {
		name       string
		status     domain.AttemptStatus
		comparison domain.ObservationComparison
		change     func(*domain.AttemptBinding)
	}{
		{"terminal candidate changes accepted time", domain.AttemptSucceeded, domain.ObservationNew, func(b *domain.AttemptBinding) {
			b.Admission.AcceptedAt = snapshotPointer(b.Admission.AcceptedAt.Add(time.Second))
		}},
		{"terminal candidate drops accepted time", domain.AttemptSucceeded, domain.ObservationNew, func(b *domain.AttemptBinding) {
			b.Admission.AcceptedAt = nil
		}},
		{"terminal candidate downgrades confirmed delivery", domain.AttemptSucceeded, domain.ObservationNew, func(b *domain.AttemptBinding) {
			b.Transmission.Kind = domain.TransmissionAttempted
		}},
		{"terminal candidate drops send time", domain.AttemptSucceeded, domain.ObservationNew, func(b *domain.AttemptBinding) {
			b.Transmission.SentAt = nil
			b.Transmission.ObservedAt = b.Transmission.ObservedAt.In(time.FixedZone("another timezone", 9*60*60))
		}},
		{"equivalent progress changes accepted time", domain.AttemptRunning, domain.ObservationEquivalent, func(b *domain.AttemptBinding) {
			b.Admission.AcceptedAt = snapshotPointer(b.Admission.AcceptedAt.Add(time.Second))
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before, _ := record.CurrentAttempt()
			candidate := observationAttempt(before, tc.status)
			tc.change(&candidate.Bindings[0])
			if err := candidate.Validate(); err != nil {
				t.Fatalf("candidate must be independently valid: %v", err)
			}
			obs := newAttemptObservation(candidate)
			obs.Comparison = tc.comparison
			if _, effect, err := record.PlanAttemptObservation(obs, domain.RetryAssessment{}, candidate.UpdatedAt); err == nil || effect != domain.ObservationUnchanged {
				t.Fatalf("PlanAttemptObservation = (%v, %v), want rejection of the proposed evidence change", effect, err)
			}
			if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) ||
				!reflect.DeepEqual(record.Events(), fixture.events) {
				t.Fatal("rejected evidence changed the confirmed record")
			}
		})
	}
}

func TestPlanAttemptObservationMayEnrichConfirmedEvidence(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
	confirmed := &fixture.attempts[0]
	binding := &confirmed.Bindings[0]
	binding.Transmission = &domain.TransmissionEvidence{
		Kind: domain.TransmissionAttempted, ObservedAt: confirmed.UpdatedAt,
		SentAt: snapshotPointer(confirmed.CreatedAt.Add(time.Second)),
	}
	record := fixture.record()
	before, _ := record.CurrentAttempt()
	proposed := observationAttempt(before, domain.AttemptRunning)
	newBinding := &proposed.Bindings[0]
	newBinding.Transmission.Kind = domain.TransmissionDelivered
	newBinding.Transmission.ObservedAt = proposed.UpdatedAt
	newBinding.Admission.AcceptedAt = snapshotPointer(confirmed.CreatedAt.Add(2 * time.Second))
	job, effect, err := record.PlanAttemptObservation(newAttemptObservation(proposed), domain.RetryAssessment{}, proposed.UpdatedAt)
	if err != nil || effect != domain.ObservationAttemptOnly || !reflect.DeepEqual(job, fixture.job) {
		t.Fatalf("enriched facts = (%+v, %v, %v), want an attempt-only change", job, effect, err)
	}
	if !reflect.DeepEqual(record.Attempts(), fixture.attempts) {
		t.Fatal("planning enriched facts changed the confirmed attempt")
	}
	latest := domain.NewJobRecord(job, []domain.Attempt{proposed}, record.Events())
	if err := latest.Validate(); err != nil {
		t.Fatalf("assembled enriched facts failed validation: %v", err)
	}
	unchanged, _ := latest.CurrentAttempt()
	repeat := newAttemptObservation(unchanged)
	repeat.Comparison = domain.ObservationEquivalent
	zone := time.FixedZone("another timezone", 9*60*60)
	repeat.Proposed.Bindings[0].Admission.AcceptedAt = snapshotPointer(unchanged.Bindings[0].Admission.AcceptedAt.In(zone))
	repeat.Proposed.Bindings[0].Transmission.SentAt = snapshotPointer(unchanged.Bindings[0].Transmission.SentAt.In(zone))
	if repeated, effect, err := latest.PlanAttemptObservation(repeat, domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged || !reflect.DeepEqual(repeated, job) {
		t.Fatalf("equivalent evidence = (%+v, %v, %v), want unchanged", repeated, effect, err)
	}
	terminal := observationAttempt(proposed, domain.AttemptSucceeded)
	if next, effect, err := latest.PlanAttemptObservation(newAttemptObservation(terminal), domain.RetryAssessment{}, terminal.UpdatedAt); err != nil || effect != domain.ObservationJobAndAttempt || next.Status != domain.JobSucceeded {
		t.Fatalf("terminal candidate retaining established evidence = (%+v, %v, %v)", next, effect, err)
	}
}

func TestPlanAttemptObservationAlreadyTerminal(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobRetryWait, domain.AttemptFailed)
	fixture.attempts[0].Termination.AgentEndedAt = &fixture.attempts[0].UpdatedAt
	fixture.attempts[0].Bindings[0].Admission = &domain.AdmissionEvidence{
		Kind: domain.AdmissionAccepted, ObservedAt: fixture.attempts[0].CreatedAt, AcceptedAt: &fixture.attempts[0].CreatedAt,
	}
	fixture.attempts[0].Bindings[0].Transmission = &domain.TransmissionEvidence{
		Kind: domain.TransmissionDelivered, ObservedAt: fixture.attempts[0].UpdatedAt, SentAt: &fixture.attempts[0].CreatedAt,
	}
	record := fixture.record()
	current := fixture.attempts[0]
	for _, tt := range []struct {
		name       string
		status     domain.AttemptStatus
		comparison domain.ObservationComparison
		mutate     func(*domain.Attempt)
		wantErr    bool
	}{
		{"same result", domain.AttemptFailed, domain.ObservationEquivalent, nil, false},
		{"conflicting result", domain.AttemptFailed, domain.ObservationConflicting, nil, true},
		{"same classification different status", domain.AttemptTimedOut, domain.ObservationEquivalent, nil, true},
		{"same classification different reason code", domain.AttemptFailed, domain.ObservationEquivalent, func(a *domain.Attempt) {
			a.Termination.Reason.Code = "different-reason"
		}, true},
		{"same classification different known execution end", domain.AttemptFailed, domain.ObservationEquivalent, func(a *domain.Attempt) {
			a.Termination.AgentEndedAt = &a.UpdatedAt
		}, true},
		{"same classification different known admission time", domain.AttemptFailed, domain.ObservationEquivalent, func(a *domain.Attempt) {
			a.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt, AcceptedAt: &a.UpdatedAt}
		}, true},
		{"same result omits actual times", domain.AttemptFailed, domain.ObservationEquivalent, func(a *domain.Attempt) {
			a.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: a.UpdatedAt}
			transmission := *a.Bindings[0].Transmission
			transmission.SentAt = nil
			a.Bindings[0].Transmission = &transmission
			a.Termination.AgentEndedAt = nil
		}, false},
		{"late progress", domain.AttemptRunning, domain.ObservationNew, nil, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			candidate := observationAttempt(current, tt.status)
			if tt.mutate != nil {
				tt.mutate(&candidate)
			}
			observation := newAttemptObservation(candidate)
			observation.Comparison = tt.comparison
			job, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{})
			if (err != nil) != tt.wantErr {
				t.Fatalf("PlanAttemptObservation error = %v, want error %v", err, tt.wantErr)
			}
			if !tt.wantErr && (effect != domain.ObservationUnchanged || !reflect.DeepEqual(job, fixture.job)) {
				t.Fatalf("PlanAttemptObservation = (%+v, %v), want unchanged", job, effect)
			}
			if job.RetrySchedule != nil {
				job.RetrySchedule.NotBefore = time.Time{}
			}
			if !reflect.DeepEqual(record.Job(), fixture.job) || !reflect.DeepEqual(record.Attempts(), fixture.attempts) {
				t.Fatal("terminal record was changed")
			}
		})
	}
}

func TestPlanAttemptObservationAdmissionAndAttemptOnlyEffect(t *testing.T) {
	for _, tt := range []struct {
		start  domain.JobStatus
		want   domain.JobStatus
		effect domain.ObservationEffect
	}{
		{domain.JobQueued, domain.JobRunning, domain.ObservationJobAndAttempt},
		{domain.JobCancelling, domain.JobCancelling, domain.ObservationAttemptOnly},
	} {
		t.Run(string(tt.start), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(tt.start, domain.AttemptStarting)
			record := fixture.record()
			candidate := observationAttempt(fixture.attempts[0], domain.AttemptRunning)
			observation := newAttemptObservation(candidate)
			if _, _, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, time.Time{}); err == nil {
				t.Fatal("admission change with a zero manager time should be rejected")
			}
			job, effect, err := record.PlanAttemptObservation(observation, domain.RetryAssessment{}, candidate.UpdatedAt)
			if err != nil || job.Status != tt.want || effect != tt.effect {
				t.Fatalf("admission observation = (%+v, %v, %v), want %s and effect %v", job, effect, err, tt.want, tt.effect)
			}
			if tt.effect == domain.ObservationAttemptOnly && !reflect.DeepEqual(job, fixture.job) {
				t.Fatal("attempt-only change changed job fields")
			}
			assembled := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events())
			if err := assembled.Validate(); err != nil {
				t.Fatalf("assembled observation failed validation: %v", err)
			}
			if job.CancelRequestedAt != nil {
				*job.CancelRequestedAt = time.Time{}
			}
			if !reflect.DeepEqual(record.Job(), fixture.job) {
				t.Fatal("job candidate changed the confirmed cancellation intent")
			}
			same := observationAttempt(candidate, domain.AttemptRunning)
			if _, effect, err := assembled.PlanAttemptObservation(newAttemptObservation(same), domain.RetryAssessment{}, time.Time{}); err != nil || effect != domain.ObservationUnchanged {
				t.Fatalf("same facts at a different observation time = (%v, %v), want unchanged", effect, err)
			}
			regressed := observationAttempt(candidate, domain.AttemptStarting)
			regressed.Bindings[0].Admission = nil
			if _, _, err := assembled.PlanAttemptObservation(newAttemptObservation(regressed), domain.RetryAssessment{}, candidate.UpdatedAt); err == nil {
				t.Fatal("a running attempt must reject a return to STARTING")
			}
		})
	}
}

func TestPlanAttemptObservationTerminalJobOutcome(t *testing.T) {
	for _, tt := range []struct {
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
		t.Run(tt.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
			fixture.job.RetryPolicy.MaxAttempts = tt.budget
			candidate := observationAttempt(fixture.attempts[0], tt.attempt)
			retry := assessmentForObservation(fixture.job, candidate, tt.decision)
			at := candidate.UpdatedAt.Add(time.Second)
			record := fixture.record()
			job, effect, err := record.PlanAttemptObservation(newAttemptObservation(candidate), retry, at)
			if tt.want == "" {
				if err == nil {
					t.Fatal("expected an error for a missing retry assessment")
				}
				return
			}
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != tt.want {
				t.Fatalf("terminal observation = (%+v, %v, %v), want %s", job, effect, err, tt.want)
			}
			if tt.want == domain.JobRetryWait {
				decided := candidate.Termination.DecidedAt
				if job.RetrySchedule == nil || !job.RetrySchedule.DecidedAt.Equal(decided) ||
					!job.RetrySchedule.NotBefore.Equal(decided.Add(fixture.job.RetryPolicy.Delay)) {
					t.Fatalf("retry schedule = %+v, want original decision time and stored delay", job.RetrySchedule)
				}
			}
			if err := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events()).Validate(); err != nil {
				t.Fatalf("assembled record failed validation: %v", err)
			}
		})
	}

	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptStarting)
	candidate := observationAttempt(fixture.attempts[0], domain.AttemptFailed)
	for _, mutate := range []func(*domain.RetryAssessment){
		func(a *domain.RetryAssessment) { a.PolicyVersion = "other-policy" },
		func(a *domain.RetryAssessment) { a.Reason.Code = "another-failure" },
	} {
		assessment := assessmentForObservation(fixture.job, candidate, domain.RetryAllowed)
		mutate(&assessment)
		if _, _, err := fixture.record().PlanAttemptObservation(newAttemptObservation(candidate), assessment, candidate.UpdatedAt); err == nil {
			t.Fatal("a mismatched retry assessment should be rejected")
		}
	}
}

func TestPlanAttemptObservationCompletesNewCancellation(t *testing.T) {
	for _, start := range []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting} {
		t.Run(string(start), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobCancelling, start)
			current := fixture.attempts[0]
			record := fixture.record()
			candidate := observationAttempt(current, domain.AttemptCancelled)
			if start == domain.AttemptCreated {
				cancelRecordAttemptBeforeDispatch(&candidate)
			} else {
				candidate.Termination.Reason.Kind = domain.TerminationCancelledBeforeStart
				candidate.Termination.Evidence.Basis = domain.TerminationBasisAgentStartBlocked
				candidate.Termination.Evidence.Facts = nil
				for _, kind := range []domain.TerminationFactKind{
					domain.TerminationFactPermanentRejection, domain.TerminationFactNeverAccepted, domain.TerminationFactNewAdmissionBlocked,
				} {
					candidate.Termination.Evidence.Facts = append(candidate.Termination.Evidence.Facts, domain.TerminationFact{
						Kind: kind, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: candidate.Termination.DecidedAt,
					})
				}
				rejected := observationAttempt(current, domain.AttemptFailed)
				rejected.Termination.Reason.Kind = domain.TerminationRejectedBeforeStart
				rejected.Termination.Evidence.Basis = domain.TerminationBasisPermanentRejection
				rejected.Termination.Evidence.Facts = candidate.Termination.Evidence.Facts
				if err := rejected.Validate(); err != nil {
					t.Fatalf("rejection fixture: %v", err)
				}
				if _, _, err := record.PlanAttemptObservation(newAttemptObservation(rejected), domain.RetryAssessment{}, rejected.UpdatedAt); err == nil {
					t.Fatal("new pre-start rejection should not supersede confirmed cancellation intent")
				}
			}
			job, effect, err := record.PlanAttemptObservation(newAttemptObservation(candidate), domain.RetryAssessment{}, candidate.UpdatedAt)
			if err != nil || effect != domain.ObservationJobAndAttempt || job.Status != domain.JobCancelled {
				t.Fatalf("cancellation = (%+v, %v, %v), want cancellation completion", job, effect, err)
			}
			if err := domain.NewJobRecord(job, []domain.Attempt{candidate}, record.Events()).Validate(); err != nil {
				t.Fatalf("assembled cancellation: %v", err)
			}
		})
	}

	t.Run("cancellation retains observed success", func(t *testing.T) {
		fixture := newRecordValidationSnapshot(domain.JobCancelling, domain.AttemptRunning)
		candidate := observationAttempt(fixture.attempts[0], domain.AttemptSucceeded)
		next, effect, err := fixture.record().PlanAttemptObservation(newAttemptObservation(candidate), domain.RetryAssessment{}, candidate.UpdatedAt)
		if err != nil || effect != domain.ObservationJobAndAttempt || next.Status != domain.JobCancelled {
			t.Fatalf("completion after cancel = (%+v, %v, %v), want a cancelled job and successful attempt", next, effect, err)
		}
		if candidate.Status != domain.AttemptSucceeded || candidate.Termination.Result == nil {
			t.Fatal("the actual attempt result was overwritten")
		}
	})
}

func assessmentForObservation(job domain.Job, attempt domain.Attempt, decision domain.RetryDecision) domain.RetryAssessment {
	if decision == domain.RetryUnassessed {
		return domain.RetryAssessment{}
	}
	return domain.RetryAssessment{
		Decision: decision, PolicyVersion: job.RetryPolicy.Version, JobID: job.ID,
		AttemptID: attempt.ID, Generation: attempt.Generation, Status: attempt.Status, Reason: *attempt.Termination.Reason,
	}
}

func newAttemptObservation(a domain.Attempt) domain.AttemptObservation {
	obs := domain.AttemptObservation{JobID: a.JobID, AttemptID: a.ID, Generation: a.Generation, Proposed: a}
	if binding, exists := a.CurrentBinding(); exists {
		obs.BindingRevision, obs.AgentInstanceID = binding.Revision, binding.AgentInstanceID
	}
	return obs
}

func observationAttempt(previous domain.Attempt, status domain.AttemptStatus) domain.Attempt {
	at := previous.UpdatedAt.Add(time.Minute)
	a := newRecordValidationAttempt(previous.JobID, previous.ID, previous.Generation, status, previous.CreatedAt, at)
	if len(previous.Bindings) != 0 {
		a.Bindings = make([]domain.AttemptBinding, len(previous.Bindings))
		copy(a.Bindings, previous.Bindings)
		current := &a.Bindings[len(a.Bindings)-1]
		if status == domain.AttemptRunning && current.Admission == nil {
			current.Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at}
		}
		if a.Termination != nil {
			a.Termination.Evidence.BindingRevision = current.Revision
		}
	}
	return a
}
