package domain_test

import (
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestJobRecordValidateStatusMatrix(t *testing.T) {
	// The expected pairs come from the Attempt state machine's job compatibility table.
	rows := []struct {
		job     domain.JobStatus
		allowed []domain.AttemptStatus
	}{
		{domain.JobQueued, []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting}},
		{domain.JobRunning, []domain.AttemptStatus{domain.AttemptRunning}},
		{domain.JobRetryWait, []domain.AttemptStatus{domain.AttemptFailed, domain.AttemptTimedOut, domain.AttemptLost, domain.AttemptCancelled}},
		{domain.JobCancelling, []domain.AttemptStatus{domain.AttemptCreated, domain.AttemptStarting, domain.AttemptRunning, domain.AttemptFailed, domain.AttemptTimedOut, domain.AttemptLost, domain.AttemptCancelled}},
		{domain.JobSucceeded, []domain.AttemptStatus{domain.AttemptSucceeded}},
		{domain.JobFailed, []domain.AttemptStatus{domain.AttemptFailed, domain.AttemptLost, domain.AttemptCancelled}},
		{domain.JobTimedOut, []domain.AttemptStatus{domain.AttemptTimedOut}},
		{domain.JobCancelled, []domain.AttemptStatus{domain.AttemptSucceeded, domain.AttemptFailed, domain.AttemptTimedOut, domain.AttemptCancelled, domain.AttemptLost}},
	}
	attemptStatuses := []domain.AttemptStatus{
		domain.AttemptCreated, domain.AttemptStarting, domain.AttemptRunning, domain.AttemptSucceeded,
		domain.AttemptFailed, domain.AttemptTimedOut, domain.AttemptCancelled, domain.AttemptLost,
	}
	var accepted, rejected int
	for _, row := range rows {
		for _, status := range attemptStatuses {
			allowed := slices.Contains(row.allowed, status)
			t.Run(fmt.Sprintf("%s/%s", row.job, status), func(t *testing.T) {
				fixture := newRecordValidationSnapshot(row.job, status)
				if err := fixture.job.Validate(); err != nil {
					t.Fatalf("matrix fixture has invalid job: %v", err)
				}
				if err := fixture.attempts[0].Validate(); err != nil {
					t.Fatalf("matrix fixture has invalid attempt: %v", err)
				}
				for i, event := range fixture.events {
					if err := event.Validate(); err != nil {
						t.Fatalf("matrix fixture has invalid event %d: %v", i, err)
					}
				}
				err := fixture.record().Validate()
				if allowed {
					if err != nil {
						t.Fatalf("allowed pair failed validation: %v", err)
					}
					accepted++
					return
				}
				requireRecordViolation(t, err, "INV-06", "CurrentAttempt.Status")
				rejected++
			})
		}
	}
	if accepted != 24 || rejected != 40 {
		t.Errorf("tested %d accepted and %d rejected pairs, want 24 accepted and 40 rejected", accepted, rejected)
	}
}

func TestJobRecordValidateAttemptHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*recordValidationSnapshot)
		invariant string
		field     string
	}{
		{"missing first attempt", func(s *recordValidationSnapshot) { s.attempts = nil }, "INV-02", "Attempts"},
		{"foreign attempt", func(s *recordValidationSnapshot) { s.attempts[1].JobID = "other-job" }, "INV-02", "JobID"},
		{"duplicate ID", func(s *recordValidationSnapshot) { s.attempts[1].ID = s.attempts[0].ID }, "INV-01", "ID"},
		{"duplicate generation", func(s *recordValidationSnapshot) { s.attempts[1].Generation = 1 }, "INV-03", "Generation"},
		{"missing initial generation", func(s *recordValidationSnapshot) { s.attempts[0].Generation = 3 }, "INV-03", "Generation"},
		{"generation gap", func(s *recordValidationSnapshot) { s.attempts[1].Generation = 3 }, "INV-03", "Generation"},
		{"too many attempts", func(s *recordValidationSnapshot) { s.job.RetryPolicy.MaxAttempts = 1 }, "INV-03", "MaxAttempts"},
		{"missing current reference", func(s *recordValidationSnapshot) { s.job.CurrentAttemptID = "unknown-attempt" }, "INV-02", "CurrentAttemptID"},
		{"stale current reference", func(s *recordValidationSnapshot) { s.job.CurrentAttemptID = s.attempts[0].ID }, "INV-03", "CurrentAttemptID"},
		{"previous active attempt", func(s *recordValidationSnapshot) { setPreviousStatus(s, domain.AttemptRunning) }, "INV-04", "Attempts"},
		{"retry after success", func(s *recordValidationSnapshot) { setPreviousStatus(s, domain.AttemptSucceeded) }, "INV-04", "Attempts"},
		{"retry after requested stop", func(s *recordValidationSnapshot) {
			setPreviousStatus(s, domain.AttemptCancelled)
			s.attempts[0].Termination.Reason.Kind = domain.TerminationStoppedByRequest
		}, "INV-04", "Attempts"},
		{"retry after cancellation before start", func(s *recordValidationSnapshot) {
			setPreviousStatus(s, domain.AttemptCancelled)
			cancelRecordAttemptBeforeDispatch(&s.attempts[0])
		}, "INV-04", "Attempts"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationHistory()
			tc.change(&fixture)
			requireRecordViolation(t, fixture.record().Validate(), tc.invariant, tc.field)
		})
	}

	t.Run("unordered history after agent stopped", func(t *testing.T) {
		fixture := newRecordValidationHistory()
		setPreviousStatus(&fixture, domain.AttemptCancelled)
		slices.Reverse(fixture.attempts)
		record := fixture.record()
		if err := record.Validate(); err != nil {
			t.Fatalf("unexpected validation error: %v", err)
		}
		if !reflect.DeepEqual(record.Attempts(), fixture.attempts) {
			t.Fatal("validation changed attempt history order or data")
		}
	})
}

func TestJobRecordValidateStatusGuards(t *testing.T) {
	for _, tc := range []struct {
		name          string
		jobStatus     domain.JobStatus
		attemptStatus domain.AttemptStatus
		change        func(*recordValidationSnapshot)
		invariant     string
		field         string
	}{
		{"retry after exhausting attempts", domain.JobRetryWait, domain.AttemptFailed, func(s *recordValidationSnapshot) {
			s.job.RetryPolicy.MaxAttempts = 1
		}, "INV-07", "MaxAttempts"},
		{"inherited terminal attempt without remaining budget", domain.JobCancelling, domain.AttemptFailed, func(s *recordValidationSnapshot) {
			s.job.RetryPolicy.MaxAttempts = 1
		}, "INV-07", "MaxAttempts"},
		{"failed lost attempt with remaining budget", domain.JobFailed, domain.AttemptLost, func(s *recordValidationSnapshot) {
			s.job.RetryPolicy.MaxAttempts = 2
		}, "INV-07", "Job.Status"},
		{"schedule decision differs from terminal decision", domain.JobRetryWait, domain.AttemptLost, func(s *recordValidationSnapshot) {
			s.job.RetrySchedule.DecidedAt = s.job.RetrySchedule.DecidedAt.Add(time.Second)
			s.job.RetrySchedule.NotBefore = s.job.RetrySchedule.DecidedAt.Add(s.job.RetryPolicy.Delay)
		}, "INV-07", "Job.RetrySchedule.DecidedAt"},
		{"schedule due differs from the stored fixed delay", domain.JobRetryWait, domain.AttemptFailed, func(s *recordValidationSnapshot) {
			s.job.RetrySchedule.NotBefore = s.job.RetrySchedule.NotBefore.Add(time.Nanosecond)
		}, "INV-07", "Job.RetrySchedule.NotBefore"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(tc.jobStatus, tc.attemptStatus)
			tc.change(&fixture)
			requireRecordViolation(t, fixture.record().Validate(), tc.invariant, tc.field)
		})
	}

	for _, status := range []domain.JobStatus{domain.JobRetryWait, domain.JobCancelling, domain.JobFailed} {
		t.Run(string(status)+" cannot retain a requested stop", func(t *testing.T) {
			fixture := newRecordValidationSnapshot(status, domain.AttemptCancelled)
			fixture.attempts[0].Termination.Reason.Kind = domain.TerminationStoppedByRequest
			if err := fixture.record().Validate(); err == nil || !strings.Contains(err.Error(), "CurrentAttempt") {
				t.Fatalf("got %v, want a current attempt guard violation", err)
			}
		})
	}

	for _, maxAttempts := range []int64{1, 2} {
		t.Run(fmt.Sprintf("cancellation after permanent rejection with budget %d", maxAttempts), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobCancelled, domain.AttemptFailed)
			fixture.job.RetryPolicy.MaxAttempts = maxAttempts
			attempt := &fixture.attempts[0]
			attempt.Termination.Reason.Kind = domain.TerminationRejectedBeforeStart
			attempt.Termination.Evidence.Basis = domain.TerminationBasisPermanentRejection
			attempt.Termination.Evidence.Facts = nil
			for _, kind := range []domain.TerminationFactKind{
				domain.TerminationFactPermanentRejection, domain.TerminationFactNeverAccepted, domain.TerminationFactNewAdmissionBlocked,
			} {
				attempt.Termination.Evidence.Facts = append(attempt.Termination.Evidence.Facts, domain.TerminationFact{
					Kind: kind, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: attempt.Termination.DecidedAt,
				})
			}
			err := fixture.record().Validate()
			if maxAttempts == 1 {
				requireRecordViolation(t, err, "INV-08", "Job.Status")
			} else if err != nil {
				t.Fatalf("cancellation may preserve permanent rejection after entering retry wait: %v", err)
			}
		})
	}

	t.Run("cancellation wins over permanent rejection before start", func(t *testing.T) {
		fixture := newRecordValidationSnapshot(domain.JobCancelled, domain.AttemptCancelled)
		attempt := &fixture.attempts[0]
		attempt.Termination.Reason.Kind = domain.TerminationCancelledBeforeStart
		attempt.Termination.Evidence.Basis = domain.TerminationBasisAgentStartBlocked
		attempt.Termination.Evidence.Facts = nil
		for _, kind := range []domain.TerminationFactKind{
			domain.TerminationFactPermanentRejection, domain.TerminationFactNeverAccepted, domain.TerminationFactNewAdmissionBlocked,
		} {
			attempt.Termination.Evidence.Facts = append(attempt.Termination.Evidence.Facts, domain.TerminationFact{
				Kind: kind, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent, ID: "agent-1"}, ConfirmedAt: attempt.Termination.DecidedAt,
			})
		}
		if err := fixture.record().Validate(); err != nil {
			t.Fatalf("cancellation with a confirmed start block should be valid: %v", err)
		}
	})
}

func TestJobRecordValidateEventHistory(t *testing.T) {
	for _, tc := range []struct {
		name      string
		change    func(*recordValidationSnapshot)
		invariant string
		field     string
	}{
		{"duplicate ID", func(s *recordValidationSnapshot) { s.events[1].ID = s.events[0].ID }, "INV-01", "ID"},
		{"foreign event", func(s *recordValidationSnapshot) { s.events[0].JobID = "other-job" }, "INV-14", "JobID"},
		{"unknown attempt target", func(s *recordValidationSnapshot) {
			s.events[1].AttemptID = snapshotPointer(domain.AttemptID("unknown"))
		}, "INV-14", "AttemptID"},
		{"unknown binding", func(s *recordValidationSnapshot) { s.events[2].BindingRevision = 2 }, "INV-14", "BindingRevision"},
		{"initial binding called a reselection", func(s *recordValidationSnapshot) { s.events[2].BindingRevision = 1 }, "INV-14", "BindingRevision"},
		{"dispatch event for an unauthorized binding", func(s *recordValidationSnapshot) { s.events[3].BindingRevision = 1 }, "INV-14", "BindingRevision"},
		{"missing acceptance event", func(s *recordValidationSnapshot) { s.events = s.events[1:] }, "INV-14", "Events"},
		{"missing creation event", func(s *recordValidationSnapshot) { s.events = append(s.events[:1], s.events[2:]...) }, "INV-14", "Events"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newRecordValidationBindingHistory()
			tc.change(&fixture)
			requireRecordViolation(t, fixture.record().Validate(), tc.invariant, tc.field)
		})
	}

	t.Run("missing creation event for an earlier attempt", func(t *testing.T) {
		fixture := newRecordValidationHistory()
		fixture.events = []domain.Event{fixture.events[0], fixture.events[2]}
		requireRecordViolation(t, fixture.record().Validate(), "INV-14", "Events")
	})
	t.Run("acceptance only refers to the first attempt", func(t *testing.T) {
		fixture := newRecordValidationHistory()
		fixture.events[0].AttemptID = &fixture.attempts[0].ID
		if err := fixture.record().Validate(); err != nil {
			t.Fatalf("acceptance may refer to the first attempt: %v", err)
		}
		fixture.events[0].AttemptID = &fixture.attempts[1].ID
		requireRecordViolation(t, fixture.record().Validate(), "INV-14", "AttemptID")
	})

	t.Run("multiple missing creation events follow attempt slice order", func(t *testing.T) {
		fixture := newRecordValidationHistory()
		fixture.events = fixture.events[:1]
		slices.Reverse(fixture.attempts)
		record := fixture.record()
		for range 20 {
			requireRecordViolation(t, record.Validate(), "INV-14", "Attempts[0]")
		}
	})

	t.Run("historical binding and status, order preserved", func(t *testing.T) {
		fixture := newRecordValidationBindingHistory()
		slices.Reverse(fixture.events)
		record := fixture.record()
		if err := record.Validate(); err != nil {
			t.Fatalf("unexpected validation error: %v", err)
		}
		if !reflect.DeepEqual(record.Events(), fixture.events) {
			t.Fatal("validation changed event order or data")
		}
	})
}

func TestJobRecordValidateCancellationEvent(t *testing.T) {
	for _, tt := range []struct {
		job     domain.JobStatus
		attempt domain.AttemptStatus
		valid   bool
	}{
		{domain.JobQueued, domain.AttemptCreated, false},
		{domain.JobSucceeded, domain.AttemptSucceeded, false},
		{domain.JobCancelling, domain.AttemptStarting, true},
		{domain.JobCancelled, domain.AttemptSucceeded, true},
	} {
		t.Run(string(tt.job), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(tt.job, tt.attempt)
			fixture.events = append(fixture.events, domain.Event{
				ID: "cancel-requested", JobID: fixture.job.ID, Kind: domain.EventJobCancellationRequested,
				JobStatus: domain.JobCancelling, RecordedAt: fixture.job.UpdatedAt,
			})
			err := fixture.record().Validate()
			if !tt.valid {
				requireRecordViolation(t, err, "INV-08", "Events[2].Kind")
			} else if err != nil {
				t.Fatalf("cancellation event with recorded intent: %v", err)
			}
		})
	}
}

func TestJobRecordValidateTerminalEventStates(t *testing.T) {
	for _, tt := range []struct {
		name          string
		job           domain.JobStatus
		attempt       domain.AttemptStatus
		eventJob      domain.JobStatus
		eventAttempt  domain.AttemptStatus
		conflictField string
	}{
		{"attempt changed terminal status", domain.JobFailed, domain.AttemptFailed, "", domain.AttemptSucceeded, "AttemptStatus"},
		{"attempt returned to active status", domain.JobQueued, domain.AttemptCreated, "", domain.AttemptFailed, "AttemptStatus"},
		{"attempt kept terminal status", domain.JobFailed, domain.AttemptFailed, "", domain.AttemptFailed, ""},
		{"job changed terminal status", domain.JobFailed, domain.AttemptFailed, domain.JobSucceeded, "", "JobStatus"},
		{"job returned to active status", domain.JobQueued, domain.AttemptCreated, domain.JobFailed, "", "JobStatus"},
		{"job kept terminal status", domain.JobFailed, domain.AttemptFailed, domain.JobFailed, "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fixture := newRecordValidationSnapshot(tt.job, tt.attempt)
			event := domain.Event{
				ID: "status-changed", JobID: fixture.job.ID, Kind: domain.EventJobStatusChanged,
				JobStatus: tt.eventJob, RecordedAt: fixture.job.UpdatedAt,
			}
			if tt.eventAttempt != "" {
				event.Kind = domain.EventAttemptStatusChanged
				event.AttemptID = &fixture.attempts[0].ID
				event.AttemptStatus = tt.eventAttempt
			}
			fixture.events = append(fixture.events, event)
			err := fixture.record().Validate()
			if tt.conflictField != "" {
				requireRecordViolation(t, err, "INV-10", "Events[2]."+tt.conflictField)
			} else if err != nil {
				t.Fatalf("matching terminal status: %v", err)
			}
		})
	}
}

func TestJobRecordValidatePreservesEarlierAttemptEvents(t *testing.T) {
	fixture := newRecordValidationHistory()
	previous := &fixture.attempts[0]
	latest := previous.Bindings[0]
	latest.Revision = 3
	previous.Bindings = []domain.AttemptBinding{
		{Revision: 1, AgentInstanceID: "old-agent", IntentRecordedAt: previous.CreatedAt}, latest,
	}
	previous.Termination.Evidence.BindingRevision = latest.Revision
	fixture.events = append(fixture.events,
		domain.Event{ID: "earlier-starting", JobID: fixture.job.ID, AttemptID: &previous.ID,
			Kind: domain.EventAttemptStatusChanged, AttemptStatus: domain.AttemptStarting,
			BindingRevision: 1, RecordedAt: previous.CreatedAt},
		domain.Event{ID: "earlier-dispatch", JobID: fixture.job.ID, AttemptID: &previous.ID,
			Kind: domain.EventAttemptDispatchAuthorized, BindingRevision: latest.Revision, RecordedAt: *latest.DispatchAuthorizedAt},
		domain.Event{ID: "earlier-failed", JobID: fixture.job.ID, AttemptID: &previous.ID,
			Kind: domain.EventAttemptStatusChanged, AttemptStatus: domain.AttemptFailed,
			BindingRevision: latest.Revision, RecordedAt: previous.Termination.DecidedAt},
		domain.Event{ID: "job-ran-before-retry", JobID: fixture.job.ID,
			Kind: domain.EventJobStatusChanged, JobStatus: domain.JobRunning, RecordedAt: previous.CreatedAt},
	)
	record := fixture.record()
	if err := record.Validate(); err != nil {
		t.Fatalf("valid history for an earlier attempt and binding: %v", err)
	}
	if !reflect.DeepEqual(record.Events(), fixture.events) {
		t.Fatal("validation changed the event history")
	}
}

func TestJobRecordValidateUsesManagerDecisionTimeForRetry(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobRetryWait, domain.AttemptFailed)
	attempt := &fixture.attempts[0]
	managerDecision := attempt.Termination.DecidedAt
	agentAcceptedAt := managerDecision.Add(5 * time.Minute)
	attempt.Bindings[0].Admission = &domain.AdmissionEvidence{
		Kind: domain.AdmissionAccepted, ObservedAt: managerDecision.Add(-time.Second), AcceptedAt: &agentAcceptedAt,
	}
	attempt.Termination.AgentEndedAt = snapshotPointer(agentAcceptedAt.Add(time.Second))
	fixture.job.RetrySchedule.DecidedAt = managerDecision.In(time.FixedZone("UTC+9", 9*60*60))
	if err := fixture.record().Validate(); err != nil {
		t.Fatalf("validation rejected timestamps from independent clocks or equivalent Manager decision instants: %v", err)
	}
}

func TestJobRecordValidatePreservesSnapshot(t *testing.T) {
	for _, invalid := range []bool{false, true} {
		t.Run(fmt.Sprintf("invalid=%t", invalid), func(t *testing.T) {
			fixture := newRecordValidationSnapshot(domain.JobRetryWait, domain.AttemptLost)
			slices.Reverse(fixture.events)
			if invalid {
				fixture.job.RetrySchedule.NotBefore = fixture.job.RetrySchedule.NotBefore.Add(time.Second)
			}
			record := fixture.record()
			err := record.Validate()
			if (err != nil) != invalid {
				t.Fatalf("got validation error %v, want error = %t", err, invalid)
			}
			after := recordValidationSnapshot{job: record.Job(), attempts: record.Attempts(), events: record.Events()}
			if !reflect.DeepEqual(after, fixture) {
				t.Fatal("validation mutated the retry policy, schedule, or history")
			}
		})
	}
}

func TestJobRecordValidateReturnsDeterministicRedactedError(t *testing.T) {
	fixture := newRecordValidationSnapshot(domain.JobSucceeded, domain.AttemptSucceeded)
	const privateJobID = "private-job-identity"
	const privateAttemptID = "private-attempt-identity"
	const privateInput = "private-input-payload"
	const privateResult = "private-output-payload"
	fixture.job.ID = privateJobID
	fixture.job.CurrentAttemptID = privateAttemptID
	fixture.job.Execution.Params = privateInput
	fixture.job.Execution.Timeout = 0
	fixture.attempts[0].Status = "invalid"
	fixture.attempts[0].Termination.Result = snapshotPointer(domain.Payload(privateResult))
	fixture.events = nil
	record := fixture.record()
	first := record.Validate()
	requireRecordViolation(t, first, "INV-05", "Timeout")
	for _, secret := range []string{privateJobID, privateAttemptID, privateInput, privateResult} {
		if strings.Contains(first.Error(), secret) {
			t.Errorf("validation error disclosed %q", secret)
		}
	}
	for range 20 {
		err := record.Validate()
		if err == nil || err.Error() != first.Error() {
			t.Fatalf("repeated validation returned %v, want %v", err, first)
		}
	}
}

type recordValidationSnapshot struct {
	job      domain.Job
	attempts []domain.Attempt
	events   []domain.Event
}

func (s recordValidationSnapshot) record() domain.JobRecord {
	return domain.NewJobRecord(s.job, s.attempts, s.events)
}

func newRecordValidationSnapshot(jobStatus domain.JobStatus, attemptStatus domain.AttemptStatus) recordValidationSnapshot {
	createdAt := time.Date(2025, 2, 1, 12, 0, 0, 0, time.UTC)
	decidedAt := createdAt.Add(time.Minute)
	job := domain.Job{
		ID:     "job-1",
		Status: jobStatus,
		Execution: domain.ExecutionSpec{
			Module: "module", ModuleVersion: "v1", Backend: "backend", Timeout: time.Minute,
		},
		RetryPolicy:      domain.RetryPolicy{MaxAttempts: 2, Delay: 5 * time.Second, Version: "stored-v1"},
		CurrentAttemptID: "attempt-1",
		CreatedAt:        createdAt,
		UpdatedAt:        decidedAt,
	}
	if jobStatus == domain.JobRetryWait {
		job.RetrySchedule = &domain.RetrySchedule{DecidedAt: decidedAt, NotBefore: decidedAt.Add(job.RetryPolicy.Delay)}
	}
	if jobStatus == domain.JobCancelling || jobStatus == domain.JobCancelled {
		job.CancelRequestedAt = snapshotPointer(createdAt.Add(30 * time.Second))
	}
	if jobStatus.IsTerminal() {
		job.FinalizedAt = snapshotPointer(decidedAt)
	}
	if jobStatus == domain.JobFailed && attemptStatus == domain.AttemptLost {
		job.RetryPolicy.MaxAttempts = 1
	}
	return recordValidationSnapshot{
		job:      job,
		attempts: []domain.Attempt{newRecordValidationAttempt(job.ID, job.CurrentAttemptID, 1, attemptStatus, createdAt, decidedAt)},
		events: []domain.Event{
			{ID: "job-accepted", JobID: job.ID, Kind: domain.EventJobAccepted, RecordedAt: createdAt},
			{ID: "attempt-created-1", JobID: job.ID, AttemptID: snapshotPointer(job.CurrentAttemptID), Kind: domain.EventAttemptCreated, RecordedAt: createdAt},
		},
	}
}

func newRecordValidationAttempt(jobID domain.JobID, id domain.AttemptID, generation domain.Generation, status domain.AttemptStatus, createdAt, decidedAt time.Time) domain.Attempt {
	attempt := domain.Attempt{
		ID: id, JobID: jobID, Generation: generation, Status: status, CreatedAt: createdAt, UpdatedAt: decidedAt,
	}
	if status == domain.AttemptCreated {
		return attempt
	}
	attempt.Bindings = []domain.AttemptBinding{{
		Revision: 1, AgentInstanceID: "agent-1", IntentRecordedAt: createdAt,
		DispatchAuthorizedAt: snapshotPointer(createdAt.Add(time.Second)),
	}}
	if status == domain.AttemptRunning {
		attempt.Bindings[0].Admission = &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: decidedAt}
	}
	if !status.IsTerminal() {
		return attempt
	}
	terminal := &domain.AttemptTermination{
		DecidedAt: decidedAt,
		Evidence: &domain.TerminationEvidence{
			Basis: domain.TerminationBasisTerminalObservation, BindingRevision: 1,
			Facts: []domain.TerminationFact{{
				Kind: domain.TerminationFactTerminalObserved, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent}, ConfirmedAt: decidedAt,
			}},
		},
	}
	switch status {
	case domain.AttemptSucceeded:
		terminal.Result = snapshotPointer(domain.Payload(""))
	case domain.AttemptFailed:
		terminal.Reason = &domain.TerminationReason{Kind: domain.TerminationExecutionFailed}
	case domain.AttemptTimedOut:
		terminal.Reason = &domain.TerminationReason{Kind: domain.TerminationExecutionTimedOut}
	case domain.AttemptCancelled:
		terminal.Reason = &domain.TerminationReason{Kind: domain.TerminationStoppedByAgent}
	case domain.AttemptLost:
		terminal.Reason = &domain.TerminationReason{Kind: domain.TerminationExecutionLost}
		terminal.Evidence.Basis = domain.TerminationBasisLostWithUncertainDispatch
		terminal.Evidence.Facts = nil
		for _, kind := range []domain.TerminationFactKind{
			domain.TerminationFactAgentRetired, domain.TerminationFactExecutionRecordUnrecoverable, domain.TerminationFactNewAdmissionBlocked,
		} {
			terminal.Evidence.Facts = append(terminal.Evidence.Facts, domain.TerminationFact{
				Kind: kind, Source: domain.TerminationSource{Kind: domain.TerminationSourceOperator, ID: "operator-1"}, ConfirmedAt: decidedAt,
			})
		}
	}
	attempt.Termination = terminal
	return attempt
}

func newRecordValidationHistory() recordValidationSnapshot {
	fixture := newRecordValidationSnapshot(domain.JobQueued, domain.AttemptFailed)
	fixture.job.CurrentAttemptID = "attempt-2"
	createdAt := fixture.attempts[0].Termination.DecidedAt.Add(fixture.job.RetryPolicy.Delay)
	fixture.job.UpdatedAt = createdAt
	fixture.attempts = append(fixture.attempts, newRecordValidationAttempt(fixture.job.ID, fixture.job.CurrentAttemptID, 2, domain.AttemptCreated, createdAt, createdAt))
	fixture.events = append(fixture.events, domain.Event{
		ID: "attempt-created-2", JobID: fixture.job.ID, AttemptID: snapshotPointer(fixture.job.CurrentAttemptID),
		Kind: domain.EventAttemptCreated, RecordedAt: createdAt,
	})
	return fixture
}

func setPreviousStatus(s *recordValidationSnapshot, status domain.AttemptStatus) {
	previous := s.attempts[0]
	s.attempts[0] = newRecordValidationAttempt(previous.JobID, previous.ID, previous.Generation, status, previous.CreatedAt, previous.UpdatedAt)
}

func cancelRecordAttemptBeforeDispatch(attempt *domain.Attempt) {
	attempt.Bindings = nil
	attempt.Termination.Reason.Kind = domain.TerminationCancelledBeforeStart
	attempt.Termination.Evidence = &domain.TerminationEvidence{
		Basis: domain.TerminationBasisNeverDispatched,
		Facts: []domain.TerminationFact{{
			Kind: domain.TerminationFactNeverDispatched, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
			ConfirmedAt: attempt.Termination.DecidedAt,
		}},
	}
}

func newRecordValidationBindingHistory() recordValidationSnapshot {
	fixture := newRecordValidationSnapshot(domain.JobRunning, domain.AttemptRunning)
	attempt := &fixture.attempts[0]
	latest := attempt.Bindings[0]
	latest.Revision = 3
	attempt.Bindings = []domain.AttemptBinding{
		{Revision: 1, AgentInstanceID: "old-agent", IntentRecordedAt: attempt.CreatedAt},
		latest,
	}
	fixture.events = append(fixture.events,
		domain.Event{ID: "binding-reselected", JobID: fixture.job.ID, AttemptID: snapshotPointer(attempt.ID),
			Kind: domain.EventAttemptBindingReselected, BindingRevision: 3, RecordedAt: attempt.CreatedAt},
		domain.Event{ID: "dispatch-authorized", JobID: fixture.job.ID, AttemptID: snapshotPointer(attempt.ID),
			Kind: domain.EventAttemptDispatchAuthorized, BindingRevision: 3, RecordedAt: *latest.DispatchAuthorizedAt},
		domain.Event{ID: "historical-status", JobID: fixture.job.ID, AttemptID: snapshotPointer(attempt.ID),
			Kind: domain.EventAttemptStatusChanged, AttemptStatus: domain.AttemptStarting, BindingRevision: 1, RecordedAt: attempt.CreatedAt},
	)
	return fixture
}

func requireRecordViolation(t *testing.T, err error, invariant, field string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), invariant) || !strings.Contains(err.Error(), field) {
		t.Fatalf("got validation error %v, want %s at %s", err, invariant, field)
	}
}
