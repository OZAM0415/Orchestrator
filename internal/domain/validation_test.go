package domain_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestExecutionSpecValidate(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*domain.ExecutionSpec)
		field  string
	}{
		{name: "opaque empty parameters"},
		{name: "opaque non-JSON parameters", change: func(v *domain.ExecutionSpec) { v.Params = "unparsed" }},
		{name: "zero value", change: func(v *domain.ExecutionSpec) { *v = domain.ExecutionSpec{} }, field: "Module"},
		{name: "empty module", change: func(v *domain.ExecutionSpec) { v.Module = "" }, field: "Module"},
		{name: "empty version", change: func(v *domain.ExecutionSpec) { v.ModuleVersion = "" }, field: "ModuleVersion"},
		{name: "empty backend", change: func(v *domain.ExecutionSpec) { v.Backend = "" }, field: "Backend"},
		{name: "zero timeout", change: func(v *domain.ExecutionSpec) { v.Timeout = 0 }, field: "Timeout"},
		{name: "negative timeout", change: func(v *domain.ExecutionSpec) { v.Timeout = -time.Second }, field: "Timeout"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			spec := validationJob(domain.JobQueued).Execution
			if tt.change != nil {
				tt.change(&spec)
			}
			checkModelValidation(t, spec.Validate(), "INV-05", tt.field)
		})
	}
}

func TestRetryPolicyValidate(t *testing.T) {
	for _, tt := range []struct {
		name   string
		change func(*domain.RetryPolicy)
		field  string
	}{
		{name: "fixed delay"},
		{name: "zero delay", change: func(v *domain.RetryPolicy) { v.Delay = 0 }},
		{name: "single attempt", change: func(v *domain.RetryPolicy) { v.MaxAttempts = 1 }},
		{name: "zero value", change: func(v *domain.RetryPolicy) { *v = domain.RetryPolicy{} }, field: "Version"},
		{name: "empty version", change: func(v *domain.RetryPolicy) { v.Version = "" }, field: "Version"},
		{name: "zero attempts", change: func(v *domain.RetryPolicy) { v.MaxAttempts = 0 }, field: "MaxAttempts"},
		{name: "negative attempts", change: func(v *domain.RetryPolicy) { v.MaxAttempts = -1 }, field: "MaxAttempts"},
		{name: "negative delay", change: func(v *domain.RetryPolicy) { v.Delay = -time.Second }, field: "Delay"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			policy := validationJob(domain.JobQueued).RetryPolicy
			if tt.change != nil {
				tt.change(&policy)
			}
			checkModelValidation(t, policy.Validate(), "INV-05", tt.field)
		})
	}
}

func TestJobValidate(t *testing.T) {
	for _, status := range []domain.JobStatus{
		domain.JobQueued, domain.JobRunning, domain.JobRetryWait, domain.JobCancelling,
		domain.JobSucceeded, domain.JobFailed, domain.JobTimedOut, domain.JobCancelled,
	} {
		t.Run(string(status), func(t *testing.T) {
			if err := validationJob(status).Validate(); err != nil {
				t.Fatalf("Validate() = %v, want nil", err)
			}
		})
	}

	for _, tt := range []struct {
		name   string
		status domain.JobStatus
		change func(*domain.Job)
		inv    string
		field  string
	}{
		{"zero value", domain.JobQueued, func(j *domain.Job) { *j = domain.Job{} }, "INV-01", "ID"},
		{"missing current attempt", domain.JobQueued, func(j *domain.Job) { j.CurrentAttemptID = "" }, "INV-02", "CurrentAttemptID"},
		{"unknown status", domain.JobQueued, func(j *domain.Job) { j.Status = "unknown" }, "INV-06", "Status"},
		{"missing creation time", domain.JobQueued, func(j *domain.Job) { j.CreatedAt = time.Time{} }, "INV-13", "CreatedAt"},
		{"missing update time", domain.JobQueued, func(j *domain.Job) { j.UpdatedAt = time.Time{} }, "INV-13", "UpdatedAt"},
		{"missing retry schedule", domain.JobRetryWait, func(j *domain.Job) { j.RetrySchedule = nil }, "INV-07", "RetrySchedule"},
		{"retry schedule outside retry wait", domain.JobRunning, func(j *domain.Job) { j.RetrySchedule = &domain.RetrySchedule{} }, "INV-07", "RetrySchedule"},
		{"missing retry decision time", domain.JobRetryWait, func(j *domain.Job) { j.RetrySchedule.DecidedAt = time.Time{} }, "INV-07", "RetrySchedule.DecidedAt"},
		{"missing retry due time", domain.JobRetryWait, func(j *domain.Job) { j.RetrySchedule.NotBefore = time.Time{} }, "INV-07", "RetrySchedule.NotBefore"},
		{"retry due before decision", domain.JobRetryWait, func(j *domain.Job) { j.RetrySchedule.NotBefore = j.RetrySchedule.DecidedAt.Add(-time.Second) }, "INV-07", "RetrySchedule.NotBefore"},
		{"missing in-progress cancellation intent", domain.JobCancelling, func(j *domain.Job) { j.CancelRequestedAt = nil }, "INV-08", "CancelRequestedAt"},
		{"missing completed cancellation intent", domain.JobCancelled, func(j *domain.Job) { j.CancelRequestedAt = nil }, "INV-08", "CancelRequestedAt"},
		{"cancellation intent conflicts with retry schedule", domain.JobRetryWait, func(j *domain.Job) { j.CancelRequestedAt = &j.CreatedAt }, "INV-08", "CancelRequestedAt"},
		{"zero cancellation time", domain.JobCancelling, func(j *domain.Job) { j.CancelRequestedAt = &time.Time{} }, "INV-13", "CancelRequestedAt"},
		{"missing finalization time", domain.JobSucceeded, func(j *domain.Job) { j.FinalizedAt = nil }, "INV-06", "FinalizedAt"},
		{"unexpected finalization time", domain.JobCancelling, func(j *domain.Job) { j.FinalizedAt = &j.CreatedAt }, "INV-06", "FinalizedAt"},
		{"zero finalization time", domain.JobFailed, func(j *domain.Job) { j.FinalizedAt = &time.Time{} }, "INV-13", "FinalizedAt"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			job := validationJob(tt.status)
			tt.change(&job)
			checkModelValidation(t, job.Validate(), tt.inv, tt.field)
		})
	}
}

func TestJobValidateOrdersErrorsAndPreservesSafeContext(t *testing.T) {
	job := validationJob(domain.JobQueued)
	job.ID = "private-job-id"
	job.Execution.Module = "private-module"
	job.Execution.Params = "private-parameters"
	job.Execution.Timeout = 0
	job.RetryPolicy.Version = ""

	for i := 0; i < 5; i++ {
		err := job.Validate()
		checkModelValidation(t, err, "INV-05", "Timeout")
		if !strings.Contains(err.Error(), "Execution") || errors.Unwrap(err) == nil {
			t.Fatalf("Validate() = %v, want wrapped execution error", err)
		}
		for _, private := range []string{"private-job-id", "private-module", "private-parameters"} {
			if strings.Contains(err.Error(), private) {
				t.Error("Validate() disclosed a private value")
			}
		}
	}

	job.Execution.Timeout = time.Second
	err := job.Validate()
	checkModelValidation(t, err, "INV-05", "Version")
	if !strings.Contains(err.Error(), "RetryPolicy") || errors.Unwrap(err) == nil {
		t.Fatalf("Validate() = %v, want wrapped retry policy error", err)
	}
}

func TestEventValidate(t *testing.T) {
	attemptID := domain.AttemptID("attempt")
	events := []domain.Event{
		{Kind: domain.EventJobAccepted},
		{Kind: domain.EventJobAccepted, JobStatus: domain.JobQueued, AttemptID: &attemptID, AttemptStatus: domain.AttemptCreated},
		{Kind: domain.EventAttemptCreated, AttemptID: &attemptID},
		{Kind: domain.EventAttemptBindingReselected, AttemptID: &attemptID, BindingRevision: 2},
		{Kind: domain.EventAttemptDispatchAuthorized, AttemptID: &attemptID, BindingRevision: 1},
		{Kind: domain.EventJobStatusChanged, JobStatus: domain.JobRunning},
		{Kind: domain.EventAttemptStatusChanged, AttemptID: &attemptID, AttemptStatus: domain.AttemptStarting},
		{Kind: domain.EventJobCancellationRequested},
		{Kind: domain.EventJobStatusChanged, JobStatus: domain.JobRunning, AttemptStatus: domain.AttemptRunning, AttemptID: &attemptID},
	}
	for _, event := range events {
		event.ID = "event"
		event.JobID = "job"
		event.RecordedAt = time.Unix(100, 0)
		if err := event.Validate(); err != nil {
			t.Errorf("%s event Validate() = %v, want nil", event.Kind, err)
		}
	}

	for _, tt := range []struct {
		name   string
		change func(*domain.Event)
		inv    string
		field  string
	}{
		{"zero value", func(e *domain.Event) { *e = domain.Event{} }, "INV-01", "ID"},
		{"missing job id", func(e *domain.Event) { e.JobID = "" }, "INV-01", "JobID"},
		{"unknown kind", func(e *domain.Event) { e.Kind = "unknown" }, "INV-14", "Kind"},
		{"missing record time", func(e *domain.Event) { e.RecordedAt = time.Time{} }, "INV-13", "RecordedAt"},
		{"missing required attempt id", func(e *domain.Event) { e.Kind = domain.EventAttemptCreated }, "INV-14", "AttemptID"},
		{"empty supplied attempt id", func(e *domain.Event) { e.AttemptID = new(domain.AttemptID) }, "INV-01", "AttemptID"},
		{"binding reference without attempt id", func(e *domain.Event) { e.BindingRevision = 1 }, "INV-14", "AttemptID"},
		{"attempt status without attempt id", func(e *domain.Event) { e.AttemptStatus = domain.AttemptCreated }, "INV-14", "AttemptID"},
		{"missing reselection binding", func(e *domain.Event) { e.Kind = domain.EventAttemptBindingReselected; e.AttemptID = &attemptID }, "INV-14", "BindingRevision"},
		{"missing authorization binding", func(e *domain.Event) { e.Kind = domain.EventAttemptDispatchAuthorized; e.AttemptID = &attemptID }, "INV-14", "BindingRevision"},
		{"missing job status change value", func(e *domain.Event) { e.Kind = domain.EventJobStatusChanged }, "INV-14", "JobStatus"},
		{"missing attempt status change value", func(e *domain.Event) { e.Kind = domain.EventAttemptStatusChanged; e.AttemptID = &attemptID }, "INV-14", "AttemptStatus"},
		{"invalid job status", func(e *domain.Event) { e.JobStatus = "unknown" }, "INV-14", "JobStatus"},
		{"invalid attempt status", func(e *domain.Event) { e.AttemptID = &attemptID; e.AttemptStatus = "unknown" }, "INV-14", "AttemptStatus"},
		{"acceptance with noninitial job status", func(e *domain.Event) { e.JobStatus = domain.JobFailed }, "INV-14", "JobStatus"},
		{"attempt creation with running status", func(e *domain.Event) {
			e.Kind = domain.EventAttemptCreated
			e.AttemptID = &attemptID
			e.AttemptStatus = domain.AttemptRunning
		}, "INV-14", "AttemptStatus"},
		{"attempt creation with a binding", func(e *domain.Event) {
			e.Kind = domain.EventAttemptCreated
			e.AttemptID = &attemptID
			e.BindingRevision = 1
		}, "INV-14", "BindingRevision"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			event := domain.Event{ID: "event", JobID: "job", Kind: domain.EventJobAccepted, RecordedAt: time.Unix(100, 0)}
			tt.change(&event)
			checkModelValidation(t, event.Validate(), tt.inv, tt.field)
		})
	}
}

func TestBindingEventValidateHistoricalStatuses(t *testing.T) {
	attemptID := domain.AttemptID("attempt")
	for _, kind := range []domain.EventKind{
		domain.EventAttemptBindingReselected,
		domain.EventAttemptDispatchAuthorized,
	} {
		for _, tt := range []struct {
			name    string
			job     domain.JobStatus
			attempt domain.AttemptStatus
			field   string
		}{
			{name: "optional statuses omitted"},
			{name: "only job status", job: domain.JobQueued},
			{name: "only attempt status", attempt: domain.AttemptStarting},
			{name: "queued and starting", job: domain.JobQueued, attempt: domain.AttemptStarting},
			{name: "terminal job status", job: domain.JobFailed, attempt: domain.AttemptStarting, field: "JobStatus"},
			{name: "terminal attempt status", job: domain.JobQueued, attempt: domain.AttemptFailed, field: "AttemptStatus"},
			{name: "wrong nonterminal job status", job: domain.JobRunning, attempt: domain.AttemptStarting, field: "JobStatus"},
			{name: "wrong nonterminal attempt status", job: domain.JobQueued, attempt: domain.AttemptRunning, field: "AttemptStatus"},
		} {
			t.Run(string(kind)+"/"+tt.name, func(t *testing.T) {
				event := domain.Event{
					ID: "event", JobID: "job", AttemptID: &attemptID, RecordedAt: time.Unix(100, 0),
					Kind: kind, BindingRevision: 2, JobStatus: tt.job, AttemptStatus: tt.attempt,
				}
				checkModelValidation(t, event.Validate(), "INV-14", tt.field)
			})
		}
	}
}

func checkModelValidation(t *testing.T, err error, inv, field string) {
	t.Helper()
	if field == "" {
		if err != nil {
			t.Fatalf("Validate() = %v, want nil", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), inv+" "+field+": ") {
		t.Fatalf("Validate() = %v, want an %s error for %s with a reason", err, inv, field)
	}
}

func validationJob(status domain.JobStatus) domain.Job {
	createdAt := time.Unix(100, 0)
	job := domain.Job{
		ID: "job", Status: status, CurrentAttemptID: "attempt",
		Execution:   domain.ExecutionSpec{Module: "module", ModuleVersion: "version", Backend: "backend", Timeout: time.Second},
		RetryPolicy: domain.RetryPolicy{Version: "version", MaxAttempts: 2, Delay: time.Second},
		CreatedAt:   createdAt, UpdatedAt: createdAt,
	}
	if status == domain.JobRetryWait {
		job.RetrySchedule = &domain.RetrySchedule{DecidedAt: createdAt, NotBefore: createdAt.Add(time.Second)}
	}
	if status == domain.JobCancelling || status == domain.JobCancelled {
		job.CancelRequestedAt = &createdAt
	}
	if status.IsTerminal() {
		job.FinalizedAt = &createdAt
	}
	return job
}
