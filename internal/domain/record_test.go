package domain_test

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestJobRecordPreservesOrderAndUsesExplicitCurrentAttempt(t *testing.T) {
	attempts := []domain.Attempt{
		{ID: "attempt-newer", Generation: 2},
		{ID: "attempt-older", Generation: 1},
	}
	events := []domain.Event{
		{ID: "event-z", Kind: domain.EventJobAccepted, RecordedAt: time.Unix(20, 0)},
		{
			ID: "event-a", AttemptID: snapshotPointer(domain.AttemptID("attempt-newer")),
			Kind: domain.EventAttemptCreated, RecordedAt: time.Unix(10, 0),
		},
		{
			ID: "event-y", AttemptID: snapshotPointer(domain.AttemptID("attempt-newer")), BindingRevision: 2,
			Kind: domain.EventAttemptBindingReselected, RecordedAt: time.Unix(10, 0),
		},
		{
			ID: "event-b", AttemptID: snapshotPointer(domain.AttemptID("attempt-newer")), BindingRevision: 2,
			Kind: domain.EventAttemptDispatchAuthorized, RecordedAt: time.Unix(5, 0),
		},
		{
			ID: "event-x", AttemptID: snapshotPointer(domain.AttemptID("attempt-newer")), BindingRevision: 2,
			Kind: domain.EventAttemptStatusChanged, RecordedAt: time.Unix(5, 0),
		},
	}
	wantAttempts, wantEvents := slices.Clone(attempts), slices.Clone(events)
	for _, tt := range []struct {
		name string
		id   domain.AttemptID
		ok   bool
	}{
		{name: "referenced attempt is not the last element", id: "attempt-newer", ok: true},
		{name: "unmatched current reference", id: "attempt-missing"},
		{name: "empty current reference"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := domain.NewJobRecord(domain.Job{CurrentAttemptID: tt.id}, attempts, events)
			if got := record.Attempts(); !reflect.DeepEqual(got, wantAttempts) {
				t.Errorf("attempts = %+v, want %+v in supplied order", got, wantAttempts)
			}
			if got := record.Events(); !reflect.DeepEqual(got, wantEvents) {
				t.Errorf("events = %+v, want %+v in supplied order", got, wantEvents)
			}
			current, ok := record.CurrentAttempt()
			if ok != tt.ok || (ok && current.ID != tt.id) {
				t.Fatalf("current attempt = (%q, %t), want reference %q with found = %t", current.ID, ok, tt.id, tt.ok)
			}
		})
	}
}

func TestJobRecordOwnsItsSnapshots(t *testing.T) {
	t.Run("constructor inputs", func(t *testing.T) {
		job, attempts, events := snapshotFixture()
		record := domain.NewJobRecord(job, attempts, events)
		changeSnapshot(&job, attempts, events)
		checkSnapshot(t, record)
	})
	t.Run("accessor outputs", func(t *testing.T) {
		job, attempts, events := snapshotFixture()
		record := domain.NewJobRecord(job, attempts, events)
		jobView := record.Job()
		changeSnapshot(&jobView, record.Attempts(), record.Events())
		checkSnapshot(t, record)
	})
	t.Run("current attempt output", func(t *testing.T) {
		job, attempts, events := snapshotFixture()
		record := domain.NewJobRecord(job, attempts, events)
		attempt, ok := record.CurrentAttempt()
		if !ok || attempt.ID != job.CurrentAttemptID {
			t.Fatalf("current attempt = (%q, %t), want %q", attempt.ID, ok, job.CurrentAttemptID)
		}
		changeCurrentAttempt(&attempt)
		checkSnapshot(t, record)
	})
}

func TestJobRecordPreservesNilAndEmptySlices(t *testing.T) {
	for _, tt := range []struct {
		name     string
		attempts []domain.Attempt
		events   []domain.Event
		bindings []domain.AttemptBinding
	}{
		{name: "nil"},
		{
			name:     "present but empty",
			attempts: []domain.Attempt{},
			events:   []domain.Event{},
			bindings: []domain.AttemptBinding{},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := domain.NewJobRecord(domain.Job{}, tt.attempts, tt.events)
			if !reflect.DeepEqual(record.Attempts(), tt.attempts) || !reflect.DeepEqual(record.Events(), tt.events) {
				t.Fatal("snapshot changed the presence of an empty attempt or event history")
			}

			record = domain.NewJobRecord(domain.Job{CurrentAttemptID: "attempt"}, []domain.Attempt{{
				ID: "attempt", Bindings: tt.bindings,
			}}, nil)
			if got := record.Attempts(); len(got) != 1 || !reflect.DeepEqual(got[0].Bindings, tt.bindings) {
				t.Fatalf("attempts = %+v, want one attempt with binding history %#v", got, tt.bindings)
			}
			if got, ok := record.CurrentAttempt(); !ok || !reflect.DeepEqual(got.Bindings, tt.bindings) {
				t.Fatalf("current attempt = (%+v, %t), want binding history %#v", got, ok, tt.bindings)
			}
		})
	}
}

func TestZeroJobRecord(t *testing.T) {
	var record domain.JobRecord
	if !reflect.DeepEqual(record.Job(), domain.Job{}) || len(record.Attempts()) != 0 || len(record.Events()) != 0 {
		t.Fatal("zero record returned non-empty model data")
	}
	if current, ok := record.CurrentAttempt(); ok {
		t.Fatalf("zero record has a current attempt: %+v", current)
	}
}

// This deliberately incomplete state exercises data ownership and field preservation.
func snapshotFixture() (domain.Job, []domain.Attempt, []domain.Event) {
	now := time.Unix(100, 0)
	job := domain.Job{
		ID: "job", Status: domain.JobSucceeded,
		Execution:         domain.ExecutionSpec{Params: domain.Payload("input")},
		CurrentAttemptID:  "attempt-current",
		RetrySchedule:     &domain.RetrySchedule{DecidedAt: now, NotBefore: now.Add(time.Second)},
		CancelRequestedAt: snapshotPointer(now),
		FinalizedAt:       snapshotPointer(now),
	}
	attempts := []domain.Attempt{
		{
			ID: "attempt-previous", JobID: "job", Generation: 1, Status: domain.AttemptFailed,
			Termination: &domain.AttemptTermination{
				Reason: &domain.TerminationReason{
					Kind:    domain.TerminationExecutionFailed,
					Code:    "EXECUTOR_FAILURE",
					Details: snapshotPointer(domain.Payload("failure detail")),
				},
			},
		},
		{
			ID: "attempt-current", JobID: "job", Generation: 2, Status: domain.AttemptSucceeded,
			Bindings: []domain.AttemptBinding{{
				Revision: 1, AgentInstanceID: "agent",
				DispatchAuthorizedAt: snapshotPointer(now),
				Transmission: &domain.TransmissionEvidence{
					Kind: domain.TransmissionDelivered, ObservedAt: now, SentAt: snapshotPointer(now),
				},
				Admission: &domain.AdmissionEvidence{
					Kind: domain.AdmissionAccepted, ObservedAt: now, AcceptedAt: snapshotPointer(now),
				},
				RunRef: snapshotPointer(domain.RunRef("run")),
			}},
			Termination: &domain.AttemptTermination{
				DecidedAt: now, ObservedAt: snapshotPointer(now), AgentEndedAt: snapshotPointer(now),
				Result: snapshotPointer(domain.Payload("output")),
			},
		},
	}
	events := []domain.Event{{
		ID: "event", JobID: "job", AttemptID: snapshotPointer(domain.AttemptID("attempt-current")),
		Kind: domain.EventAttemptStatusChanged, AttemptStatus: domain.AttemptSucceeded, RecordedAt: now,
	}}
	return job, attempts, events
}

func changeSnapshot(job *domain.Job, attempts []domain.Attempt, events []domain.Event) {
	job.ID = "changed"
	job.RetrySchedule.NotBefore = time.Time{}
	*job.CancelRequestedAt = time.Time{}
	*job.FinalizedAt = time.Time{}
	attempts[0].ID = "changed"
	attempts[0].Termination.Reason.Code = "changed"
	*attempts[0].Termination.Reason.Details = "changed"
	changeCurrentAttempt(&attempts[1])
	events[0].ID = "changed"
	*events[0].AttemptID = "changed"
}

func changeCurrentAttempt(attempt *domain.Attempt) {
	attempt.ID = "changed"
	binding := &attempt.Bindings[0]
	binding.AgentInstanceID = "changed"
	*binding.DispatchAuthorizedAt = time.Time{}
	binding.Transmission.Kind = domain.TransmissionAttempted
	*binding.Transmission.SentAt = time.Time{}
	binding.Admission.Kind = domain.AdmissionExecutionObserved
	*binding.Admission.AcceptedAt = time.Time{}
	*binding.RunRef = "changed"
	attempt.Termination.DecidedAt = time.Time{}
	*attempt.Termination.ObservedAt = time.Time{}
	*attempt.Termination.AgentEndedAt = time.Time{}
	*attempt.Termination.Result = "changed"
}

func checkSnapshot(t *testing.T, record domain.JobRecord) {
	t.Helper()
	job, attempts, events := snapshotFixture()
	if !reflect.DeepEqual(record.Job(), job) {
		t.Error("mutating an external snapshot changed the stored job")
	}
	if !reflect.DeepEqual(record.Attempts(), attempts) {
		t.Error("mutating an external snapshot changed the stored attempts")
	}
	if !reflect.DeepEqual(record.Events(), events) {
		t.Error("mutating an external snapshot changed the stored events")
	}
}
