package domain

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestAttemptTransitionPairs(t *testing.T) {
	statuses := []AttemptStatus{AttemptCreated, AttemptStarting, AttemptRunning, AttemptSucceeded, AttemptFailed, AttemptTimedOut, AttemptCancelled, AttemptLost}
	want := map[[2]AttemptStatus]bool{
		{AttemptCreated, AttemptStarting}: true, {AttemptCreated, AttemptCancelled}: true,
		{AttemptStarting, AttemptRunning}:   true,
		{AttemptStarting, AttemptSucceeded}: true, {AttemptRunning, AttemptSucceeded}: true,
		{AttemptStarting, AttemptFailed}: true, {AttemptRunning, AttemptFailed}: true,
		{AttemptStarting, AttemptTimedOut}: true, {AttemptRunning, AttemptTimedOut}: true,
		{AttemptStarting, AttemptCancelled}: true, {AttemptRunning, AttemptCancelled}: true,
		{AttemptStarting, AttemptLost}: true, {AttemptRunning, AttemptLost}: true,
	}
	for _, from := range statuses {
		for _, to := range statuses {
			if expected := want[[2]AttemptStatus{from, to}]; allowsAttemptTransition(from, to) != expected {
				t.Errorf("allowsAttemptTransition(%s, %s) should be %t", from, to, expected)
			}
		}
	}
}

func TestPlanAttemptIntent(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptCreated)
	before, _ := base.CurrentAttempt()
	ref := AttemptRef{JobID: before.JobID, AttemptID: before.ID, Generation: before.Generation}
	at := before.UpdatedAt.Add(time.Second)
	next, err := base.PlanAttemptIntent(ref, "agent-a", at)
	if err != nil {
		t.Fatal(err)
	}
	binding, ok := next.CurrentBinding()
	want := AttemptBinding{Revision: 1, AgentInstanceID: "agent-a", IntentRecordedAt: at}
	if next.Status != AttemptStarting || !next.UpdatedAt.Equal(at) || !next.CreatedAt.Equal(before.CreatedAt) ||
		next.ID != ref.AttemptID || next.JobID != ref.JobID || next.Generation != ref.Generation || !ok ||
		!reflect.DeepEqual(binding, want) || next.Termination != nil {
		t.Fatalf("unexpected intent candidate: %+v, binding %+v", next, binding)
	}
	withAttemptChange(t, base, next, EventAttemptStatusChanged, "intent", 1)
	for _, tt := range []struct {
		name   string
		job    JobStatus
		status AttemptStatus
		ref    AttemptRef
		target AgentInstanceID
		at     time.Time
	}{
		{"other job", JobQueued, AttemptCreated, AttemptRef{"elsewhere", ref.AttemptID, ref.Generation}, "agent-a", at},
		{"other attempt", JobQueued, AttemptCreated, AttemptRef{ref.JobID, "elsewhere", ref.Generation}, "agent-a", at},
		{"future generation", JobQueued, AttemptCreated, AttemptRef{ref.JobID, ref.AttemptID, ref.Generation + 1}, "agent-a", at},
		{"no target", JobQueued, AttemptCreated, ref, "", at},
		{"no time", JobQueued, AttemptCreated, ref, "agent-a", time.Time{}},
		{"already bound", JobQueued, AttemptStarting, ref, "agent-a", at},
		{"already cancelling", JobCancelling, AttemptCreated, ref, "agent-a", at},
	} {
		t.Run(tt.name, func(t *testing.T) {
			record := jobCommandFixture(t, tt.job, tt.status)
			unchanged := record.Attempts()
			if invalidCandidate, err := record.PlanAttemptIntent(tt.ref, tt.target, tt.at); err == nil || !reflect.DeepEqual(invalidCandidate, Attempt{}) {
				t.Fatalf("expected no candidate, got %+v, %v", invalidCandidate, err)
			}
			if !reflect.DeepEqual(unchanged, record.Attempts()) {
				t.Fatal("invalid intent mutated the snapshot")
			}
		})
	}
	next.Bindings[0].Revision = 5
	if got, _ := base.CurrentAttempt(); !reflect.DeepEqual(got, before) {
		t.Fatal("candidate or command changed the original attempt")
	}
}

func TestPlanAttemptReselection(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptStarting)
	original, _ := base.CurrentAttempt()
	runRef := RunRef("preserved unconfirmed reference")
	original.Bindings[0].RunRef = &runRef
	base = NewJobRecord(base.Job(), []Attempt{original}, base.Events())
	first := attemptCommandBindingRef(original)
	at := original.UpdatedAt.Add(time.Second)
	proof := nonDispatchProof(first, TerminationSource{Kind: TerminationSourceManager}, at)
	second, err := base.PlanAttemptReselection(first, "agent-2", proof, at)
	if err != nil {
		t.Fatal(err)
	}
	withSecond := withAttemptChange(t, base, second, EventAttemptBindingReselected, "reselect-2", 2)
	secondRef := attemptCommandBindingRef(second)
	thirdAt := at.Add(time.Second)
	third, err := withSecond.PlanAttemptReselection(secondRef, first.AgentInstanceID, nonDispatchProof(secondRef, proof.Fact.Source, thirdAt), thirdAt)
	if err != nil {
		t.Fatal(err)
	}
	if third.ID != original.ID || third.Generation != original.Generation || third.Status != AttemptStarting ||
		len(third.Bindings) != 3 || third.Bindings[2].Revision != 3 || third.Bindings[2].AgentInstanceID != first.AgentInstanceID ||
		!reflect.DeepEqual(third.Bindings[:2], second.Bindings) || !reflect.DeepEqual(third.Bindings[0], original.Bindings[0]) {
		t.Fatalf("unexpected reselection history: %+v", third)
	}
	withThird := withAttemptChange(t, withSecond, third, EventAttemptBindingReselected, "reselect-3", 3)
	if _, _, err := withThird.PlanAttemptDispatchAuthorization(first, at); err == nil {
		t.Fatal("same instance accepted authorization from an old binding")
	}
	*third.Bindings[0].RunRef = "overwritten"
	if got, _ := withSecond.CurrentAttempt(); !reflect.DeepEqual(got, second) {
		t.Fatal("returned reselection history aliases the snapshot")
	}

	for _, tt := range []struct {
		name     string
		revision BindingRevision
		want     BindingRevision
	}{
		{"historical gap", 5, 6},
		{"last available", math.MaxUint64 - 1, math.MaxUint64},
		{"exhausted", math.MaxUint64, 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			gapped := second.clone()
			gapped.Bindings[1].Revision = tt.revision
			record := NewJobRecord(base.Job(), []Attempt{gapped}, base.Events())
			ref := attemptCommandBindingRef(gapped)
			candidate, err := record.PlanAttemptReselection(ref, "agent-3", nonDispatchProof(ref, proof.Fact.Source, at), at)
			if tt.want == 0 {
				if err == nil || !reflect.DeepEqual(candidate, Attempt{}) {
					t.Fatalf("exhausted revision produced a candidate: %+v, %v", candidate, err)
				}
				return
			}
			if err != nil || candidate.Bindings[2].Revision != tt.want {
				t.Fatalf("expected revision %d, got %+v, %v", tt.want, candidate, err)
			}
		})
	}
	for _, fact := range []TerminationFact{
		{},
		{Kind: TerminationFactNeverAccepted, Source: proof.Fact.Source, ConfirmedAt: at},
		{Kind: TerminationFactNeverDispatched, Source: proof.Fact.Source},
		{Kind: TerminationFactNeverDispatched, Source: TerminationSource{Kind: TerminationSourceAgent, ID: "another-agent"}, ConfirmedAt: at},
		{Kind: TerminationFactNeverDispatched, Source: TerminationSource{Kind: TerminationSourceOperator}, ConfirmedAt: at},
	} {
		if _, err := base.PlanAttemptReselection(first, "agent-2", AttemptReselectionProof{Target: first, Fact: fact}, at); err == nil {
			t.Fatal("reselection accepted invalid or incomplete proof")
		}
	}
	for _, tc := range []struct {
		name, expected string
		target         AgentInstanceID
		at             time.Time
	}{
		{"missing new target", "INV-01 NewTarget:", "", at},
		{"missing reselection time", "INV-13 At:", "agent-2", time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			candidate, err := base.PlanAttemptReselection(first, tc.target, proof, tc.at)
			if err == nil || !strings.Contains(err.Error(), tc.expected) || !reflect.DeepEqual(candidate, Attempt{}) {
				t.Fatalf("PlanAttemptReselection() = (%+v, %v), want empty candidate and %s", candidate, err, tc.expected)
			}
			if current, _ := base.CurrentAttempt(); !reflect.DeepEqual(current, original) {
				t.Fatal("rejected reselection changed the original binding")
			}
		})
	}
}

func TestAttemptBindingCommandsRequireStartingAttempt(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptCreated)
	before := NewJobRecord(base.Job(), base.Attempts(), base.Events())
	current, _ := base.CurrentAttempt()
	ref := AttemptBindingRef{
		AttemptRef:      AttemptRef{JobID: current.JobID, AttemptID: current.ID, Generation: current.Generation},
		BindingRevision: 1,
		AgentInstanceID: "agent-1",
	}
	at := current.UpdatedAt.Add(time.Second)
	if err := base.CheckStartEligibility(current.ID, current.Generation); err != nil {
		t.Fatalf("created attempt should be eligible for initial intent: %v", err)
	}
	want := "INV-17 CurrentAttempt.Status:"
	candidate, changed, err := base.PlanAttemptDispatchAuthorization(ref, at)
	if err == nil || !strings.Contains(err.Error(), want) || changed || !reflect.DeepEqual(candidate, Attempt{}) {
		t.Fatalf("PlanAttemptDispatchAuthorization() = (%+v, %t, %v), want rejection before intent", candidate, changed, err)
	}
	proof := nonDispatchProof(ref, TerminationSource{Kind: TerminationSourceManager}, at)
	candidate, err = base.PlanAttemptReselection(ref, "agent-2", proof, at)
	if err == nil || !strings.Contains(err.Error(), want) || !reflect.DeepEqual(candidate, Attempt{}) {
		t.Fatalf("PlanAttemptReselection() = (%+v, %v), want rejection before intent", candidate, err)
	}
	replay := RedispatchAssessment{Target: ref, Execution: base.Job().Execution, SafeToReplay: true}
	if err := base.CheckAttemptRedispatch(ref, replay); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("CheckAttemptRedispatch() = %v, want rejection before intent", err)
	}
	if !reflect.DeepEqual(base, before) {
		t.Fatal("binding commands changed the record before intent")
	}
}

func TestPlanAttemptDispatchAuthorizationAndRedispatch(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptStarting)
	before, _ := base.CurrentAttempt()
	ref := attemptCommandBindingRef(before)
	at := before.UpdatedAt.Add(time.Second)
	replay := RedispatchAssessment{Target: ref, Execution: base.Job().Execution, SafeToReplay: true}
	if err := base.CheckAttemptRedispatch(ref, replay); err == nil {
		t.Fatal("redispatch allowed without a recorded authorization")
	}
	if _, changed, err := base.PlanAttemptDispatchAuthorization(ref, time.Time{}); err == nil || changed {
		t.Fatalf("authorization without a time: changed=%t, error=%v", changed, err)
	}
	approved, changed, err := base.PlanAttemptDispatchAuthorization(ref, at)
	if err != nil || !changed {
		t.Fatalf("authorization: changed=%t, error=%v", changed, err)
	}
	binding := approved.Bindings[0]
	if binding.DispatchAuthorizedAt == nil || !binding.DispatchAuthorizedAt.Equal(at) ||
		binding.Transmission != nil || binding.Admission != nil || binding.RunRef != nil ||
		approved.Status != AttemptStarting || !approved.UpdatedAt.Equal(at) || !binding.IntentRecordedAt.Equal(before.Bindings[0].IntentRecordedAt) {
		t.Fatalf("unexpected authorized attempt: %+v", approved)
	}
	record := withAttemptChange(t, base, approved, EventAttemptDispatchAuthorized, "authorization", 1)
	repeated, changed, err := record.PlanAttemptDispatchAuthorization(ref, time.Time{})
	if err != nil || changed || !reflect.DeepEqual(repeated, approved) {
		t.Fatalf("repeated approval: %+v, changed=%t, error=%v", repeated, changed, err)
	}
	*repeated.Bindings[0].DispatchAuthorizedAt = time.Time{}
	if err := record.CheckAttemptRedispatch(ref, replay); err != nil {
		t.Fatalf("verified redispatch was denied: %v", err)
	}
	for _, tt := range []struct {
		name   string
		change func(*RedispatchAssessment)
	}{
		{"no verification", func(a *RedispatchAssessment) { a.SafeToReplay = false }},
		{"different revision", func(a *RedispatchAssessment) { a.Target.BindingRevision++ }},
		{"different instance", func(a *RedispatchAssessment) { a.Target.AgentInstanceID = "elsewhere" }},
		{"different input", func(a *RedispatchAssessment) { a.Execution.Params = "different" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			invalid := replay
			tt.change(&invalid)
			if err := record.CheckAttemptRedispatch(ref, invalid); err == nil {
				t.Fatal("redispatch accepted an incompatible assessment")
			}
		})
	}
	proof := nonDispatchProof(ref, TerminationSource{Kind: TerminationSourceManager}, at)
	if _, err := record.PlanAttemptReselection(ref, "agent-2", proof, at); err == nil {
		t.Fatal("an existing authorization was treated as unambiguous non-dispatch")
	}
	job, changed, err := record.PlanCancelRequest(at)
	if err != nil || !changed {
		t.Fatalf("cannot prepare cancelling snapshot: %v", err)
	}
	cancelling := NewJobRecord(job, record.Attempts(), record.Events())
	if _, _, err := cancelling.PlanAttemptDispatchAuthorization(ref, at); err == nil {
		t.Fatal("cancelling job allowed a dispatch approval")
	}
	if _, err := cancelling.PlanAttemptReselection(ref, "agent-2", proof, at); err == nil {
		t.Fatal("cancelling job allowed a binding reselection")
	}
	if err := cancelling.CheckAttemptRedispatch(ref, replay); err == nil {
		t.Fatal("cancelling job allowed redispatch")
	}
	running := jobCommandFixture(t, JobRunning, AttemptRunning)
	if err := running.CheckAttemptRedispatch(ref, replay); err == nil {
		t.Fatal("an admitted attempt allowed redispatch")
	}
	if got, _ := record.CurrentAttempt(); !reflect.DeepEqual(got, approved) {
		t.Fatal("valid or invalid replay commands changed the authorized snapshot")
	}
	if got, _ := base.CurrentAttempt(); !reflect.DeepEqual(got, before) {
		t.Fatal("authorization mutated the original attempt")
	}
}

func TestPlanAttemptReselectionRejectsProofFromPriorBinding(t *testing.T) {
	for _, source := range []TerminationSource{
		{Kind: TerminationSourceManager},
		{Kind: TerminationSourceOperator, ID: "operator-1"},
	} {
		t.Run(string(source.Kind), func(t *testing.T) {
			base := jobCommandFixture(t, JobQueued, AttemptStarting)
			original, _ := base.CurrentAttempt()
			first := attemptCommandBindingRef(original)
			at := original.UpdatedAt.Add(time.Second)
			proof := nonDispatchProof(first, source, at)
			second, err := base.PlanAttemptReselection(first, "agent-2", proof, at)
			if err != nil {
				t.Fatal(err)
			}
			withSecond := withAttemptChange(t, base, second, EventAttemptBindingReselected, "reselect-2", 2)
			secondRef := attemptCommandBindingRef(second)
			assertProofRejected(t, withSecond, secondRef, proof, at)

			at = at.Add(time.Second)
			third, err := withSecond.PlanAttemptReselection(secondRef, first.AgentInstanceID, nonDispatchProof(secondRef, source, at), at)
			if err != nil {
				t.Fatal(err)
			}
			withThird := withAttemptChange(t, withSecond, third, EventAttemptBindingReselected, "reselect-3", 3)
			thirdRef := attemptCommandBindingRef(third)
			assertProofRejected(t, withThird, thirdRef, proof, at)
			at = at.Add(time.Second)
			if _, err := withThird.PlanAttemptReselection(thirdRef, "agent-3", nonDispatchProof(thirdRef, source, at), at); err != nil {
				t.Fatalf("fresh proof rejected after same-instance reselection: %v", err)
			}
		})
	}
}

func TestPlanAttemptReselectionRejectsMismatchedProofIdentity(t *testing.T) {
	base := jobCommandFixture(t, JobQueued, AttemptStarting)
	current, _ := base.CurrentAttempt()
	ref := attemptCommandBindingRef(current)
	at := current.UpdatedAt.Add(time.Second)
	for _, tt := range []struct {
		name   string
		change func(*AttemptBindingRef)
	}{
		{"job", func(r *AttemptBindingRef) { r.JobID = "different-job" }},
		{"attempt", func(r *AttemptBindingRef) { r.AttemptID = "different-attempt" }},
		{"generation", func(r *AttemptBindingRef) { r.Generation++ }},
		{"revision", func(r *AttemptBindingRef) { r.BindingRevision++ }},
		{"instance", func(r *AttemptBindingRef) { r.AgentInstanceID = "different-agent" }},
	} {
		t.Run(tt.name, func(t *testing.T) {
			proof := nonDispatchProof(ref, TerminationSource{Kind: TerminationSourceManager}, at)
			tt.change(&proof.Target)
			assertProofRejected(t, base, ref, proof, at)
		})
	}
}

func assertProofRejected(t *testing.T, record JobRecord, ref AttemptBindingRef, proof AttemptReselectionProof, at time.Time) {
	t.Helper()
	before := NewJobRecord(record.Job(), record.Attempts(), record.Events())
	candidate, err := record.PlanAttemptReselection(ref, "agent-3", proof, at)
	if err == nil || !reflect.DeepEqual(candidate, Attempt{}) {
		t.Fatalf("stale or mismatched proof produced a candidate: %+v, %v", candidate, err)
	}
	if !reflect.DeepEqual(record, before) {
		t.Fatal("rejected proof changed the record")
	}
}

func nonDispatchProof(ref AttemptBindingRef, source TerminationSource, at time.Time) AttemptReselectionProof {
	return AttemptReselectionProof{Target: ref,
		Fact: TerminationFact{Kind: TerminationFactNeverDispatched, Source: source, ConfirmedAt: at}}
}

func attemptCommandBindingRef(attempt Attempt) AttemptBindingRef {
	binding := attempt.Bindings[len(attempt.Bindings)-1]
	return AttemptBindingRef{AttemptRef: AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation},
		BindingRevision: binding.Revision, AgentInstanceID: binding.AgentInstanceID}
}

func withAttemptChange(t *testing.T, base JobRecord, candidate Attempt, kind EventKind, id EventID, revision BindingRevision) JobRecord {
	t.Helper()
	attempts := base.Attempts()
	for i := range attempts {
		if attempts[i].ID == candidate.ID {
			attempts[i] = candidate
			break
		}
	}
	event := Event{ID: id, JobID: candidate.JobID, AttemptID: &candidate.ID, Kind: kind,
		JobStatus: base.Job().Status, AttemptStatus: candidate.Status, BindingRevision: revision, RecordedAt: candidate.UpdatedAt}
	record := NewJobRecord(base.Job(), attempts, append(base.Events(), event))
	if err := record.Validate(); err != nil {
		t.Fatalf("assembled attempt candidate is invalid: %v", err)
	}
	return record
}
