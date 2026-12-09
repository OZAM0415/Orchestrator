package domain

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestJobTransitionPairs(t *testing.T) {
	statuses := []JobStatus{JobQueued, JobRunning, JobRetryWait, JobCancelling, JobSucceeded, JobFailed, JobTimedOut, JobCancelled}
	want := map[[2]JobStatus]bool{
		{JobQueued, JobRunning}:   true,
		{JobQueued, JobSucceeded}: true, {JobRunning, JobSucceeded}: true,
		{JobQueued, JobRetryWait}: true, {JobRunning, JobRetryWait}: true,
		{JobQueued, JobFailed}: true, {JobRunning, JobFailed}: true,
		{JobQueued, JobTimedOut}: true, {JobRunning, JobTimedOut}: true,
		{JobRetryWait, JobQueued}:  true,
		{JobQueued, JobCancelling}: true, {JobRunning, JobCancelling}: true, {JobRetryWait, JobCancelling}: true,
		{JobCancelling, JobCancelled}: true,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			if got := allowsJobTransition(from, to); got != want[[2]JobStatus{from, to}] {
				t.Errorf("allowsJobTransition(%s, %s) = %t, want %t", from, to, got, !got)
			}
		}
	}
}

func initialJobTestInput() InitialJobInput {
	return InitialJobInput{
		JobID: "job-40", AttemptID: "attempt-1", JobAcceptedEventID: "admitted", AttemptCreatedEventID: "created-1",
		Execution:   ExecutionSpec{Module: "module", ModuleVersion: "v1", Backend: "backend", Params: "input", Timeout: time.Minute},
		RetryPolicy: RetryPolicy{Version: "retry-v1", MaxAttempts: 3, Delay: time.Second},
		At:          time.Date(2026, time.December, 8, 3, 0, 0, 0, time.UTC),
	}
}

func TestNewInitialJobRecord(t *testing.T) {
	input := initialJobTestInput()
	record, err := NewInitialJobRecord(input)
	if err != nil {
		t.Fatal(err)
	}
	if err := record.Validate(); err != nil {
		t.Fatalf("initial record is invalid: %v", err)
	}
	job := record.Job()
	if job.ID != input.JobID || job.CurrentAttemptID != input.AttemptID || job.Status != JobQueued || job.Execution != input.Execution || job.RetryPolicy != input.RetryPolicy ||
		!job.CreatedAt.Equal(input.At) || !job.UpdatedAt.Equal(input.At) || job.RetrySchedule != nil || job.CancelRequestedAt != nil || job.FinalizedAt != nil {
		t.Fatalf("unexpected initial Job: %+v", job)
	}
	attempt, ok := record.CurrentAttempt()
	if !ok || len(record.Attempts()) != 1 || attempt.ID != input.AttemptID || attempt.JobID != input.JobID || attempt.Generation != InitialGeneration || attempt.Status != AttemptCreated ||
		!attempt.CreatedAt.Equal(input.At) || !attempt.UpdatedAt.Equal(input.At) || len(attempt.Bindings) != 0 || attempt.Termination != nil {
		t.Fatalf("unexpected initial Attempt: %+v", attempt)
	}
	events := record.Events()
	if len(events) != 2 || events[0].ID != input.JobAcceptedEventID || events[0].Kind != EventJobAccepted ||
		events[1].ID != input.AttemptCreatedEventID || events[1].Kind != EventAttemptCreated || events[1].AttemptID == nil || *events[1].AttemptID != input.AttemptID {
		t.Fatalf("unexpected creation Events: %+v", events)
	}
	for _, event := range events {
		if event.JobID != input.JobID || !event.RecordedAt.Equal(input.At) || event.BindingRevision != 0 {
			t.Errorf("unexpected creation Event fields: %+v", event)
		}
	}

	for _, tt := range []struct {
		name  string
		alter func(*InitialJobInput)
	}{
		{"empty Job ID", func(i *InitialJobInput) { i.JobID = "" }},
		{"empty Attempt ID", func(i *InitialJobInput) { i.AttemptID = "" }},
		{"empty Event ID", func(i *InitialJobInput) { i.JobAcceptedEventID = "" }},
		{"duplicate Event IDs", func(i *InitialJobInput) { i.AttemptCreatedEventID = i.JobAcceptedEventID }},
		{"missing Manager time", func(i *InitialJobInput) { i.At = time.Time{} }},
		{"invalid execution", func(i *InitialJobInput) { i.Execution.Timeout = 0 }},
		{"invalid policy", func(i *InitialJobInput) { i.RetryPolicy.MaxAttempts = 0 }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			bad := input
			tt.alter(&bad)
			candidate, err := NewInitialJobRecord(bad)
			if err == nil || !reflect.DeepEqual(candidate, JobRecord{}) {
				t.Fatalf("invalid initial input produced a usable candidate: %v", err)
			}
		})
	}
}

func TestPlanCancelRequest(t *testing.T) {
	for _, tt := range []struct {
		status        JobStatus
		attemptStatus AttemptStatus
	}{
		{JobQueued, AttemptCreated},
		{JobRunning, AttemptRunning},
		{JobRetryWait, AttemptFailed},
	} {
		t.Run(string(tt.status), func(t *testing.T) {
			base := jobCommandFixture(t, tt.status, tt.attemptStatus)
			at := initialJobTestInput().At.Add(3 * time.Second)
			before := base.Job()
			beforeAttempts, beforeEvents := base.Attempts(), base.Events()
			if _, changed, err := base.PlanCancelRequest(time.Time{}); err == nil || changed {
				t.Fatalf("zero-time cancel got changed=%t, error=%v", changed, err)
			}

			job, changed, err := base.PlanCancelRequest(at)
			if err != nil || !changed || job.Status != JobCancelling || job.CancelRequestedAt == nil || !job.CancelRequestedAt.Equal(at) ||
				!job.UpdatedAt.Equal(at) || job.FinalizedAt != nil || job.RetrySchedule != nil || job.CurrentAttemptID != before.CurrentAttemptID ||
				job.RetryPolicy != before.RetryPolicy || job.Execution != before.Execution {
				t.Fatalf("unexpected cancellation: %+v, changed=%t, error=%v", job, changed, err)
			}
			withCancel := assembleJobChange(t, base, job, nil, Event{
				ID: "cancel-requested", JobID: job.ID, Kind: EventJobCancellationRequested, JobStatus: JobCancelling, RecordedAt: at,
			})
			if !reflect.DeepEqual(beforeAttempts, withCancel.Attempts()) {
				t.Fatal("requesting cancellation changed the existing attempt")
			}
			for _, repeatedAt := range []time.Time{time.Time{}, at.Add(time.Second)} {
				repeated, changed, err := withCancel.PlanCancelRequest(repeatedAt)
				if err != nil || changed || !reflect.DeepEqual(repeated, job) {
					t.Fatalf("repeat cancellation changed candidate: %+v, changed=%t, error=%v", repeated, changed, err)
				}
				*repeated.CancelRequestedAt = time.Time{}
				if !reflect.DeepEqual(withCancel.Job(), job) {
					t.Fatal("repeat cancellation candidate aliases the saved job")
				}
			}
			if !reflect.DeepEqual(base.Job(), before) || !reflect.DeepEqual(base.Attempts(), beforeAttempts) || !reflect.DeepEqual(base.Events(), beforeEvents) {
				t.Fatal("cancel planning mutated the original record")
			}
		})
	}

	for _, tt := range []struct {
		job     JobStatus
		attempt AttemptStatus
	}{
		{JobSucceeded, AttemptSucceeded}, {JobFailed, AttemptFailed}, {JobTimedOut, AttemptTimedOut}, {JobCancelled, AttemptFailed},
	} {
		t.Run("terminal/"+string(tt.job), func(t *testing.T) {
			r := jobCommandFixture(t, tt.job, tt.attempt)
			before := r.Job()
			job, changed, err := r.PlanCancelRequest(time.Time{})
			if err != nil || changed || !reflect.DeepEqual(job, before) {
				t.Fatalf("terminal cancellation changed candidate: %+v, changed=%t, error=%v", job, changed, err)
			}
			*job.FinalizedAt = time.Time{}
			if !reflect.DeepEqual(r.Job(), before) {
				t.Fatal("terminal no-op candidate aliases the saved job")
			}
		})
	}
}

func TestPlanCancelCompletionRequiresPreviouslyRecordedTermination(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	attempt, _ := base.CurrentAttempt()
	at := initialJobTestInput().At.Add(4 * time.Second)
	retry := retryCommandAssessment(base)

	if _, changed, err := base.PlanCancelCompletion(at); err == nil || changed {
		t.Fatalf("completion without intent got changed=%t, error=%v", changed, err)
	}
	pending := jobCommandFixture(t, JobCancelling, AttemptCreated)
	if _, changed, err := pending.PlanCancelCompletion(at); err == nil || changed {
		t.Fatalf("completion without observed termination got changed=%t, error=%v", changed, err)
	}

	job, changed, err := base.PlanCancelRequest(at)
	if err != nil || !changed {
		t.Fatalf("initial cancellation got changed=%t, error=%v", changed, err)
	}
	cancelling := assembleJobChange(t, base, job, nil, Event{
		ID: "cancel-requested", JobID: job.ID, Kind: EventJobCancellationRequested, JobStatus: JobCancelling, RecordedAt: at,
	})
	if _, _, err := cancelling.PlanRetry(attempt.ID, attempt.Generation, "attempt-2", retry, at); err == nil {
		t.Fatal("a prior cancellation did not prevent retry")
	}
	if err := cancelling.CheckStartEligibility(attempt.ID, attempt.Generation); err == nil {
		t.Fatal("a prior cancellation did not prevent a new start")
	}
	if _, changed, err := cancelling.PlanCancelCompletion(time.Time{}); err == nil || changed {
		t.Fatalf("completion with zero time got changed=%t, error=%v", changed, err)
	}
	completeAt := at.Add(time.Second)
	completedJob, changed, err := cancelling.PlanCancelCompletion(completeAt)
	if err != nil || !changed || completedJob.Status != JobCancelled || completedJob.FinalizedAt == nil || !completedJob.FinalizedAt.Equal(completeAt) ||
		completedJob.CancelRequestedAt == nil || !completedJob.CancelRequestedAt.Equal(at) || !completedJob.UpdatedAt.Equal(completeAt) || completedJob.RetrySchedule != nil {
		t.Fatalf("unexpected completion: %+v, changed=%t, error=%v", completedJob, changed, err)
	}
	completed := assembleJobChange(t, cancelling, completedJob, nil, Event{
		ID: "cancel-completed", JobID: job.ID, Kind: EventJobStatusChanged, JobStatus: JobCancelled, RecordedAt: completeAt,
	})
	if got, _ := completed.CurrentAttempt(); !reflect.DeepEqual(got, attempt) {
		t.Fatal("completing cancellation altered the inherited terminal attempt")
	}
	repeated, changed, err := completed.PlanCancelCompletion(time.Time{})
	if err != nil || changed || !reflect.DeepEqual(repeated, completedJob) {
		t.Fatalf("unexpected repeated completion: %+v, changed=%t, error=%v", repeated, changed, err)
	}
	*completedJob.CancelRequestedAt = time.Time{}
	if got := cancelling.Job(); got.CancelRequestedAt == nil || !got.CancelRequestedAt.Equal(at) || got.FinalizedAt != nil {
		t.Fatal("mutating the completion candidate altered the cancelling snapshot")
	}
}

func TestPlanRetryAtScheduleBoundary(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	before := base.Job()
	attempt, _ := base.CurrentAttempt()
	assessment := retryCommandAssessment(base)
	for _, tt := range []struct {
		name  string
		delta time.Duration
	}{
		{"before", -time.Nanosecond},
		{"at", 0},
		{"after", time.Nanosecond},
	} {
		t.Run(tt.name, func(t *testing.T) {
			at := before.RetrySchedule.NotBefore.Add(tt.delta)
			job, next, err := base.PlanRetry(attempt.ID, attempt.Generation, "attempt-2", assessment, at)
			if tt.delta < 0 {
				if err == nil {
					t.Fatal("retry planned before it was due")
				}
				return
			}
			if err != nil || job.Status != JobQueued || job.CurrentAttemptID != next.ID || job.RetrySchedule != nil || job.CancelRequestedAt != nil || job.FinalizedAt != nil ||
				job.RetryPolicy != before.RetryPolicy || job.Execution != before.Execution || !job.CreatedAt.Equal(before.CreatedAt) || !job.UpdatedAt.Equal(at) ||
				next.ID != "attempt-2" || next.JobID != job.ID || next.Generation != attempt.Generation+1 || next.Status != AttemptCreated ||
				!next.CreatedAt.Equal(at) || !next.UpdatedAt.Equal(at) || len(next.Bindings) != 0 || next.Termination != nil {
				t.Fatalf("unexpected retry: job=%+v, attempt=%+v, error=%v", job, next, err)
			}
			nextRecord := assembleJobChange(t, base, job, &next, Event{
				ID: "created-2", JobID: job.ID, Kind: EventAttemptCreated, AttemptID: &next.ID,
				JobStatus: JobQueued, AttemptStatus: AttemptCreated, RecordedAt: at,
			})
			if !reflect.DeepEqual(nextRecord.Attempts()[0], attempt) {
				t.Fatal("retry changed the earlier terminal attempt")
			}
			if err := nextRecord.CheckStartEligibility(next.ID, next.Generation); err != nil {
				t.Fatalf("new current attempt: %v", err)
			}
			cancel, changed, err := nextRecord.PlanCancelRequest(at.Add(time.Second))
			if err != nil || !changed || cancel.CurrentAttemptID != next.ID || cancel.Status != JobCancelling {
				t.Fatalf("retry-before-cancel selected the wrong attempt: %+v, changed=%t, error=%v", cancel, changed, err)
			}
			assembled := assembleJobChange(t, nextRecord, cancel, nil, Event{
				ID: "cancel-after-retry", JobID: job.ID, Kind: EventJobCancellationRequested, JobStatus: JobCancelling, RecordedAt: at.Add(time.Second),
			})
			if got, _ := assembled.CurrentAttempt(); !reflect.DeepEqual(got, next) {
				t.Fatal("cancellation after retry replaced the new attempt")
			}
			next.ID = "modified-attempt"
			if !reflect.DeepEqual(nextRecord.Attempts()[1], assembled.Attempts()[1]) {
				t.Fatal("mutating the retry candidate altered an assembled record")
			}
		})
	}
	if !reflect.DeepEqual(base.Job(), before) || !reflect.DeepEqual(base.Attempts(), []Attempt{attempt}) {
		t.Fatal("retry planning mutated the original record")
	}
}

func TestPlanRetryRejectsInvalidGuardsWithoutMutation(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	current, _ := base.CurrentAttempt()
	saved := base.Job()
	savedEvents := base.Events()
	if int64(current.Generation) >= saved.RetryPolicy.MaxAttempts {
		t.Fatal("test requires a failed attempt with a remaining retry budget")
	}
	if job, attempt, err := base.PlanRetry(current.ID, current.Generation, "attempt-2", retryCommandAssessment(base), saved.RetrySchedule.NotBefore); err != nil ||
		job.Status != JobQueued || attempt.Status != AttemptCreated || attempt.Generation != current.Generation+1 {
		t.Fatalf("valid assessment did not create a new attempt: job=%+v, attempt=%+v, error=%v", job, attempt, err)
	}
	for _, tt := range []struct {
		name               string
		invariant, path    string
		expectedID         AttemptID
		expectedGeneration Generation
		newID              AttemptID
		modify             func(*RetryAssessment)
		zeroTime           bool
	}{
		{name: "wrong expected ID", invariant: "INV-03", path: "CurrentAttempt", expectedID: "unknown"},
		{name: "wrong expected generation", invariant: "INV-03", path: "CurrentAttempt", expectedGeneration: current.Generation + 1},
		{name: "duplicate new ID", invariant: "INV-01", path: "NewAttemptID", newID: current.ID},
		{name: "missing time", invariant: "INV-13", path: "At", zeroTime: true},
		{name: "policy denied", invariant: "INV-07", path: "RetryAssessment.Decision", modify: func(a *RetryAssessment) { a.Decision = RetryDenied }},
		{name: "unassessed", invariant: "INV-07", path: "RetryAssessment.Decision", modify: func(a *RetryAssessment) { a.Decision = RetryUnassessed }},
		{name: "policy version differs", invariant: "INV-05", path: "RetryAssessment.PolicyVersion", modify: func(a *RetryAssessment) { a.PolicyVersion = "other" }},
		{name: "assessment belongs to another job", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.JobID = "other" }},
		{name: "assessment belongs to another attempt", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.AttemptID = "other" }},
		{name: "assessment belongs to another generation", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.Generation++ }},
		{name: "assessment belongs to another status", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.Status = AttemptTimedOut }},
		{name: "assessment has a different reason kind", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.Reason.Kind = TerminationExecutionTimedOut }},
		{name: "assessment has a different reason code", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) { a.Reason.Code = "other" }},
		{name: "assessment has different reason details", invariant: "INV-07", path: "RetryAssessment", modify: func(a *RetryAssessment) {
			different := Payload("other")
			a.Reason.Details = &different
		}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			id, generation, newID, at := current.ID, current.Generation, AttemptID("attempt-2"), saved.RetrySchedule.NotBefore
			if tt.expectedID != "" {
				id = tt.expectedID
			}
			if tt.expectedGeneration != 0 {
				generation = tt.expectedGeneration
			}
			if tt.newID != "" {
				newID = tt.newID
			}
			if tt.zeroTime {
				at = time.Time{}
			}
			assessment := retryCommandAssessment(base)
			if tt.modify != nil {
				tt.modify(&assessment)
			}
			job, attempt, err := base.PlanRetry(id, generation, newID, assessment, at)
			if err == nil || !strings.Contains(err.Error(), tt.invariant+" "+tt.path+": ") {
				t.Fatalf("PlanRetry() error = %v, want %s for %s", err, tt.invariant, tt.path)
			}
			if !reflect.DeepEqual(job, Job{}) || !reflect.DeepEqual(attempt, Attempt{}) {
				t.Fatalf("invalid retry inputs produced candidates: job=%+v, attempt=%+v", job, attempt)
			}
			if !reflect.DeepEqual(base.Job(), saved) || !reflect.DeepEqual(base.Attempts(), []Attempt{current}) || !reflect.DeepEqual(base.Events(), savedEvents) {
				t.Fatal("failed retry planning mutated the original record")
			}
		})
	}

	if _, _, err := base.PlanRetry(current.ID, current.Generation, "", retryCommandAssessment(base), saved.RetrySchedule.NotBefore); err == nil {
		t.Fatal("retry accepted an empty new attempt ID")
	}
	failed := jobCommandFixture(t, JobFailed, AttemptFailed)
	failedJob := failed.Job()
	failedJob.RetryPolicy.MaxAttempts = 1
	failed = assembleJobChange(t, failed, failedJob, nil)
	if _, _, err := failed.PlanRetry(current.ID, current.Generation, "attempt-2", retryCommandAssessment(failed), saved.RetrySchedule.NotBefore); err == nil {
		t.Fatal("retry accepted an exhausted terminal job")
	}
	lost := jobCommandFixture(t, JobRetryWait, AttemptLost)
	lostAttempt, _ := lost.CurrentAttempt()
	if _, _, err := lost.PlanRetry(lostAttempt.ID, lostAttempt.Generation, "attempt-2", RetryAssessment{}, lost.Job().RetrySchedule.NotBefore); err != nil {
		t.Fatalf("fixed LOST retry policy should not require a separate assessment: %v", err)
	}
}

func TestPlanRetryRejectsAnEarlierAttemptID(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	job := base.Job()
	previous, _ := base.CurrentAttempt()
	at := job.RetrySchedule.NotBefore
	current := previous.clone()
	current.ID, current.Generation = "attempt-2", 2
	current.CreatedAt, current.UpdatedAt = at, at
	current.Bindings[0].IntentRecordedAt = at
	current.Bindings[0].DispatchAuthorizedAt = &at
	current.Termination.DecidedAt = at
	current.Termination.Evidence.Facts[0].ConfirmedAt = at
	job.CurrentAttemptID = current.ID
	job.UpdatedAt = at
	job.RetrySchedule = &RetrySchedule{DecidedAt: at, NotBefore: at.Add(job.RetryPolicy.Delay)}
	r := assembleJobChange(t, base, job, &current, Event{
		ID: "created-2", JobID: job.ID, Kind: EventAttemptCreated, AttemptID: &current.ID, RecordedAt: at,
	})
	assessment := retryCommandAssessment(r)
	if _, _, err := r.PlanRetry(current.ID, current.Generation, previous.ID, assessment, job.RetrySchedule.NotBefore); err == nil {
		t.Fatal("retry reused a previous attempt ID")
	}
	if _, _, err := r.PlanRetry(current.ID, current.Generation, "attempt-3", assessment, job.RetrySchedule.NotBefore); err != nil {
		t.Fatalf("valid fixture could not plan a retry with a fresh ID: %v", err)
	}
}

func TestNextRetryGenerationAtInt64Boundary(t *testing.T) {
	if got, err := nextRetryGeneration(Generation(math.MaxInt64-1), math.MaxInt64); err != nil || got != Generation(math.MaxInt64) {
		t.Fatalf("next generation at boundary = %d, %v", got, err)
	}
	if _, err := nextRetryGeneration(Generation(math.MaxInt64), math.MaxInt64); err == nil {
		t.Fatal("generation advanced beyond the int64 limit")
	}
}

func TestCheckStartEligibilityUsesCurrentQueuedAttempt(t *testing.T) {
	for _, tt := range []struct {
		status        JobStatus
		attemptStatus AttemptStatus
		want          bool
	}{
		{JobQueued, AttemptCreated, true},
		{JobQueued, AttemptStarting, true},
		{JobRunning, AttemptRunning, false},
		{JobRetryWait, AttemptFailed, false},
		{JobCancelling, AttemptStarting, false},
		{JobSucceeded, AttemptSucceeded, false},
	} {
		t.Run(string(tt.status)+"/"+string(tt.attemptStatus), func(t *testing.T) {
			r := jobCommandFixture(t, tt.status, tt.attemptStatus)
			current, _ := r.CurrentAttempt()
			if err := r.CheckStartEligibility(current.ID, current.Generation); (err == nil) != tt.want {
				t.Fatalf("CheckStartEligibility = %v, want eligible=%t", err, tt.want)
			}
			if err := r.CheckStartEligibility("other", current.Generation); err == nil {
				t.Error("wrong attempt ID was eligible")
			}
			if err := r.CheckStartEligibility(current.ID, current.Generation+1); err == nil {
				t.Error("wrong generation was eligible")
			}
			if got, _ := r.CurrentAttempt(); !reflect.DeepEqual(got, current) {
				t.Fatal("eligibility check changed the current attempt")
			}
		})
	}
}

func jobCommandFixture(t *testing.T, jobStatus JobStatus, attemptStatus AttemptStatus) JobRecord {
	t.Helper()
	input := initialJobTestInput()
	r, err := NewInitialJobRecord(input)
	if err != nil {
		t.Fatal(err)
	}
	job := r.Job()
	attempt, _ := r.CurrentAttempt()
	job.Status, attempt.Status = jobStatus, attemptStatus
	at := input.At.Add(time.Second)
	if jobStatus == JobCancelling || jobStatus == JobCancelled {
		job.CancelRequestedAt = &at
	}
	if jobStatus.IsTerminal() {
		job.FinalizedAt = &at
	}
	if attemptStatus != AttemptCreated {
		attempt.Bindings = []AttemptBinding{{Revision: 1, AgentInstanceID: "agent-1", IntentRecordedAt: input.At}}
	}
	if attemptStatus == AttemptRunning || attemptStatus.IsTerminal() {
		attempt.Bindings[0].DispatchAuthorizedAt = &at
	}
	if attemptStatus == AttemptRunning {
		attempt.Bindings[0].Admission = &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at}
	}
	if attemptStatus.IsTerminal() {
		terminal := &AttemptTermination{
			DecidedAt: at,
			Evidence: &TerminationEvidence{Basis: TerminationBasisTerminalObservation, BindingRevision: 1,
				Facts: []TerminationFact{{Kind: TerminationFactTerminalObserved, Source: TerminationSource{Kind: TerminationSourceAgent}, ConfirmedAt: at}}},
		}
		switch attemptStatus {
		case AttemptSucceeded:
			result := Payload("result")
			terminal.Result = &result
		case AttemptFailed:
			details := Payload("detail")
			terminal.Reason = &TerminationReason{Kind: TerminationExecutionFailed, Code: "failed", Details: &details}
		case AttemptTimedOut:
			terminal.Reason = &TerminationReason{Kind: TerminationExecutionTimedOut}
		case AttemptLost:
			terminal.Reason = &TerminationReason{Kind: TerminationExecutionLost}
			terminal.Evidence.Basis = TerminationBasisLostWithUncertainDispatch
			operator := TerminationSource{Kind: TerminationSourceOperator, ID: "operator-1"}
			terminal.Evidence.Facts = []TerminationFact{
				{Kind: TerminationFactAgentRetired, Source: operator, ConfirmedAt: at},
				{Kind: TerminationFactExecutionRecordUnrecoverable, Source: operator, ConfirmedAt: at},
				{Kind: TerminationFactNewAdmissionBlocked, Source: operator, ConfirmedAt: at},
			}
		}
		attempt.Termination = terminal
	}
	if jobStatus == JobRetryWait {
		job.RetrySchedule = &RetrySchedule{DecidedAt: at, NotBefore: at.Add(job.RetryPolicy.Delay)}
	}
	r = NewJobRecord(job, []Attempt{attempt}, r.Events())
	if err := r.Validate(); err != nil {
		t.Fatalf("invalid command test fixture: %v", err)
	}
	return r
}

func retryCommandAssessment(r JobRecord) RetryAssessment {
	job := r.Job()
	attempt, _ := r.CurrentAttempt()
	return RetryAssessment{Decision: RetryAllowed, PolicyVersion: job.RetryPolicy.Version, JobID: job.ID,
		AttemptID: attempt.ID, Generation: attempt.Generation, Status: attempt.Status, Reason: *attempt.Termination.Reason}
}

func assembleJobChange(t *testing.T, base JobRecord, job Job, newAttempt *Attempt, events ...Event) JobRecord {
	t.Helper()
	attempts := base.Attempts()
	if newAttempt != nil {
		attempts = append(attempts, *newAttempt)
	}
	r := NewJobRecord(job, attempts, append(base.Events(), events...))
	if err := r.Validate(); err != nil {
		t.Fatalf("assembled JobRecord is invalid: %v", err)
	}
	return r
}
