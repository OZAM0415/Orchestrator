package domain

import (
	"reflect"
	"testing"
	"time"
)

func TestRecordChangeExecutionLifecycle(t *testing.T) {
	for _, test := range []struct {
		name        string
		reportStart bool
	}{
		{"admission before completion", true},
		{"first observation is terminal", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := initialJobTestInput()
			initial, err := NewInitialJobRecord(input)
			requireRecordChange(t, recordChangeSource{}, initial, err, input.At,
				Event{ID: input.JobAcceptedEventID, Kind: EventJobAccepted, JobStatus: JobQueued},
				Event{ID: input.AttemptCreatedEventID, Kind: EventAttemptCreated, JobStatus: JobQueued, AttemptStatus: AttemptCreated, AttemptID: &input.AttemptID})
			started := startRecordChangeAttempt(t, initial, input.At, "intent", "authorize")
			ref := attemptCommandBindingRef(recordChangeCurrent(t, started))
			replay := RedispatchAssessment{Target: ref, Execution: input.Execution, SafeToReplay: true}
			if err := started.CheckAttemptRedispatch(ref, replay); err != nil {
				t.Fatal(err)
			}

			before := started
			at := input.At.Add(time.Minute)
			if test.reportStart {
				report := AttemptObservation{Target: ref, Admission: &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at}}
				source := captureRecordChangeSource(before)
				next, effect, err := before.WithAttemptObservation(report, RetryAssessment{}, at, "attempt-running", "job-running")
				requireRecordChange(t, source, next, err, at,
					Event{ID: "attempt-running", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptRunning, BindingRevision: ref.BindingRevision},
					Event{ID: "job-running", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: JobRunning})
				if effect != ObservationJobAndAttempt || next.Job().Status != JobRunning {
					t.Fatalf("admission effect = %v, job = %s", effect, next.Job().Status)
				}
				nextSource := captureRecordChangeSource(next)
				repeated, effect, err := next.WithAttemptObservation(report, RetryAssessment{}, time.Time{}, "", input.JobAcceptedEventID)
				requireRecordUnchanged(t, nextSource, repeated, err)
				if effect != ObservationUnchanged {
					t.Fatalf("repeated admission effect = %v", effect)
				}
				before = next
			}

			at = at.Add(time.Minute)
			report := recordChangeSuccess(ref, at)
			source := captureRecordChangeSource(before)
			complete, effect, err := before.WithAttemptObservation(report, RetryAssessment{}, at, "attempt-succeeded", "job-succeeded")
			requireRecordChange(t, source, complete, err, at,
				Event{ID: "attempt-succeeded", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptSucceeded, BindingRevision: ref.BindingRevision},
				Event{ID: "job-succeeded", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: JobSucceeded})
			got := recordChangeCurrent(t, complete)
			if effect != ObservationJobAndAttempt || complete.Job().Status != JobSucceeded || got.Status != AttemptSucceeded ||
				got.Termination == nil || got.Termination.Result == nil || *got.Termination.Result != "result" ||
				(got.Bindings[0].Admission != nil) != test.reportStart {
				t.Fatalf("completion = %+v, attempt = %+v, effect = %v", complete.Job(), got, effect)
			}
			completeSource := captureRecordChangeSource(complete)
			replayed, effect, err := complete.WithAttemptObservation(report, RetryAssessment{}, time.Time{}, "", "attempt-succeeded")
			requireRecordUnchanged(t, completeSource, replayed, err)
			if effect != ObservationUnchanged {
				t.Fatalf("repeated termination effect = %v", effect)
			}
			late := AttemptObservation{Target: ref, Admission: &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at}}
			replayed, effect, err = complete.WithAttemptObservation(late, RetryAssessment{}, time.Time{}, "")
			requireRecordUnchanged(t, completeSource, replayed, err)
			if effect != ObservationUnchanged {
				t.Fatalf("late admission effect = %v", effect)
			}
			*report.Terminal.Result = "conflict"
			bad, effect, err := complete.WithAttemptObservation(report, RetryAssessment{}, at, "bad")
			requireRecordChangeRejected(t, completeSource, bad, err)
			if effect != ObservationUnchanged {
				t.Fatalf("conflicting terminal effect = %v", effect)
			}
			cancelled, changed, err := complete.WithCancelRequest(time.Time{}, "")
			requireRecordUnchanged(t, completeSource, cancelled, err)
			if changed {
				t.Fatal("a cancel request changed an already completed job")
			}
		})
	}
}

func TestRecordChangeObservationCanChangeEvidenceWithoutEvents(t *testing.T) {
	base := jobCommandFixture(t, JobRunning, AttemptRunning)
	current := recordChangeCurrent(t, base)
	ref := attemptCommandBindingRef(current)
	at := current.UpdatedAt.Add(time.Second)
	report := AttemptObservation{
		Target:       ref,
		Transmission: &TransmissionObservation{Evidence: TransmissionEvidence{Kind: TransmissionDelivered, ObservedAt: at, SentAt: clonePtr(&at)}},
		Admission:    &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at, AcceptedAt: clonePtr(&at)},
		RunRef:       &RunRefObservation{Value: "backend-run"},
	}
	source := captureRecordChangeSource(base)
	next, effect, err := base.WithAttemptObservation(report, RetryAssessment{}, at, "", base.events[0].ID, base.events[0].ID)
	requireRecordChange(t, source, next, err, at)
	attempt := recordChangeCurrent(t, next)
	binding := attempt.Bindings[0]
	if effect != ObservationAttemptOnly || !reflect.DeepEqual(next.Job(), source.snapshot.Job()) ||
		!attempt.UpdatedAt.Equal(at) || !reflect.DeepEqual(binding.Transmission, &report.Transmission.Evidence) ||
		binding.Admission.AcceptedAt == nil || !binding.Admission.AcceptedAt.Equal(at) || binding.RunRef == nil || *binding.RunRef != "backend-run" {
		t.Fatalf("evidence change = %+v, effect = %v", attempt, effect)
	}
	nextSource := captureRecordChangeSource(next)
	repeated, effect, err := next.WithAttemptObservation(report, RetryAssessment{}, time.Time{}, "", "admitted", "admitted")
	requireRecordUnchanged(t, nextSource, repeated, err)
	if effect != ObservationUnchanged {
		t.Fatalf("repeated evidence effect = %v", effect)
	}

	*report.Transmission.Evidence.SentAt = time.Time{}
	*report.Admission.AcceptedAt = time.Time{}
	report.RunRef.Value = "mutated"
	if got := recordChangeCurrent(t, next); !reflect.DeepEqual(got, attempt) {
		t.Fatal("candidate aliases mutable input references")
	}
	*repeated.attempts[0].Bindings[0].Admission.AcceptedAt = time.Time{}
	*repeated.attempts[0].Bindings[0].Transmission.SentAt = time.Time{}
	*repeated.attempts[0].Bindings[0].RunRef = "mutated"
	*repeated.events[1].AttemptID = "mutated"
	if got := recordChangeCurrent(t, next); !reflect.DeepEqual(got, attempt) || *next.events[1].AttemptID != current.ID {
		t.Fatal("unchanged result aliases nested data in its source")
	}
	source.requireUnchanged(t)
}

func TestRecordChangeReselectionHistory(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptCreated)
	current := recordChangeCurrent(t, base)
	at := current.UpdatedAt.Add(time.Second)
	ref := AttemptRef{JobID: current.JobID, AttemptID: current.ID, Generation: current.Generation}
	baseSource := captureRecordChangeSource(base)
	first, err := base.WithAttemptIntent(ref, "agent-a", at, "intent")
	requireRecordChange(t, baseSource, first, err, at,
		Event{ID: "intent", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptStarting, BindingRevision: 1})
	firstRef := attemptCommandBindingRef(recordChangeCurrent(t, first))
	proofA := nonDispatchProof(firstRef, TerminationSource{Kind: TerminationSourceManager}, at)
	firstSource := captureRecordChangeSource(first)
	second, err := first.WithAttemptReselection(firstRef, "agent-b", proofA, at, "reselect-b")
	requireRecordChange(t, firstSource, second, err, at,
		Event{ID: "reselect-b", Kind: EventAttemptBindingReselected, AttemptID: &ref.AttemptID, JobStatus: JobQueued, AttemptStatus: AttemptStarting, BindingRevision: 2})
	secondRef := attemptCommandBindingRef(recordChangeCurrent(t, second))
	secondSource := captureRecordChangeSource(second)
	bad, err := second.WithAttemptReselection(secondRef, "agent-a", proofA, at, "reselect-a")
	requireRecordChangeRejected(t, secondSource, bad, err)
	proofB := nonDispatchProof(secondRef, TerminationSource{Kind: TerminationSourceManager}, at)
	third, err := second.WithAttemptReselection(secondRef, "agent-a", proofB, at, "reselect-a")
	requireRecordChange(t, secondSource, third, err, at,
		Event{ID: "reselect-a", Kind: EventAttemptBindingReselected, AttemptID: &ref.AttemptID, JobStatus: JobQueued, AttemptStatus: AttemptStarting, BindingRevision: 3})
	latest := recordChangeCurrent(t, third)
	thirdRef := attemptCommandBindingRef(latest)
	if latest.ID != ref.AttemptID || latest.Generation != ref.Generation ||
		!reflect.DeepEqual(latest.Bindings[:2], recordChangeCurrent(t, second).Bindings) ||
		thirdRef.AgentInstanceID != firstRef.AgentInstanceID || thirdRef.BindingRevision != 3 {
		t.Fatalf("reselection history = %+v", latest.Bindings)
	}
	thirdSource := captureRecordChangeSource(third)
	bad, err = third.WithAttemptReselection(thirdRef, "agent-b", proofA, at, "repeat-old-proof")
	requireRecordChangeRejected(t, thirdSource, bad, err)
	bad, changed, err := third.WithAttemptDispatchAuthorization(firstRef, at, "stale-binding")
	requireRecordChangeRejected(t, thirdSource, bad, err)
	if changed {
		t.Fatal("stale approval was marked changed")
	}
	staleReport := AttemptObservation{Target: firstRef, Admission: &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at}}
	repeated, effect, err := third.WithAttemptObservation(staleReport, RetryAssessment{}, time.Time{}, "", "intent")
	requireRecordUnchanged(t, thirdSource, repeated, err)
	if effect != ObservationUnchanged {
		t.Fatalf("previous-binding observation effect = %v", effect)
	}
}

func TestRecordChangeRetryAndRecovery(t *testing.T) {
	for _, test := range []struct {
		name   string
		status AttemptStatus
		budget int64
	}{
		{"execution failure retries", AttemptFailed, 2},
		{"uncertain delivery lost then retries", AttemptLost, 2},
		{"lost with exhausted budget", AttemptLost, 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			input := initialJobTestInput()
			input.RetryPolicy.MaxAttempts = test.budget
			initial, err := NewInitialJobRecord(input)
			if err != nil {
				t.Fatal(err)
			}
			started := startRecordChangeAttempt(t, initial, input.At, "intent-1", "authorize-1")
			startedSource := captureRecordChangeSource(started)
			ref := attemptCommandBindingRef(recordChangeCurrent(t, started))
			at := input.At.Add(time.Minute)
			report := AttemptObservation{Target: ref}
			var retry RetryAssessment
			switch test.status {
			case AttemptFailed:
				report.Terminal = terminalExecutionReport(at, TerminationExecutionFailed)
				retry = RetryAssessment{Decision: RetryAllowed, PolicyVersion: input.RetryPolicy.Version, JobID: ref.JobID, AttemptID: ref.AttemptID,
					Generation: ref.Generation, Status: AttemptFailed, Reason: *report.Terminal.Reason}
			case AttemptLost:
				report.Recovery = terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable)
				incomplete := report
				incomplete.Recovery = terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked)
				same, effect, err := started.WithAttemptObservation(incomplete, RetryAssessment{}, time.Time{}, "")
				requireRecordUnchanged(t, startedSource, same, err)
				if effect != ObservationUnchanged {
					t.Fatalf("unresolved recovery effect = %v", effect)
				}
			}

			wantJob := JobRetryWait
			if test.budget == 1 {
				wantJob = JobFailed
			}
			retired, effect, err := started.WithAttemptObservation(report, retry, at, "attempt-outcome", "job-outcome")
			requireRecordChange(t, startedSource, retired, err, at,
				Event{ID: "attempt-outcome", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: test.status, BindingRevision: 1},
				Event{ID: "job-outcome", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: wantJob})
			finished := recordChangeCurrent(t, retired)
			if effect != ObservationJobAndAttempt || retired.Job().Status != wantJob || finished.Status != test.status ||
				(test.status == AttemptLost && finished.Termination.Evidence.Basis != TerminationBasisLostWithUncertainDispatch) {
				t.Fatalf("outcome = %s, attempt = %+v, effect = %v", retired.Job().Status, finished, effect)
			}
			retiredSource := captureRecordChangeSource(retired)
			if wantJob != JobRetryWait {
				bad, err := retired.WithRetry(ref.AttemptID, ref.Generation, "attempt-2", retry, at.Add(time.Minute), "created", "queued")
				requireRecordChangeRejected(t, retiredSource, bad, err)
				return
			}
			schedule := retired.Job().RetrySchedule
			if schedule == nil || !schedule.DecidedAt.Equal(at) || !schedule.NotBefore.Equal(at.Add(input.RetryPolicy.Delay)) {
				t.Fatalf("retry schedule = %+v", schedule)
			}
			repeated, effect, err := retired.WithAttemptObservation(report, retry, time.Time{}, "")
			requireRecordUnchanged(t, retiredSource, repeated, err)
			if effect != ObservationUnchanged {
				t.Fatalf("repeated terminal retry effect = %v", effect)
			}
			nextAttemptID := AttemptID("attempt-2")
			bad, err := retired.WithRetry(ref.AttemptID, ref.Generation, nextAttemptID, retry, schedule.NotBefore.Add(-time.Nanosecond), "created", "queued")
			requireRecordChangeRejected(t, retiredSource, bad, err)
			bad, err = retired.WithRetry(ref.AttemptID, ref.Generation, nextAttemptID, retry, schedule.NotBefore, "only-one-id")
			requireRecordChangeRejected(t, retiredSource, bad, err)
			next, err := retired.WithRetry(ref.AttemptID, ref.Generation, nextAttemptID, retry, schedule.NotBefore, "created", "queued", "")
			requireRecordChange(t, retiredSource, next, err, schedule.NotBefore,
				Event{ID: "created", Kind: EventAttemptCreated, AttemptID: &nextAttemptID, JobStatus: JobQueued, AttemptStatus: AttemptCreated},
				Event{ID: "queued", Kind: EventJobStatusChanged, AttemptID: &nextAttemptID, JobStatus: JobQueued})
			created := recordChangeCurrent(t, next)
			if next.Job().RetrySchedule != nil || created.Generation != finished.Generation+1 || created.ID != nextAttemptID ||
				len(created.Bindings) != 0 || len(next.attempts) != len(retired.attempts)+1 || !reflect.DeepEqual(next.attempts[0], finished) {
				t.Fatalf("retry attempts = %+v", next.Attempts())
			}
			nextSource := captureRecordChangeSource(next)
			repeated, effect, err = next.WithAttemptObservation(report, retry, time.Time{}, "", "created")
			requireRecordUnchanged(t, nextSource, repeated, err)
			if effect != ObservationUnchanged {
				t.Fatalf("previous generation outcome effect = %v", effect)
			}

			retryStarted := startRecordChangeAttempt(t, next, schedule.NotBefore, "intent-2", "authorize-2")
			retryRef := attemptCommandBindingRef(recordChangeCurrent(t, retryStarted))
			at = schedule.NotBefore.Add(time.Minute)
			retrySource := captureRecordChangeSource(retryStarted)
			success, effect, err := retryStarted.WithAttemptObservation(recordChangeSuccess(retryRef, at), RetryAssessment{}, at, "attempt-success", "job-success")
			requireRecordChange(t, retrySource, success, err, at,
				Event{ID: "attempt-success", Kind: EventAttemptStatusChanged, AttemptID: &nextAttemptID, AttemptStatus: AttemptSucceeded, BindingRevision: 1},
				Event{ID: "job-success", Kind: EventJobStatusChanged, AttemptID: &nextAttemptID, JobStatus: JobSucceeded})
			if effect != ObservationJobAndAttempt || success.Job().Status != JobSucceeded || !reflect.DeepEqual(success.attempts[0], finished) {
				t.Fatal("retry success failed to preserve the first outcome")
			}
		})
	}
}

func TestRecordChangeCancelBeforeAdmissionAndFinish(t *testing.T) {
	initial := jobCommandFixture(t, JobQueued, AttemptCreated)
	at := initial.Job().UpdatedAt.Add(time.Second)
	started := startRecordChangeAttempt(t, initial, at, "intent", "authorize")
	for _, test := range []struct {
		name        string
		confirmed   JobRecord
		reportStart bool
	}{
		{"never dispatched", initial, false},
		{"first admission while cancelling, then actual success", started, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			confirmedSource := captureRecordChangeSource(test.confirmed)
			cancelling, changed, err := test.confirmed.WithCancelRequest(at, "cancel", "", "cancel")
			requireRecordChange(t, confirmedSource, cancelling, err, at,
				Event{ID: "cancel", Kind: EventJobCancellationRequested, JobStatus: JobCancelling})
			if !changed || cancelling.job.CancelRequestedAt == nil || !cancelling.job.CancelRequestedAt.Equal(at) ||
				!reflect.DeepEqual(cancelling.Attempts(), test.confirmed.Attempts()) {
				t.Fatalf("cancel request changed unexpected fields: %+v", cancelling.Job())
			}
			cancellingSource := captureRecordChangeSource(cancelling)
			same, changed, err := cancelling.WithCancelRequest(time.Time{}, "", "cancel")
			requireRecordUnchanged(t, cancellingSource, same, err)
			if changed {
				t.Fatal("repeated cancellation was marked changed")
			}
			bad, changed, err := cancelling.WithCancelCompletion(at, "premature")
			requireRecordChangeRejected(t, cancellingSource, bad, err)
			if changed {
				t.Fatal("premature cancellation was marked changed")
			}

			attempt := recordChangeCurrent(t, cancelling)
			ref := AttemptBindingRef{AttemptRef: AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation}}
			wantStatus := AttemptCancelled
			if test.reportStart {
				ref = attemptCommandBindingRef(attempt)
				wantStatus = AttemptSucceeded
				admitted, effect, err := cancelling.WithAttemptObservation(
					AttemptObservation{Target: ref, Admission: &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at}},
					RetryAssessment{}, at, "admitted-while-cancelling", "", "cancel")
				requireRecordChange(t, cancellingSource, admitted, err, at,
					Event{ID: "admitted-while-cancelling", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptRunning, BindingRevision: ref.BindingRevision})
				if effect != ObservationAttemptOnly || !reflect.DeepEqual(admitted.Job(), cancelling.Job()) {
					t.Fatal("admission changed the cancelling job")
				}
				cancelling = admitted
				cancellingSource = captureRecordChangeSource(cancelling)
			}

			report := AttemptObservation{Target: ref, Terminal: terminalPathReport(TerminationBasisNeverDispatched, at, TerminationFactNeverDispatched)}
			if test.reportStart {
				report = recordChangeSuccess(ref, at)
			}
			cancelled, effect, err := cancelling.WithAttemptObservation(report, RetryAssessment{}, at, "attempt-outcome", "job-cancelled")
			requireRecordChange(t, cancellingSource, cancelled, err, at,
				Event{ID: "attempt-outcome", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: wantStatus, BindingRevision: ref.BindingRevision},
				Event{ID: "job-cancelled", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: JobCancelled})
			if effect != ObservationJobAndAttempt || cancelled.Job().Status != JobCancelled || recordChangeCurrent(t, cancelled).Status != wantStatus {
				t.Fatal("cancellation did not preserve the actual attempt outcome")
			}
			cancelledSource := captureRecordChangeSource(cancelled)
			same, changed, err = cancelled.WithCancelCompletion(time.Time{}, "")
			requireRecordUnchanged(t, cancelledSource, same, err)
			if changed {
				t.Fatal("completion replay was marked changed")
			}
			*same.job.CancelRequestedAt = time.Time{}
			*same.job.FinalizedAt = time.Time{}
			if !cancelled.job.CancelRequestedAt.Equal(at) || !cancelled.job.FinalizedAt.Equal(at) {
				t.Fatal("a cancellation replay shares the source job timestamps")
			}
		})
	}
}

func TestRecordChangeCancelAndRetryOrdering(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	finished := recordChangeCurrent(t, base)
	due := base.Job().RetrySchedule.NotBefore
	assessment := retryCommandAssessment(base)
	baseSource := captureRecordChangeSource(base)
	firstCancel, _, err := base.WithCancelRequest(due, "cancel-first")
	requireRecordChange(t, baseSource, firstCancel, err, due,
		Event{ID: "cancel-first", Kind: EventJobCancellationRequested, JobStatus: JobCancelling})
	if firstCancel.Job().RetrySchedule != nil || !reflect.DeepEqual(firstCancel.Attempts(), base.Attempts()) {
		t.Fatal("cancelling a waiting retry did not preserve the terminal attempt")
	}
	cancelSource := captureRecordChangeSource(firstCancel)
	bad, err := firstCancel.WithRetry(finished.ID, finished.Generation, "attempt-2", assessment, due, "created-after-cancel", "queued-after-cancel")
	requireRecordChangeRejected(t, cancelSource, bad, err)
	completed, changed, err := firstCancel.WithCancelCompletion(due, "cancel-complete")
	requireRecordChange(t, cancelSource, completed, err, due,
		Event{ID: "cancel-complete", Kind: EventJobStatusChanged, AttemptID: &finished.ID, JobStatus: JobCancelled})
	if !changed || completed.Job().Status != JobCancelled || !reflect.DeepEqual(completed.Attempts(), base.Attempts()) {
		t.Fatal("cancellation completion replaced a terminal attempt")
	}

	newID := AttemptID("attempt-2")
	firstRetry, err := base.WithRetry(finished.ID, finished.Generation, newID, assessment, due, "created-first", "queued-first")
	requireRecordChange(t, baseSource, firstRetry, err, due,
		Event{ID: "created-first", Kind: EventAttemptCreated, AttemptID: &newID, JobStatus: JobQueued, AttemptStatus: AttemptCreated},
		Event{ID: "queued-first", Kind: EventJobStatusChanged, AttemptID: &newID, JobStatus: JobQueued})
	retrySource := captureRecordChangeSource(firstRetry)
	cancelling, _, err := firstRetry.WithCancelRequest(due, "cancel-second")
	requireRecordChange(t, retrySource, cancelling, err, due,
		Event{ID: "cancel-second", Kind: EventJobCancellationRequested, JobStatus: JobCancelling})
	if cancelling.Job().CurrentAttemptID != newID || recordChangeCurrent(t, cancelling).Status != AttemptCreated {
		t.Fatal("cancellation after a retry did not retain the new attempt as current")
	}
	cancellingSource := captureRecordChangeSource(cancelling)
	bad, changed, err = cancelling.WithCancelCompletion(due, "cancel-complete-too-soon")
	requireRecordChangeRejected(t, cancellingSource, bad, err)
	if changed {
		t.Fatal("premature completion after a retry was marked changed")
	}
}

func TestRecordChangeRejectsInvalidEventIDsAtomically(t *testing.T) {
	initial := jobCommandFixture(t, JobQueued, AttemptCreated)
	at := initial.Job().UpdatedAt.Add(time.Second)
	started := startRecordChangeAttempt(t, initial, at, "intent", "authorize")
	ref := attemptCommandBindingRef(recordChangeCurrent(t, started))
	report := recordChangeSuccess(ref, at)

	canaries := []Event{{ID: "first-event-canary"}, {ID: "second-event-canary"}}
	withEventCanaries := func() (JobRecord, []Event) {
		// Keep space for both new Events to detect writes beyond the source's logical length.
		input := started.detachedCopy()
		eventCount := len(input.events)
		eventBacking := make([]Event, eventCount+len(canaries))
		copy(eventBacking, input.events)
		copy(eventBacking[eventCount:], canaries)
		input.events = eventBacking[:eventCount]
		return input, eventBacking[eventCount:]
	}
	for _, test := range []struct {
		name string
		ids  []EventID
	}{
		{"no IDs", nil},
		{"one ID for two events", []EventID{"new"}},
		{"empty used ID", []EventID{"first", ""}},
		{"existing ID", []EventID{"first", "authorize"}},
		{"repeated used ID", []EventID{"first", "first"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			input, tail := withEventCanaries()
			source := captureRecordChangeSource(input)
			bad, effect, err := input.WithAttemptObservation(report, RetryAssessment{}, at, test.ids...)
			requireRecordChangeRejected(t, source, bad, err)
			if effect != ObservationUnchanged || !reflect.DeepEqual(tail, canaries) {
				t.Fatal("invalid event IDs caused a partial change")
			}
		})
	}
	ids := []EventID{"attempt-outcome", "job-outcome", "", "authorize", "attempt-outcome"}
	input, tail := withEventCanaries()
	source := captureRecordChangeSource(input)
	next, effect, err := input.WithAttemptObservation(report, RetryAssessment{}, at, ids...)
	requireRecordChange(t, source, next, err, at,
		Event{ID: "attempt-outcome", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptSucceeded, BindingRevision: ref.BindingRevision},
		Event{ID: "job-outcome", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: JobSucceeded})
	if effect != ObservationJobAndAttempt || !reflect.DeepEqual(tail, canaries) {
		t.Fatal("valid ID prefix with invalid suffix did not preserve the source")
	}
	ids[0] = "changed"
	if next.events[len(input.events)].ID != "attempt-outcome" {
		t.Fatal("event ID aliases the input slice")
	}
}

func TestRecordChangeExistingGuardsAndFinalReferenceValidation(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptCreated)
	attempt := recordChangeCurrent(t, base)
	ref := AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation}
	at := attempt.UpdatedAt.Add(time.Second)
	source := captureRecordChangeSource(base)
	for _, test := range []struct {
		name    string
		command func() (JobRecord, error)
	}{
		{"intent mismatches identity", func() (JobRecord, error) {
			stale := ref
			stale.Generation++
			return base.WithAttemptIntent(stale, "agent-a", at, "intent")
		}},
		{"completion without cancellation", func() (JobRecord, error) {
			record, changed, err := base.WithCancelCompletion(at, "complete")
			if changed {
				t.Error("completion without cancellation was marked changed")
			}
			return record, err
		}},
		{"cancellation without time", func() (JobRecord, error) {
			record, changed, err := base.WithCancelRequest(time.Time{}, "cancel")
			if changed {
				t.Error("invalid cancellation was marked changed")
			}
			return record, err
		}},
		{"retry without reservation", func() (JobRecord, error) {
			return base.WithRetry(ref.AttemptID, ref.Generation, "attempt-2", RetryAssessment{}, at, "created-2", "queue")
		}},
		{"unknown event attempt reference", func() (JobRecord, error) {
			missing := AttemptID("unknown-attempt")
			return base.assembleChange(base.job, base.attempts, at, []EventID{"reference"},
				Event{Kind: EventJobStatusChanged, JobID: base.job.ID, AttemptID: &missing, JobStatus: JobQueued})
		}},
		{"unknown event binding reference", func() (JobRecord, error) {
			return base.assembleChange(base.job, base.attempts, at, []EventID{"reference"},
				Event{Kind: EventAttemptStatusChanged, JobID: base.job.ID, AttemptID: &attempt.ID, AttemptStatus: AttemptStarting, BindingRevision: 1})
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			invalid, err := test.command()
			requireRecordChangeRejected(t, source, invalid, err)
		})
	}

	// A persisted Event reference must be valid even on a command that would otherwise replay.
	cancelling := jobCommandFixture(t, JobCancelling, AttemptCreated)
	badEvents := cancelling.Events()
	missing := AttemptID("unknown-attempt")
	badEvents[1].AttemptID = &missing
	invalidBase := NewJobRecord(cancelling.Job(), cancelling.Attempts(), badEvents)
	invalidSource := captureRecordChangeSource(invalidBase)
	invalid, changed, err := invalidBase.WithCancelRequest(at, "cancel")
	requireRecordChangeRejected(t, invalidSource, invalid, err)
	if changed || !reflect.DeepEqual(invalidBase.Events(), badEvents) {
		t.Fatal("the command repaired or changed an invalid source snapshot")
	}
}

func TestRecordChangeReplacesMiddleAttemptAndAppendsOnlyRetry(t *testing.T) {
	failed := jobCommandFixture(t, JobFailed, AttemptFailed)
	first := recordChangeCurrent(t, failed)
	second := first.clone()
	second.ID, second.Generation = "attempt-2", 2
	current := first.clone()
	current.ID, current.Generation = "attempt-3", 3
	current.Status, current.Bindings, current.Termination = AttemptCreated, nil, nil
	job := failed.Job()
	job.Status, job.CurrentAttemptID, job.FinalizedAt = JobQueued, current.ID, nil
	job.RetryPolicy.MaxAttempts = 4
	at := current.UpdatedAt
	events := append(failed.Events(),
		Event{ID: "created-2", JobID: job.ID, AttemptID: &second.ID, Kind: EventAttemptCreated, RecordedAt: at.Add(time.Hour)},
		Event{ID: "created-3", JobID: job.ID, AttemptID: &current.ID, Kind: EventAttemptCreated, RecordedAt: at.Add(-time.Hour)},
	)
	base := NewJobRecord(job, []Attempt{first, current, second}, events)

	// Retain a canary beyond the logical length to detect appending to shared storage.
	eventBacking := make([]Event, len(base.events)+1)
	copy(eventBacking, base.events)
	eventBacking[len(base.events)] = Event{ID: "event-canary"}
	base.events = eventBacking[:len(base.events)]
	source := captureRecordChangeSource(base)
	started := startRecordChangeAttempt(t, base, at, "intent-3", "authorize-3")
	source.requireUnchanged(t)
	if eventBacking[len(base.events)].ID != "event-canary" ||
		len(started.attempts) != 3 || !reflect.DeepEqual(started.attempts[0], first) ||
		started.attempts[1].ID != current.ID || started.attempts[1].Status != AttemptStarting ||
		!reflect.DeepEqual(started.attempts[2], second) {
		t.Fatalf("intent or authorization did not update the middle attempt in place: %+v", started.Attempts())
	}

	bindingRef := attemptCommandBindingRef(recordChangeCurrent(t, started))
	terminal := terminalExecutionReport(at, TerminationExecutionFailed)
	assessment := RetryAssessment{Decision: RetryAllowed, PolicyVersion: job.RetryPolicy.Version, JobID: job.ID,
		AttemptID: current.ID, Generation: current.Generation, Status: AttemptFailed, Reason: *terminal.Reason}
	startedSource := captureRecordChangeSource(started)
	waiting, effect, err := started.WithAttemptObservation(AttemptObservation{Target: bindingRef, Terminal: terminal},
		assessment, at, "third-failed", "waiting")
	requireRecordChange(t, startedSource, waiting, err, at,
		Event{ID: "third-failed", Kind: EventAttemptStatusChanged, AttemptID: &current.ID, AttemptStatus: AttemptFailed, BindingRevision: bindingRef.BindingRevision},
		Event{ID: "waiting", Kind: EventJobStatusChanged, AttemptID: &current.ID, JobStatus: JobRetryWait})
	if effect != ObservationJobAndAttempt || waiting.attempts[1].Status != AttemptFailed {
		t.Fatal("terminal observation did not update the middle attempt")
	}

	attemptBacking := make([]Attempt, len(waiting.attempts)+1)
	copy(attemptBacking, waiting.attempts)
	attemptBacking[len(waiting.attempts)] = Attempt{ID: "attempt-canary"}
	waiting.attempts = attemptBacking[:len(waiting.attempts)]
	fourth := AttemptID("attempt-4")
	due := waiting.Job().RetrySchedule.NotBefore
	waitingSource := captureRecordChangeSource(waiting)
	appended, err := waiting.WithRetry(current.ID, current.Generation, fourth, assessment, due, "created-4", "queued")
	requireRecordChange(t, waitingSource, appended, err, due,
		Event{ID: "created-4", Kind: EventAttemptCreated, AttemptID: &fourth, JobStatus: JobQueued, AttemptStatus: AttemptCreated},
		Event{ID: "queued", Kind: EventJobStatusChanged, AttemptID: &fourth, JobStatus: JobQueued})
	if len(appended.attempts) != 4 || !reflect.DeepEqual(appended.attempts[:3], waitingSource.snapshot.attempts) ||
		appended.attempts[3].ID != fourth || appended.attempts[3].Generation != 4 ||
		attemptBacking[len(waiting.attempts)].ID != "attempt-canary" {
		t.Fatalf("retry modified the original Attempt order or did not append at the end: %+v", appended.Attempts())
	}
	*appended.attempts[0].Termination.Reason.Details = "changed-details"
	*appended.attempts[0].Bindings[0].DispatchAuthorizedAt = time.Time{}
	appended.attempts[0].Termination.Evidence.Facts[0].ConfirmedAt = time.Time{}
	*appended.events[1].AttemptID = "changed-id"
	waitingSource.requireUnchanged(t)
}

func startRecordChangeAttempt(t *testing.T, base JobRecord, at time.Time, intentID, authorizationID EventID) JobRecord {
	t.Helper()
	attempt := recordChangeCurrent(t, base)
	ref := AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation}
	source := captureRecordChangeSource(base)
	bound, err := base.WithAttemptIntent(ref, "agent-a", at, intentID)
	requireRecordChange(t, source, bound, err, at,
		Event{ID: intentID, Kind: EventAttemptStatusChanged, AttemptID: &attempt.ID, AttemptStatus: AttemptStarting, BindingRevision: 1})
	unapproved := recordChangeCurrent(t, bound)
	bindingRef := attemptCommandBindingRef(unapproved)
	if !reflect.DeepEqual(bound.Job(), base.Job()) ||
		unapproved.Status != AttemptStarting || bindingRef.AgentInstanceID != "agent-a" ||
		unapproved.Bindings[0].DispatchAuthorizedAt != nil {
		t.Fatal("intent did not bind the current attempt without authorizing dispatch")
	}
	boundSource := captureRecordChangeSource(bound)
	bad, err := bound.WithAttemptIntent(ref, "agent-a", at, "repeated-intent")
	requireRecordChangeRejected(t, boundSource, bad, err)
	bad, effect, err := bound.WithAttemptObservation(recordChangeSuccess(bindingRef, at), RetryAssessment{}, at, "attempt-success", "job-success")
	requireRecordChangeRejected(t, boundSource, bad, err)
	if effect != ObservationUnchanged {
		t.Fatal("a terminal observation was marked changed before dispatch authorization")
	}
	authorized, changed, err := bound.WithAttemptDispatchAuthorization(bindingRef, at, authorizationID, "", intentID)
	requireRecordChange(t, boundSource, authorized, err, at,
		Event{ID: authorizationID, Kind: EventAttemptDispatchAuthorized, AttemptID: &attempt.ID, JobStatus: JobQueued, AttemptStatus: AttemptStarting, BindingRevision: 1})
	got := recordChangeCurrent(t, authorized)
	if !changed || got.Bindings[0].DispatchAuthorizedAt == nil || !got.Bindings[0].DispatchAuthorizedAt.Equal(at) ||
		got.Bindings[0].Transmission != nil || got.Bindings[0].Admission != nil {
		t.Fatal("authorization did not record approval separately from transmission and admission")
	}
	authorizedSource := captureRecordChangeSource(authorized)
	repeated, changed, err := authorized.WithAttemptDispatchAuthorization(bindingRef, time.Time{}, "", authorizationID)
	requireRecordUnchanged(t, authorizedSource, repeated, err)
	if changed {
		t.Fatal("repeated authorization was marked changed")
	}
	return authorized
}

func recordChangeSuccess(ref AttemptBindingRef, at time.Time) AttemptObservation {
	result := Payload("result")
	report := terminalPathReport(TerminationBasisTerminalObservation, at, TerminationFactTerminalObserved)
	report.Result = &result
	report.Facts[0].Source.ID = string(ref.AgentInstanceID)
	return AttemptObservation{Target: ref, Terminal: report}
}

func recordChangeCurrent(t *testing.T, record JobRecord) Attempt {
	t.Helper()
	attempt, found := record.CurrentAttempt()
	if !found {
		t.Fatal("current attempt was not found")
	}
	return attempt
}

type recordChangeSource struct {
	original JobRecord
	snapshot JobRecord
}

func captureRecordChangeSource(original JobRecord) recordChangeSource {
	return recordChangeSource{
		original: original,
		snapshot: NewJobRecord(original.job, original.attempts, original.events),
	}
}

func (source recordChangeSource) requireUnchanged(t *testing.T) {
	t.Helper()
	if !reflect.DeepEqual(source.original, source.snapshot) {
		t.Fatal("the source JobRecord changed")
	}
}

func requireRecordChange(t *testing.T, source recordChangeSource, next JobRecord, err error, at time.Time, added ...Event) {
	t.Helper()
	source.requireUnchanged(t)
	if err != nil {
		t.Fatal(err)
	}
	if err := next.Validate(); err != nil {
		t.Fatalf("invalid returned record: %v", err)
	}
	before := source.snapshot
	if before.job.ID != "" && (next.job.ID != before.job.ID || next.job.Execution != before.job.Execution || next.job.RetryPolicy != before.job.RetryPolicy) {
		t.Fatal("a command changed the job identity, execution, or retry policy")
	}
	want := before.Events()
	for _, event := range added {
		event.JobID, event.RecordedAt = next.job.ID, at
		want = append(want, event)
	}
	if got := next.Events(); !reflect.DeepEqual(got, want) {
		t.Fatalf("events = %+v, want %+v", got, want)
	}
}

func requireRecordUnchanged(t *testing.T, source recordChangeSource, next JobRecord, err error) {
	t.Helper()
	source.requireUnchanged(t)
	if err != nil || !reflect.DeepEqual(next, source.snapshot) {
		t.Fatalf("unchanged outcome differs from source: job=%+v events=%+v error=%v", next.Job(), next.Events(), err)
	}
	if err := next.Validate(); err != nil {
		t.Fatalf("unchanged result is invalid: %v", err)
	}
}

func requireRecordChangeRejected(t *testing.T, source recordChangeSource, got JobRecord, err error) {
	t.Helper()
	source.requireUnchanged(t)
	if err == nil || !reflect.DeepEqual(got, JobRecord{}) {
		t.Fatalf("expected no record on error: job=%+v events=%+v err=%v", got.Job(), got.Events(), err)
	}
}
