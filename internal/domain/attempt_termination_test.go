package domain

import (
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestPlanAttemptTerminationPaths(t *testing.T) {
	at := initialJobTestInput().At.Add(time.Minute)
	result := Payload("")
	for _, tc := range []struct {
		name       string
		from       AttemptStatus
		cancel     bool
		approved   bool
		positive   bool
		report     *AttemptTerminalReport
		recovery   *AttemptRecoveryEvidence
		wantStatus AttemptStatus
		wantBasis  TerminationBasis
		wantReason TerminationReasonKind
	}{
		{"unbound local cancellation", AttemptCreated, true, false, false, terminalPathReport(TerminationBasisNeverDispatched, at, TerminationFactNeverDispatched), nil, AttemptCancelled, TerminationBasisNeverDispatched, TerminationCancelledBeforeStart},
		{"bound local cancellation", AttemptStarting, true, false, false, terminalPathReport(TerminationBasisNeverDispatched, at, TerminationFactNeverDispatched), nil, AttemptCancelled, TerminationBasisNeverDispatched, TerminationCancelledBeforeStart},
		{"agent blocked before start", AttemptStarting, true, true, false, terminalPathReport(TerminationBasisAgentStartBlocked, at, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, AttemptCancelled, TerminationBasisAgentStartBlocked, TerminationCancelledBeforeStart},
		{"permanent rejection", AttemptStarting, false, true, false, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, AttemptFailed, TerminationBasisPermanentRejection, TerminationRejectedBeforeStart},
		{"verified local rejection", AttemptStarting, false, false, false, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactNeverDispatched, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, AttemptFailed, TerminationBasisPermanentRejection, TerminationRejectedBeforeStart},
		{"cancellation wins over agent rejection", AttemptStarting, true, true, false, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, AttemptCancelled, TerminationBasisAgentStartBlocked, TerminationCancelledBeforeStart},
		{"cancellation wins over verified local rejection", AttemptStarting, true, false, false, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactNeverDispatched, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, AttemptCancelled, TerminationBasisNeverDispatched, TerminationCancelledBeforeStart},
		{"direct success wins over recovery", AttemptStarting, true, true, false, &AttemptTerminalReport{Basis: TerminationBasisTerminalObservation, Result: &result, Facts: terminalPathFacts(at, TerminationFactTerminalObserved)}, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable), AttemptSucceeded, TerminationBasisTerminalObservation, ""},
		{"execution failure", AttemptRunning, true, true, false, terminalExecutionReport(at, TerminationExecutionFailed), nil, AttemptFailed, TerminationBasisTerminalObservation, TerminationExecutionFailed},
		{"attempt timeout", AttemptRunning, true, true, false, terminalExecutionReport(at, TerminationExecutionTimedOut), nil, AttemptTimedOut, TerminationBasisTerminalObservation, TerminationExecutionTimedOut},
		{"stopped by agent", AttemptRunning, false, true, false, terminalExecutionReport(at, TerminationStoppedByAgent), nil, AttemptCancelled, TerminationBasisTerminalObservation, TerminationStoppedByAgent},
		{"stopped by request", AttemptRunning, true, true, false, terminalExecutionReport(at, TerminationStoppedByRequest), nil, AttemptCancelled, TerminationBasisTerminalObservation, TerminationStoppedByRequest},
		{"record lost after delivery attempted", AttemptStarting, false, true, true, nil, terminalRecovery(at, TerminationFactExecutionRecordLost, TerminationFactNewAdmissionBlocked), AttemptLost, TerminationBasisLostWithDeliveryEvidence, TerminationExecutionLost},
		{"admitted execution lost after retirement", AttemptRunning, true, true, false, nil, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked), AttemptLost, TerminationBasisLostWithDeliveryEvidence, TerminationExecutionLost},
		{"uncertain dispatch lost", AttemptStarting, false, true, false, nil, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable), AttemptLost, TerminationBasisLostWithUncertainDispatch, TerminationExecutionLost},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job, confirmed := terminalPathAttempt(tc.from, tc.cancel, tc.approved, at)
			if tc.positive {
				confirmed.Bindings[0].Transmission = &TransmissionEvidence{Kind: TransmissionAttempted, ObservedAt: at}
			}
			status, termination, err := planAttemptTermination(job, confirmed, confirmed.clone(), AttemptObservation{Terminal: tc.report, Recovery: tc.recovery}, at)
			if err != nil || status != tc.wantStatus || termination == nil || termination.Evidence.Basis != tc.wantBasis || !termination.DecidedAt.Equal(at) {
				t.Fatalf("termination = (%s, %+v, %v), want %s/%s", status, termination, err, tc.wantStatus, tc.wantBasis)
			}
			if tc.wantReason != "" && (termination.Reason == nil || termination.Reason.Kind != tc.wantReason) {
				t.Fatalf("unexpected reason: %+v", termination.Reason)
			}
			if tc.wantReason == "" && (termination.Reason != nil || termination.Result == nil || *termination.Result != "") {
				t.Fatalf("expected successful empty payload: %+v", termination)
			}
			if tc.report != nil && !reflect.DeepEqual(tc.report.Facts, termination.Evidence.Facts) {
				t.Fatalf("termination lost reported facts: %+v", termination.Evidence.Facts)
			}
			confirmed.Status, confirmed.Termination = status, termination
			if err := confirmed.Validate(); err != nil {
				t.Fatalf("invalid attempt candidate: %v", err)
			}
			if err := checkTerminalObservation(confirmed, AttemptObservation{Terminal: tc.report, Recovery: tc.recovery}); err != nil {
				t.Fatalf("identical repeat must preserve the decision: %v", err)
			}
		})
	}
}

func TestPlanAttemptTerminationGuards(t *testing.T) {
	at := initialJobTestInput().At.Add(time.Minute)
	for _, tc := range []struct {
		name      string
		cancel    bool
		approved  bool
		report    *AttemptTerminalReport
		recovery  *AttemptRecoveryEvidence
		inject    bool
		wantError bool
	}{
		{"local cancel without intent", false, false, terminalPathReport(TerminationBasisNeverDispatched, at, TerminationFactNeverDispatched), nil, false, true},
		{"approved cannot be never dispatched", true, true, terminalPathReport(TerminationBasisNeverDispatched, at, TerminationFactNeverDispatched), nil, false, true},
		{"remote block without recorded approval", true, false, terminalPathReport(TerminationBasisAgentStartBlocked, at, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, true, true},
		{"remote permanent refusal without recorded approval", false, false, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactPermanentRejection, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), nil, true, true},
		{"request stop without intent", false, true, terminalExecutionReport(at, TerminationStoppedByRequest), nil, false, true},
		{"permanent refusal without block", false, true, terminalPathReport(TerminationBasisPermanentRejection, at, TerminationFactPermanentRejection, TerminationFactNeverAccepted), nil, false, true},
		{"terminal basis without terminal fact", false, true, &AttemptTerminalReport{Basis: TerminationBasisTerminalObservation, Reason: &TerminationReason{Kind: TerminationExecutionTimedOut}}, nil, false, true},
		{"recovery missing retirement", false, true, nil, terminalRecovery(at, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable), false, false},
		{"recovery missing admission block", false, true, nil, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactExecutionRecordUnrecoverable), false, false},
		{"recovery missing record loss proof", false, true, nil, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked), false, false},
		{"recovery terminal lookup pending", false, true, nil, &AttemptRecoveryEvidence{Facts: terminalPathFacts(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable)}, false, false},
		{"recovery without prior approval", false, false, nil, terminalRecovery(at, TerminationFactAgentRetired, TerminationFactNewAdmissionBlocked, TerminationFactExecutionRecordUnrecoverable), true, true},
		{"partial recovery contains invalid retirement", false, true, nil, terminalRecovery(at, TerminationFactAgentRetired), false, true},
		{"partial recovery contradicts approval", false, true, nil, terminalRecovery(at, TerminationFactNeverDispatched), false, true},
		{"recovery contradicts start block", false, true, nil, terminalRecovery(at, TerminationFactNeverAccepted, TerminationFactNewAdmissionBlocked), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			job, confirmed := terminalPathAttempt(AttemptStarting, tc.cancel, tc.approved, at)
			merged := confirmed.clone()
			if tc.inject {
				merged.Bindings[0].DispatchAuthorizedAt = &at
			}
			if tc.name == "partial recovery contains invalid retirement" {
				tc.recovery.Facts[0].Source.ID = ""
			}
			before := confirmed.clone()
			status, termination, err := planAttemptTermination(job, confirmed, merged, AttemptObservation{Terminal: tc.report, Recovery: tc.recovery}, at)
			if status != "" || termination != nil || (err != nil) != tc.wantError {
				t.Fatalf("termination = (%s, %+v, %v), want no candidate, error %v", status, termination, err, tc.wantError)
			}
			if !reflect.DeepEqual(confirmed, before) {
				t.Fatal("confirmed attempt was modified")
			}
		})
	}
}

func TestCheckTerminalObservationComparison(t *testing.T) {
	at := initialJobTestInput().At.Add(time.Minute)
	job, attempt := terminalPathAttempt(AttemptRunning, false, true, at)
	report := terminalExecutionReport(at, TerminationExecutionFailed)
	report.AgentEndedAt = &at
	report.Reason.Code = "stable-code"
	oldDetail := Payload("canonical value")
	report.Reason.Details = &oldDetail
	status, term, err := planAttemptTermination(job, attempt, attempt.clone(), AttemptObservation{Terminal: report}, at)
	if err != nil {
		t.Fatal(err)
	}
	attempt.Status, attempt.Termination = status, term
	target := terminalComparisonTarget(attempt)
	validEquivalence := TerminalValueEquivalence{
		Target: target, Status: status, ReasonKind: report.Reason.Kind, ReasonCode: report.Reason.Code,
		Confirmed: oldDetail, Reported: "alternate",
	}

	for _, tc := range []struct {
		name   string
		change func(*AttemptTerminalReport)
		err    bool
	}{
		{"same exact values", func(*AttemptTerminalReport) {}, false},
		{"omitted end time", func(r *AttemptTerminalReport) { r.AgentEndedAt = nil }, false},
		{"same instant in another location", func(r *AttemptTerminalReport) {
			r.AgentEndedAt = clonePtrTimeForTermination(at.In(time.FixedZone("offset", 3600)))
		}, false},
		{"conflicting end time", func(r *AttemptTerminalReport) {
			r.AgentEndedAt = clonePtrTimeForTermination(at.Add(time.Second))
			r.Equivalence = &validEquivalence
		}, true},
		{"conflicting reason code", func(r *AttemptTerminalReport) { r.Reason.Code = "changed"; r.Equivalence = &validEquivalence }, true},
		{"conflicting status", func(r *AttemptTerminalReport) {
			r.Reason.Kind = TerminationExecutionTimedOut
			r.Equivalence = &validEquivalence
		}, true},
		{"different opaque representation with semantic proof", func(r *AttemptTerminalReport) {
			r.Reason.Details = clonePtr(&validEquivalence.Reported)
			r.Equivalence = &validEquivalence
		}, false},
		{"different opaque representation without semantic proof", func(r *AttemptTerminalReport) { r.Reason.Details = clonePtr(&validEquivalence.Reported) }, true},
		{"reused comparison after details change", func(r *AttemptTerminalReport) {
			detail := Payload("unrelated")
			r.Reason.Details, r.Equivalence = &detail, &validEquivalence
		}, true},
		{"comparison for another reason kind", func(r *AttemptTerminalReport) {
			proof := validEquivalence
			proof.ReasonKind = TerminationExecutionTimedOut
			r.Reason.Details, r.Equivalence = clonePtr(&proof.Reported), &proof
		}, true},
		{"comparison for another reason code", func(r *AttemptTerminalReport) {
			proof := validEquivalence
			proof.ReasonCode = "another-code"
			r.Reason.Details, r.Equivalence = clonePtr(&proof.Reported), &proof
		}, true},
		{"malformed facts", func(r *AttemptTerminalReport) { r.Facts = nil; r.Equivalence = &validEquivalence }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			before := attempt.clone()
			repeat := *report
			repeat.Reason = clonePtr(report.Reason)
			tc.change(&repeat)
			if err := checkTerminalObservation(attempt, AttemptObservation{Target: target, Terminal: &repeat}); (err != nil) != tc.err {
				t.Fatalf("comparison = %v, want error %v", err, tc.err)
			}
			if !reflect.DeepEqual(attempt, before) {
				t.Fatal("comparison modified confirmed termination")
			}
		})
	}
	report.Reason.Code = "original input modified"
	*report.Reason.Details = "changed detail"
	report.Facts[0].Kind = TerminationFactNeverAccepted
	if term.Reason.Code != "stable-code" || *term.Reason.Details != "canonical value" || term.Evidence.Facts[0].Kind != TerminationFactTerminalObserved {
		t.Fatal("termination candidate aliases mutable input")
	}
	if err := checkTerminalObservation(attempt, AttemptObservation{Terminal: terminalExecutionReport(at, TerminationExecutionTimedOut)}); err == nil || strings.Contains(err.Error(), "canonical value") {
		t.Fatalf("expected redacted conflict, got %v", err)
	}
}

func TestTerminalComparisonMustBindBothValues(t *testing.T) {
	record := jobCommandFixture(t, JobSucceeded, AttemptSucceeded)
	confirmed, _ := record.CurrentAttempt()
	acceptedAt := confirmed.UpdatedAt
	confirmed.Bindings[0].Admission = &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: acceptedAt, AcceptedAt: &acceptedAt}
	record = NewJobRecord(record.Job(), []Attempt{confirmed}, record.Events())
	target := terminalComparisonTarget(confirmed)
	report := &AttemptTerminalReport{
		Basis: confirmed.Termination.Evidence.Basis, Facts: confirmed.Termination.Evidence.Facts,
	}
	obs := AttemptObservation{Target: target, Terminal: report}
	proof := TerminalValueEquivalence{
		Target: target, Status: AttemptSucceeded, Confirmed: *confirmed.Termination.Result, Reported: "equivalent-result",
	}
	for _, tc := range []struct {
		name   string
		result Payload
		proof  *TerminalValueEquivalence
		change func(*TerminalValueEquivalence)
		err    bool
	}{
		{"exact result without comparison", proof.Confirmed, nil, nil, false},
		{"equivalent result", proof.Reported, &proof, nil, false},
		{"different result without comparison", proof.Reported, nil, nil, true},
		{"comparison from an earlier confirmed value", proof.Reported, &proof, func(p *TerminalValueEquivalence) { p.Confirmed = "old-value" }, true},
		{"comparison reused after report changes", "unrelated-result", &proof, nil, true},
		{"comparison from another attempt", proof.Reported, &proof, func(p *TerminalValueEquivalence) { p.Target.AttemptID = "old-attempt" }, true},
		{"comparison from another revision on the same agent", proof.Reported, &proof, func(p *TerminalValueEquivalence) { p.Target.BindingRevision++ }, true},
		{"comparison from another status", proof.Reported, &proof, func(p *TerminalValueEquivalence) { p.Status = AttemptFailed }, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			report.Result, report.Equivalence = &tc.result, clonePtr(tc.proof)
			if tc.change != nil {
				tc.change(report.Equivalence)
			}
			job, attempt, effect, err := record.PlanAttemptObservation(obs, RetryAssessment{}, time.Time{})
			if (err != nil) != tc.err || effect != ObservationUnchanged || attempt.ID != "" {
				t.Fatalf("comparison = (%s, %v, %v), want unchanged, error %v", attempt.ID, effect, err, tc.err)
			}
			if err == nil && !reflect.DeepEqual(job, record.Job()) {
				t.Fatal("identical report changed the job")
			}
			if got, _ := record.CurrentAttempt(); !reflect.DeepEqual(got, confirmed) {
				t.Fatal("comparison modified confirmed termination")
			}
		})
	}
	t.Run("equivalence does not override a conflicting acceptance time", func(t *testing.T) {
		report.Result, report.Equivalence = &proof.Reported, &proof
		obs.Admission = &AdmissionEvidence{
			Kind: AdmissionAccepted, ObservedAt: acceptedAt, AcceptedAt: clonePtrTimeForTermination(acceptedAt.Add(time.Second)),
		}
		if _, _, _, err := record.PlanAttemptObservation(obs, RetryAssessment{}, time.Time{}); err == nil {
			t.Fatal("equivalent result concealed a conflicting acceptance time")
		}
		if got, _ := record.CurrentAttempt(); !reflect.DeepEqual(got, confirmed) {
			t.Fatal("conflicting observation modified the confirmed attempt")
		}
	})
}

func TestTerminalComparisonPreservesNilAndEmptyDetails(t *testing.T) {
	empty := Payload("")
	withDetails := AttemptTermination{Reason: &TerminationReason{Kind: TerminationExecutionFailed, Details: &empty}}
	withoutDetails := AttemptTermination{Reason: &TerminationReason{Kind: TerminationExecutionFailed}}
	proof := TerminalValueEquivalence{Status: AttemptFailed, ReasonKind: TerminationExecutionFailed}
	if sameTerminalValues(AttemptBindingRef{}, AttemptFailed, withDetails, withoutDetails, &proof) ||
		sameTerminalValues(AttemptBindingRef{}, AttemptFailed, withoutDetails, withDetails, &proof) {
		t.Fatal("comparison must distinguish absent details from an empty payload")
	}
	if !sameTerminalValues(AttemptBindingRef{}, AttemptFailed, withDetails, withDetails, nil) ||
		!sameTerminalValues(AttemptBindingRef{}, AttemptFailed, withoutDetails, withoutDetails, nil) {
		t.Fatal("exact details should compare equal without a semantic decision")
	}
}

func terminalComparisonTarget(a Attempt) AttemptBindingRef {
	b := terminationBinding(a)
	return AttemptBindingRef{
		AttemptRef:      AttemptRef{JobID: a.JobID, AttemptID: a.ID, Generation: a.Generation},
		BindingRevision: b.Revision,
		AgentInstanceID: b.AgentInstanceID,
	}
}

func terminalPathAttempt(status AttemptStatus, cancel, approved bool, at time.Time) (Job, Attempt) {
	job := Job{ID: "job", Status: JobQueued}
	if cancel {
		job.Status, job.CancelRequestedAt = JobCancelling, &at
	}
	attempt := Attempt{ID: "attempt", JobID: job.ID, Generation: 1, Status: status, CreatedAt: at, UpdatedAt: at}
	if status != AttemptCreated {
		binding := AttemptBinding{Revision: 1, AgentInstanceID: "agent-a", IntentRecordedAt: at}
		if approved {
			binding.DispatchAuthorizedAt = &at
		}
		if status == AttemptRunning {
			binding.Admission = &AdmissionEvidence{Kind: AdmissionAccepted, ObservedAt: at, AcceptedAt: &at}
		}
		attempt.Bindings = []AttemptBinding{binding}
	}
	return job, attempt
}

func terminalPathFacts(at time.Time, kinds ...TerminationFactKind) []TerminationFact {
	facts := make([]TerminationFact, 0, len(kinds))
	for _, kind := range kinds {
		source := TerminationSource{Kind: TerminationSourceAgent, ID: "agent-a"}
		switch kind {
		case TerminationFactNeverDispatched:
			source = TerminationSource{Kind: TerminationSourceManager}
		case TerminationFactAgentRetired, TerminationFactExecutionRecordLost, TerminationFactExecutionRecordUnrecoverable:
			source = TerminationSource{Kind: TerminationSourceOperator, ID: "operator-a"}
		}
		facts = append(facts, TerminationFact{Kind: kind, Source: source, ConfirmedAt: at})
	}
	return facts
}

func terminalPathReport(basis TerminationBasis, at time.Time, kinds ...TerminationFactKind) *AttemptTerminalReport {
	return &AttemptTerminalReport{Basis: basis, Facts: terminalPathFacts(at, kinds...)}
}

func terminalExecutionReport(at time.Time, kind TerminationReasonKind) *AttemptTerminalReport {
	report := terminalPathReport(TerminationBasisTerminalObservation, at, TerminationFactTerminalObserved)
	report.Reason = &TerminationReason{Kind: kind}
	return report
}

func terminalRecovery(at time.Time, kinds ...TerminationFactKind) *AttemptRecoveryEvidence {
	return &AttemptRecoveryEvidence{Facts: terminalPathFacts(at, kinds...), TerminalUnavailable: true}
}

func clonePtrTimeForTermination(at time.Time) *time.Time { return &at }
