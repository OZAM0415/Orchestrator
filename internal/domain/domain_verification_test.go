package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestDomainVerificationStartAndCancelOrdering(t *testing.T) {
	t.Run("intent and cancellation", func(t *testing.T) {
		base := jobCommandFixture(t, JobQueued, AttemptCreated)
		ref := AttemptRef{JobID: base.job.ID, AttemptID: base.job.CurrentAttemptID, Generation: 1}
		at := base.job.UpdatedAt.Add(time.Minute)

		intentFirst := vSequenceIntent(t, vSequenceCopy(base), ref, at)
		vSequenceCancel(t, intentFirst, at.Add(time.Second))

		cancelFirst := vSequenceCancel(t, vSequenceCopy(base), at)
		vSequenceReject(t, cancelFirst, "INV-17 Job.Status", func() (JobRecord, error) {
			return cancelFirst.WithAttemptIntent(ref, "agent-a", at.Add(time.Second), "intent")
		})
	})

	t.Run("authorization and cancellation", func(t *testing.T) {
		base := jobCommandFixture(t, JobQueued, AttemptStarting)
		ref := attemptCommandBindingRef(recordChangeCurrent(t, base))
		at := base.job.UpdatedAt.Add(time.Minute)

		authFirst := vSequenceAuthorize(t, vSequenceCopy(base), ref, at)
		vSequenceCancel(t, authFirst, at.Add(time.Second))

		cancelFirst := vSequenceCancel(t, vSequenceCopy(base), at)
		vSequenceReject(t, cancelFirst, "INV-17 Job.Status", func() (JobRecord, error) {
			return vSequenceFlag(t, false, func() (JobRecord, bool, error) {
				return cancelFirst.WithAttemptDispatchAuthorization(ref, at.Add(time.Second), "authorize")
			})
		})
	})
}

func TestDomainVerificationAuthorizationAndReselectionOrdering(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptStarting)
	ref := attemptCommandBindingRef(recordChangeCurrent(t, base))
	at := base.job.UpdatedAt.Add(time.Minute)
	proof := nonDispatchProof(ref, TerminationSource{Kind: TerminationSourceManager}, at)

	authFirst := vSequenceAuthorize(t, vSequenceCopy(base), ref, at)
	vSequenceReject(t, authFirst, "INV-17 Proof", func() (JobRecord, error) {
		return authFirst.WithAttemptReselection(ref, "agent-b", proof, at.Add(time.Second), "reselect")
	})

	reselectionFirst := vSequenceChange(t, vSequenceCopy(base), at,
		func(want *JobRecord) {
			want.attempts[0].UpdatedAt = at
			want.attempts[0].Bindings = append(want.attempts[0].Bindings, AttemptBinding{
				Revision: 2, AgentInstanceID: "agent-b", IntentRecordedAt: at,
			})
		},
		func(source JobRecord) (JobRecord, error) {
			return source.WithAttemptReselection(ref, "agent-b", proof, at, "reselect")
		},
		Event{ID: "reselect", Kind: EventAttemptBindingReselected, AttemptID: &ref.AttemptID, JobStatus: JobQueued, AttemptStatus: AttemptStarting, BindingRevision: 2},
	)
	vSequenceReject(t, reselectionFirst, "INV-17 CurrentBinding", func() (JobRecord, error) {
		return vSequenceFlag(t, false, func() (JobRecord, bool, error) {
			return reselectionFirst.WithAttemptDispatchAuthorization(ref, at.Add(time.Second), "authorize")
		})
	})
	latest := AttemptBindingRef{AttemptRef: ref.AttemptRef, BindingRevision: 2, AgentInstanceID: "agent-b"}
	vSequenceAuthorize(t, reselectionFirst, latest, at.Add(2*time.Second))
}

func TestDomainVerificationRedispatchAndCancelOrdering(t *testing.T) {
	bound := jobCommandFixture(t, JobQueued, AttemptStarting)
	ref := attemptCommandBindingRef(recordChangeCurrent(t, bound))
	base := vSequenceAuthorize(t, bound, ref, bound.job.UpdatedAt.Add(time.Second))
	at := base.job.UpdatedAt.Add(time.Minute)
	assessment := RedispatchAssessment{Target: ref, Execution: base.job.Execution, SafeToReplay: true}

	checkFirst := vSequenceCopy(base)
	vSequenceCheckRedispatch(t, checkFirst, ref, assessment, "")
	vSequenceCancel(t, checkFirst, at)

	cancelFirst := vSequenceCancel(t, vSequenceCopy(base), at)
	vSequenceCheckRedispatch(t, cancelFirst, ref, assessment, "INV-17 Job.Status")
}

func TestDomainVerificationTerminalAndCancelOrdering(t *testing.T) {
	for _, tt := range []struct {
		name     string
		outcome  AttemptStatus
		reason   TerminationReasonKind
		jobFirst JobStatus
	}{
		{"success", AttemptSucceeded, "", JobSucceeded},
		{"execution failure", AttemptFailed, TerminationExecutionFailed, JobRetryWait},
		{"attempt timeout", AttemptTimedOut, TerminationExecutionTimedOut, JobRetryWait},
		{"agent self-stop", AttemptCancelled, TerminationStoppedByAgent, JobRetryWait},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := jobCommandFixture(t, JobRunning, AttemptRunning)
			ref := attemptCommandBindingRef(recordChangeCurrent(t, base))
			at := base.job.UpdatedAt.Add(time.Minute)
			nextAt := at.Add(time.Second)
			report := recordChangeSuccess(ref, at)
			// Keep the Agent's reported end distinct from both Manager decisions.
			endedAt := at.Add(-time.Second)
			report.Terminal.ObservedAt = &at
			report.Terminal.AgentEndedAt = &endedAt
			assessment := RetryAssessment{}
			if tt.reason != "" {
				report.Terminal.Result = nil
				report.Terminal.Reason = &TerminationReason{Kind: tt.reason}
				assessment = RetryAssessment{
					Decision: RetryAllowed, PolicyVersion: base.job.RetryPolicy.Version,
					JobID: ref.JobID, AttemptID: ref.AttemptID, Generation: ref.Generation,
					Status: tt.outcome, Reason: *report.Terminal.Reason,
				}
			}

			terminalFirst := vSequenceObserveTerminal(t, vSequenceCopy(base), report, assessment, tt.outcome, tt.jobFirst, at)
			if tt.jobFirst == JobSucceeded {
				vSequenceChange(t, terminalFirst, nextAt, nil, func(source JobRecord) (JobRecord, error) {
					return vSequenceFlag(t, false, func() (JobRecord, bool, error) {
						return source.WithCancelRequest(nextAt, "cancel")
					})
				})
			} else {
				cancelling := vSequenceCancel(t, terminalFirst, nextAt)
				vSequenceFinishCancellation(t, cancelling, nextAt.Add(time.Second))
			}

			cancelFirst := vSequenceCancel(t, vSequenceCopy(base), at)
			vSequenceObserveTerminal(t, cancelFirst, report, RetryAssessment{}, tt.outcome, JobCancelled, nextAt)
		})
	}
}

func TestDomainVerificationRetryAndCancelOrdering(t *testing.T) {
	base := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	old := recordChangeCurrent(t, base)
	assessment := retryCommandAssessment(base)
	due := base.job.RetrySchedule.NotBefore

	retryFirst := vSequenceRetry(t, vSequenceCopy(base), old, assessment, due)
	cancelling := vSequenceCancel(t, retryFirst, due.Add(time.Second))
	vSequenceReject(t, cancelling, "INV-08 CurrentAttempt.Status", func() (JobRecord, error) {
		return vSequenceFlag(t, false, func() (JobRecord, bool, error) {
			return cancelling.WithCancelCompletion(due.Add(2*time.Second), "finish-cancel")
		})
	})

	cancelFirst := vSequenceCancel(t, vSequenceCopy(base), due)
	vSequenceReject(t, cancelFirst, "INV-07 Job.Status", func() (JobRecord, error) {
		return cancelFirst.WithRetry(old.ID, old.Generation, "retry-attempt", assessment, due.Add(time.Second), "retry-created", "retry-queued")
	})
	vSequenceFinishCancellation(t, cancelFirst, due.Add(2*time.Second))
}

func TestDomainVerificationTerminalAndLostOrdering(t *testing.T) {
	for _, tt := range []struct {
		name        string
		withReceipt bool
		basis       TerminationBasis
		facts       []TerminationFactKind
	}{
		{
			name: "with delivery evidence", withReceipt: true, basis: TerminationBasisLostWithDeliveryEvidence,
			facts: []TerminationFactKind{TerminationFactExecutionRecordLost, TerminationFactNewAdmissionBlocked},
		},
		{
			name: "with uncertain dispatch", basis: TerminationBasisLostWithUncertainDispatch,
			facts: []TerminationFactKind{TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			base := jobCommandFixture(t, JobQueued, AttemptStarting)
			ref := attemptCommandBindingRef(recordChangeCurrent(t, base))
			approvedAt := base.job.UpdatedAt.Add(time.Second)
			base = vSequenceAuthorize(t, base, ref, approvedAt)
			if tt.withReceipt {
				deliveredAt := approvedAt.Add(time.Second)
				transmission := TransmissionEvidence{Kind: TransmissionDelivered, ObservedAt: deliveredAt, SentAt: &approvedAt}
				base = vSequenceChange(t, base, deliveredAt, func(want *JobRecord) {
					want.attempts[0].UpdatedAt = deliveredAt
					want.attempts[0].Bindings[0].Transmission = &transmission
				}, func(source JobRecord) (JobRecord, error) {
					report := AttemptObservation{Target: ref, Transmission: &TransmissionObservation{Evidence: transmission}}
					return vSequenceEffect(t, ObservationAttemptOnly, func() (JobRecord, ObservationEffect, error) {
						return source.WithAttemptObservation(report, RetryAssessment{}, deliveredAt)
					})
				})
			}
			at := approvedAt.Add(time.Minute)
			nextAt := at.Add(time.Second)
			success := recordChangeSuccess(ref, at)
			endedAt := at.Add(-time.Second)
			success.Terminal.AgentEndedAt = &endedAt
			recovery := terminalRecovery(at, tt.facts...)
			for i := range recovery.Facts {
				if recovery.Facts[i].Source.Kind == TerminationSourceAgent {
					recovery.Facts[i].Source.ID = string(ref.AgentInstanceID)
				}
			}
			loss := AttemptObservation{Target: ref, Recovery: recovery}

			successFirst := vSequenceObserveTerminal(t, vSequenceCopy(base), success, RetryAssessment{}, AttemptSucceeded, JobSucceeded, at)
			vSequenceChange(t, successFirst, nextAt, nil, func(source JobRecord) (JobRecord, error) {
				return vSequenceEffect(t, ObservationUnchanged, func() (JobRecord, ObservationEffect, error) {
					return source.WithAttemptObservation(loss, RetryAssessment{}, nextAt, "unused")
				})
			})

			lostFirst := vSequenceObserveLoss(t, vSequenceCopy(base), loss, tt.basis, JobRetryWait, at)
			vSequenceReject(t, lostFirst, "INV-10 Observation.Terminal", func() (JobRecord, error) {
				return vSequenceEffect(t, ObservationUnchanged, func() (JobRecord, ObservationEffect, error) {
					return lostFirst.WithAttemptObservation(success, RetryAssessment{}, nextAt, "late-attempt", "late-job")
				})
			})
			retryDue := lostFirst.job.RetrySchedule.NotBefore
			retried := vSequenceRetry(t, lostFirst, recordChangeCurrent(t, lostFirst), RetryAssessment{}, retryDue)
			vSequenceChange(t, retried, retryDue.Add(time.Second), nil, func(source JobRecord) (JobRecord, error) {
				return vSequenceEffect(t, ObservationUnchanged, func() (JobRecord, ObservationEffect, error) {
					return source.WithAttemptObservation(success, RetryAssessment{}, retryDue.Add(time.Second), "old-attempt", "old-job")
				})
			})

			cancelledFirst := vSequenceCancel(t, vSequenceCopy(base), at)
			vSequenceObserveLoss(t, cancelledFirst, loss, tt.basis, JobCancelled, nextAt)
		})
	}
}

// Each sequence uses complete expectations calculated from a frozen source before the command.
func vSequenceChange(t *testing.T, source JobRecord, at time.Time, update func(*JobRecord), run func(JobRecord) (JobRecord, error), added ...Event) JobRecord {
	t.Helper()
	before := vSequenceCopy(source)
	want := vSequenceCopy(before)
	if update != nil {
		update(&want)
	}
	for _, event := range added {
		event.JobID, event.RecordedAt = want.job.ID, at
		want.events = append(want.events, event)
	}
	want = vSequenceCopy(want)

	got, err := run(source)
	vSequencePreserved(t, source, before)
	if err != nil {
		t.Fatalf("command returned an error: %v", err)
	}
	if err := got.Validate(); err != nil {
		t.Fatalf("candidate is invalid: %v", err)
	}
	if !reflect.DeepEqual(got.job, want.job) {
		t.Fatalf("job = %+v, want %+v", got.job, want.job)
	}
	if !reflect.DeepEqual(got.attempts, want.attempts) {
		t.Fatalf("attempt history = %+v, want %+v", got.attempts, want.attempts)
	}
	if !reflect.DeepEqual(got.events, want.events) {
		t.Fatalf("event history = %+v, want %+v", got.events, want.events)
	}
	return got
}

func vSequenceCopy(record JobRecord) JobRecord {
	return NewJobRecord(record.job, record.attempts, record.events)
}

func vSequencePreserved(t *testing.T, source, before JobRecord) {
	t.Helper()
	if !reflect.DeepEqual(source, before) {
		t.Fatal("command mutated its source snapshot")
	}
}

func vSequenceReject(t *testing.T, source JobRecord, field string, run func() (JobRecord, error)) {
	t.Helper()
	before := vSequenceCopy(source)
	got, err := run()
	vSequencePreserved(t, source, before)
	if err == nil || !strings.Contains(err.Error(), field) {
		t.Fatalf("error = %v, want %s", err, field)
	}
	if !reflect.DeepEqual(got, JobRecord{}) {
		t.Fatalf("rejected command returned a candidate: %+v", got)
	}
}

func vSequenceFlag(t *testing.T, want bool, run func() (JobRecord, bool, error)) (JobRecord, error) {
	t.Helper()
	got, changed, err := run()
	if changed != want {
		t.Fatalf("changed = %t, want %t (error: %v)", changed, want, err)
	}
	return got, err
}

func vSequenceEffect(t *testing.T, want ObservationEffect, run func() (JobRecord, ObservationEffect, error)) (JobRecord, error) {
	t.Helper()
	got, effect, err := run()
	if effect != want {
		t.Fatalf("effect = %v, want %v (error: %v)", effect, want, err)
	}
	return got, err
}

func vSequenceIntent(t *testing.T, source JobRecord, ref AttemptRef, at time.Time) JobRecord {
	t.Helper()
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		attempt := &want.attempts[0]
		attempt.Status, attempt.UpdatedAt = AttemptStarting, at
		attempt.Bindings = []AttemptBinding{{Revision: 1, AgentInstanceID: "agent-a", IntentRecordedAt: at}}
	}, func(source JobRecord) (JobRecord, error) {
		return source.WithAttemptIntent(ref, "agent-a", at, "intent")
	}, Event{ID: "intent", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: AttemptStarting, BindingRevision: 1})
}

func vSequenceAuthorize(t *testing.T, source JobRecord, ref AttemptBindingRef, at time.Time) JobRecord {
	t.Helper()
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		attempt := &want.attempts[0]
		attempt.UpdatedAt = at
		attempt.Bindings[len(attempt.Bindings)-1].DispatchAuthorizedAt = &at
	}, func(source JobRecord) (JobRecord, error) {
		return vSequenceFlag(t, true, func() (JobRecord, bool, error) {
			return source.WithAttemptDispatchAuthorization(ref, at, "authorize")
		})
	}, Event{ID: "authorize", Kind: EventAttemptDispatchAuthorized, AttemptID: &ref.AttemptID, JobStatus: JobQueued, AttemptStatus: AttemptStarting, BindingRevision: ref.BindingRevision})
}

func vSequenceCancel(t *testing.T, source JobRecord, at time.Time) JobRecord {
	t.Helper()
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		want.job.Status, want.job.UpdatedAt = JobCancelling, at
		want.job.CancelRequestedAt, want.job.RetrySchedule = &at, nil
	}, func(source JobRecord) (JobRecord, error) {
		return vSequenceFlag(t, true, func() (JobRecord, bool, error) {
			return source.WithCancelRequest(at, "cancel")
		})
	}, Event{ID: "cancel", Kind: EventJobCancellationRequested, JobStatus: JobCancelling})
}

func vSequenceFinishCancellation(t *testing.T, source JobRecord, at time.Time) JobRecord {
	t.Helper()
	current := source.job.CurrentAttemptID
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		want.job.Status, want.job.UpdatedAt = JobCancelled, at
		want.job.FinalizedAt = &at
	}, func(source JobRecord) (JobRecord, error) {
		return vSequenceFlag(t, true, func() (JobRecord, bool, error) {
			return source.WithCancelCompletion(at, "finish-cancel")
		})
	}, Event{ID: "finish-cancel", Kind: EventJobStatusChanged, AttemptID: &current, JobStatus: JobCancelled})
}

func vSequenceCheckRedispatch(t *testing.T, source JobRecord, ref AttemptBindingRef, assessment RedispatchAssessment, field string) {
	t.Helper()
	before := vSequenceCopy(source)
	err := source.CheckAttemptRedispatch(ref, assessment)
	vSequencePreserved(t, source, before)
	if field == "" {
		if err != nil {
			t.Fatalf("eligible redispatch was rejected: %v", err)
		}
	} else if err == nil || !strings.Contains(err.Error(), field) {
		t.Fatalf("redispatch error = %v, want %s", err, field)
	}
}

func vSequenceRetry(t *testing.T, source JobRecord, old Attempt, assessment RetryAssessment, at time.Time) JobRecord {
	t.Helper()
	newID := AttemptID("retry-attempt")
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		want.job.Status, want.job.UpdatedAt, want.job.CurrentAttemptID = JobQueued, at, newID
		want.job.RetrySchedule = nil
		want.attempts = append(want.attempts, Attempt{
			ID: newID, JobID: want.job.ID, Generation: 2, Status: AttemptCreated,
			CreatedAt: at, UpdatedAt: at,
		})
	}, func(source JobRecord) (JobRecord, error) {
		return source.WithRetry(old.ID, old.Generation, newID, assessment, at, "retry-created", "retry-queued")
	},
		Event{ID: "retry-created", Kind: EventAttemptCreated, AttemptID: &newID, JobStatus: JobQueued, AttemptStatus: AttemptCreated},
		Event{ID: "retry-queued", Kind: EventJobStatusChanged, AttemptID: &newID, JobStatus: JobQueued},
	)
}

func vSequenceObserveTerminal(t *testing.T, source JobRecord, observation AttemptObservation, assessment RetryAssessment, attemptStatus AttemptStatus, jobStatus JobStatus, at time.Time) JobRecord {
	t.Helper()
	report := observation.Terminal
	terminal := AttemptTermination{
		DecidedAt: at, ObservedAt: report.ObservedAt, AgentEndedAt: report.AgentEndedAt,
		Result: report.Result, Reason: report.Reason,
		Evidence: &TerminationEvidence{
			Basis: TerminationBasisTerminalObservation, BindingRevision: observation.Target.BindingRevision,
			Facts: report.Facts,
		},
	}
	return vSequenceObserveOutcome(t, source, observation, assessment, attemptStatus, jobStatus, terminal, at)
}

func vSequenceObserveLoss(t *testing.T, source JobRecord, observation AttemptObservation, basis TerminationBasis, jobStatus JobStatus, at time.Time) JobRecord {
	t.Helper()
	terminal := AttemptTermination{
		DecidedAt: at, Reason: &TerminationReason{Kind: TerminationExecutionLost},
		Evidence: &TerminationEvidence{
			Basis: basis, BindingRevision: observation.Target.BindingRevision,
			Facts: observation.Recovery.Facts,
		},
	}
	return vSequenceObserveOutcome(t, source, observation, RetryAssessment{}, AttemptLost, jobStatus, terminal, at)
}

func vSequenceObserveOutcome(t *testing.T, source JobRecord, observation AttemptObservation, assessment RetryAssessment, attemptStatus AttemptStatus, jobStatus JobStatus, terminal AttemptTermination, at time.Time) JobRecord {
	t.Helper()
	ref := observation.Target
	return vSequenceChange(t, source, at, func(want *JobRecord) {
		attempt := &want.attempts[0]
		attempt.Status, attempt.UpdatedAt, attempt.Termination = attemptStatus, at, &terminal
		want.job.Status, want.job.UpdatedAt = jobStatus, at
		if jobStatus == JobRetryWait {
			want.job.RetrySchedule = &RetrySchedule{DecidedAt: at, NotBefore: at.Add(want.job.RetryPolicy.Delay)}
		} else {
			want.job.FinalizedAt = &at
		}
	}, func(source JobRecord) (JobRecord, error) {
		return vSequenceEffect(t, ObservationJobAndAttempt, func() (JobRecord, ObservationEffect, error) {
			return source.WithAttemptObservation(observation, assessment, at, "terminal-attempt", "terminal-job")
		})
	},
		Event{ID: "terminal-attempt", Kind: EventAttemptStatusChanged, AttemptID: &ref.AttemptID, AttemptStatus: attemptStatus, BindingRevision: ref.BindingRevision},
		Event{ID: "terminal-job", Kind: EventJobStatusChanged, AttemptID: &ref.AttemptID, JobStatus: jobStatus},
	)
}

func TestDomainVerificationRejectsInvalidSourceSnapshots(t *testing.T) {
	created := jobCommandFixture(t, JobQueued, AttemptCreated)
	starting := jobCommandFixture(t, JobQueued, AttemptStarting)
	at := created.job.UpdatedAt.Add(10 * time.Second)
	approved := startRecordChangeAttempt(t, created, at, "fixture-intent", "fixture-authorization")
	retryWait := jobCommandFixture(t, JobRetryWait, AttemptFailed)
	cancelling, changed, err := retryWait.WithCancelRequest(at, "fixture-cancel")
	if err != nil || !changed {
		t.Fatalf("prepare cancellation completion: changed=%t, err=%v", changed, err)
	}

	createdRef := AttemptRef{JobID: created.job.ID, AttemptID: created.job.CurrentAttemptID, Generation: InitialGeneration}
	startingRef := attemptCommandBindingRef(recordChangeCurrent(t, starting))
	approvedRef := attemptCommandBindingRef(recordChangeCurrent(t, approved))
	proof := nonDispatchProof(startingRef, TerminationSource{Kind: TerminationSourceManager}, at)
	assessment := retryCommandAssessment(retryWait)
	replay := RedispatchAssessment{Target: approvedRef, Execution: approved.job.Execution, SafeToReplay: true}
	observation := recordChangeSuccess(approvedRef, at)

	type result struct {
		candidate JobRecord
		changed   bool
		effect    ObservationEffect
		err       error
	}
	candidateResult := func(candidate JobRecord, err error) result {
		return result{candidate: candidate, err: err}
	}
	changedResult := func(candidate JobRecord, changed bool, err error) result {
		return result{candidate: candidate, changed: changed, err: err}
	}
	for _, tt := range []struct {
		name       string
		source     JobRecord
		command    func(JobRecord) result
		wantStatus JobStatus
		wantChange bool
		wantEffect ObservationEffect
	}{
		{"WithAttemptIntent", created, func(r JobRecord) result {
			return candidateResult(r.WithAttemptIntent(createdRef, "verification-agent", at, "intent"))
		}, JobQueued, false, ObservationUnchanged},
		{"WithAttemptReselection", starting, func(r JobRecord) result {
			return candidateResult(r.WithAttemptReselection(startingRef, "verification-agent", proof, at, "reselect"))
		}, JobQueued, false, ObservationUnchanged},
		{"WithAttemptDispatchAuthorization", starting, func(r JobRecord) result {
			return changedResult(r.WithAttemptDispatchAuthorization(startingRef, at, "authorize"))
		}, JobQueued, true, ObservationUnchanged},
		{"WithAttemptObservation", approved, func(r JobRecord) result {
			record, effect, err := r.WithAttemptObservation(observation, RetryAssessment{}, at, "attempt-done", "job-done")
			return result{candidate: record, effect: effect, err: err}
		}, JobSucceeded, false, ObservationJobAndAttempt},
		{"WithCancelRequest", created, func(r JobRecord) result {
			return changedResult(r.WithCancelRequest(at, "cancel"))
		}, JobCancelling, true, ObservationUnchanged},
		{"WithCancelCompletion", cancelling, func(r JobRecord) result {
			return changedResult(r.WithCancelCompletion(at, "cancel-done"))
		}, JobCancelled, true, ObservationUnchanged},
		{"WithRetry", retryWait, func(r JobRecord) result {
			return candidateResult(r.WithRetry(assessment.AttemptID, assessment.Generation, "retry-2", assessment,
				retryWait.job.RetrySchedule.NotBefore, "retry-created", "retry-queued"))
		}, JobQueued, false, ObservationUnchanged},
		{"CheckStartEligibility", created, func(r JobRecord) result {
			return result{err: r.CheckStartEligibility(createdRef.AttemptID, createdRef.Generation)}
		}, "", false, ObservationUnchanged},
		{"CheckAttemptRedispatch", approved, func(r JobRecord) result {
			return result{err: r.CheckAttemptRedispatch(approvedRef, replay)}
		}, "", false, ObservationUnchanged},
	} {
		t.Run(tt.name, func(t *testing.T) {
			source := NewJobRecord(tt.source.job, tt.source.attempts, tt.source.events)
			before := NewJobRecord(source.job, source.attempts, source.events)
			if err := source.Validate(); err != nil {
				t.Fatalf("invalid control snapshot: %v", err)
			}
			normal := tt.command(source)
			if normal.err != nil || normal.changed != tt.wantChange || normal.effect != tt.wantEffect {
				t.Fatalf("valid source: changed=%t, effect=%v, err=%v", normal.changed, normal.effect, normal.err)
			}
			if tt.wantStatus == "" {
				if !reflect.DeepEqual(normal.candidate, JobRecord{}) {
					t.Fatal("read-only check unexpectedly produced a candidate")
				}
			} else {
				if normal.candidate.job.Status != tt.wantStatus || reflect.DeepEqual(normal.candidate, before) {
					t.Fatalf("valid source did not produce the expected change to Job status %s", tt.wantStatus)
				}
				if err := normal.candidate.Validate(); err != nil {
					t.Fatalf("invalid control candidate: %v", err)
				}
			}
			if !reflect.DeepEqual(source, before) {
				t.Fatal("valid command mutated its source snapshot")
			}

			corrupt := NewJobRecord(before.job, before.attempts, before.events)
			*corrupt.events[1].AttemptID = "missing-attempt"
			for _, bad := range []struct {
				name string
				data JobRecord
				inv  string
				path string
			}{
				{"bad-event-reference", corrupt, "INV-14", "Events[1].AttemptID"},
				{"zero-record", JobRecord{}, "INV-01", "ID"},
			} {
				t.Run(bad.name, func(t *testing.T) {
					frozen := NewJobRecord(bad.data.job, bad.data.attempts, bad.data.events)
					got := tt.command(bad.data)
					if got.err == nil || !strings.Contains(got.err.Error(), bad.inv+" "+bad.path+":") ||
						strings.Contains(got.err.Error(), "candidate job record") {
						t.Fatalf("expected source violation %s on %s, got %v", bad.inv, bad.path, got.err)
					}
					if !reflect.DeepEqual(got.candidate, JobRecord{}) || got.changed || got.effect != ObservationUnchanged {
						t.Fatalf("invalid source exposed a partial change: changed=%t, effect=%v", got.changed, got.effect)
					}
					if !reflect.DeepEqual(bad.data, frozen) {
						t.Fatal("invalid source snapshot or history was modified")
					}
				})
			}
		})
	}
}
