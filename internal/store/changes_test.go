//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestStoreChangesFollowDomainStateMachine(t *testing.T) {
	initial := modelRecord(t, "job-a", "attempt-a", "created")
	at := initial.Job().CreatedAt.UTC().Add(time.Second)
	ref := domain.AttemptRef{JobID: "job-a", AttemptID: "attempt-a", Generation: 1}
	first := domain.AttemptBindingRef{AttemptRef: ref, BindingRevision: 1, AgentInstanceID: "agent-first"}
	second := domain.AttemptBindingRef{AttemptRef: ref, BindingRevision: 2, AgentInstanceID: "agent-second"}
	proof := domain.AttemptReselectionProof{Target: first, Fact: domain.TerminationFact{
		Kind: domain.TerminationFactNeverDispatched, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
		ConfirmedAt: at,
	}}
	reason := domain.TerminationReason{Kind: domain.TerminationExecutionFailed, Code: "execution-failed"}
	verdict := domain.RetryAssessment{
		Decision: domain.RetryAllowed, PolicyVersion: initial.Job().RetryPolicy.Version, JobID: ref.JobID,
		AttemptID: ref.AttemptID, Generation: ref.Generation, Status: domain.AttemptFailed, Reason: reason,
	}
	failed := domain.AttemptObservation{Target: second, Terminal: &domain.AttemptTerminalReport{
		Basis: domain.TerminationBasisTerminalObservation, Reason: &reason,
		Facts: []domain.TerminationFact{{
			Kind: domain.TerminationFactTerminalObserved, Source: domain.TerminationSource{Kind: domain.TerminationSourceAgent, ID: "agent-second"},
			ConfirmedAt: at,
		}},
	}}
	accepted := domain.AttemptObservation{Target: second, Admission: &domain.AdmissionEvidence{
		Kind: domain.AdmissionAccepted, ObservedAt: at,
	}}
	execution := initial.Job().Execution
	fixedPolicy := initial.Job().RetryPolicy
	s, path := changesOpen(t, initial)
	for i, step := range []struct {
		name    string
		submit  changesSubmission
		status  domain.JobStatus
		attempt domain.AttemptStatus
		events  []domain.EventKind
	}{
		{"intent", changesSubmit(attemptIntentCommand{ref: ref, target: first.AgentInstanceID, at: at, eventIDs: []domain.EventID{"intent"}}, (*Store).attemptIntent),
			domain.JobQueued, domain.AttemptStarting, []domain.EventKind{domain.EventAttemptStatusChanged}},
		{"reselect", changesSubmit(attemptReselectionCommand{ref: first, newTarget: second.AgentInstanceID, proof: proof, at: at, eventIDs: []domain.EventID{"reselect"}}, (*Store).attemptReselection),
			domain.JobQueued, domain.AttemptStarting, []domain.EventKind{domain.EventAttemptBindingReselected}},
		{"authorize", changesSubmit(attemptDispatchAuthorizationCommand{ref: second, at: at, eventIDs: []domain.EventID{"authorize"}}, (*Store).attemptDispatchAuthorization),
			domain.JobQueued, domain.AttemptStarting, []domain.EventKind{domain.EventAttemptDispatchAuthorized}},
		{"accept", changesSubmit(attemptObservationCommand{observation: accepted, at: at, eventIDs: []domain.EventID{"attempt-running", "job-running"}}, (*Store).attemptObservation),
			domain.JobRunning, domain.AttemptRunning, []domain.EventKind{domain.EventAttemptStatusChanged, domain.EventJobStatusChanged}},
		{"fail", changesSubmit(attemptObservationCommand{observation: failed, retry: verdict, at: at, eventIDs: []domain.EventID{"attempt-failed", "job-waiting"}}, (*Store).attemptObservation),
			domain.JobRetryWait, domain.AttemptFailed, []domain.EventKind{domain.EventAttemptStatusChanged, domain.EventJobStatusChanged}},
		{"retry", changesSubmit(retryCommand{jobID: ref.JobID, expectedAttemptID: ref.AttemptID, expectedGeneration: ref.Generation, newAttemptID: "attempt-second",
			retry: verdict, at: at.Add(time.Second), eventIDs: []domain.EventID{"attempt-second-created", "job-queued"}}, (*Store).retry),
			domain.JobQueued, domain.AttemptCreated, []domain.EventKind{domain.EventAttemptCreated, domain.EventJobStatusChanged}},
	} {
		t.Run(step.name, func(t *testing.T) {
			before := changesState(t, path)
			token := changesToken(t, before, step.name, step.submit.input)
			result, err := step.submit.run(s, token)
			changesRequireCommitted(t, result, err, token, ref.JobID)
			mem := s.snapshot.records[0]
			persisted := changesState(t, path)
			if persisted.revision != uint64(i+1) || !reflect.DeepEqual(persisted, *s.snapshot) {
				t.Fatalf("successful operation disk or memory revision differs, disk=%d memory=%d", persisted.revision, s.snapshot.revision)
			}
			current, ok := mem.CurrentAttempt()
			if !ok || mem.Job().Status != step.status || current.Status != step.attempt {
				t.Fatalf("job=%s attempt=%s present=%t, want %s/%s", mem.Job().Status, current.Status, ok, step.status, step.attempt)
			}
			if mem.Job().Execution != execution || mem.Job().RetryPolicy != fixedPolicy {
				t.Fatal("change replaced the fixed execution spec or retry policy")
			}
			oldEvents, events := before.records[0].Events(), mem.Events()
			if len(events) != len(oldEvents)+len(step.events) || !reflect.DeepEqual(oldEvents, events[:len(oldEvents)]) {
				t.Fatal("change rewrote event history or added the wrong number of events")
			}
			for j, kind := range step.events {
				if events[len(oldEvents)+j].Kind != kind {
					t.Fatalf("event %d kind: got %v, want %v", j, events[len(oldEvents)+j].Kind, kind)
				}
			}
			if step.name == "retry" &&
				(current.Generation != 2 || current.ID != "attempt-second" ||
					!reflect.DeepEqual(mem.Attempts()[:1], before.records[0].Attempts())) {
				t.Fatal("retry did not preserve the previous attempt and advance exactly one generation")
			}
			if step.name == "accept" && (len(current.Bindings) != 2 ||
				current.Bindings[0].Revision != 1 || current.Bindings[0].DispatchAuthorizedAt != nil ||
				current.Bindings[1].Revision != 2 || current.Bindings[1].DispatchAuthorizedAt == nil ||
				current.Bindings[1].Admission == nil) {
				t.Fatal("attempt lost its prior binding or durable dispatch authorization")
			}
		})
	}

	t.Run("request then complete cancellation from a terminal retry-wait attempt", func(t *testing.T) {
		// Reconstruct the alternative path independently from the original record.
		authorized, binding := modelAuthorizeAttempt(t, initial, at, "cancel", false)
		failed.Target = binding
		failed.Terminal.Facts[0].Source.ID = string(binding.AgentInstanceID)
		waiting, _, err := authorized.WithAttemptObservation(failed, verdict, at, "cancel-failed", "cancel-wait")
		if err != nil {
			t.Fatalf("prepare retry-wait control: %v", err)
		}
		s, path := changesOpen(t, waiting)
		request := cancelRequestCommand{jobID: ref.JobID, at: at, eventIDs: []domain.EventID{"request"}}
		token := changesToken(t, *s.snapshot, "request", request)
		result, err := s.cancelRequest(token, request)
		changesRequireCommitted(t, result, err, token, ref.JobID)
		cancelling := changesState(t, path).records[0]
		if cancelling.Job().Status != domain.JobCancelling || cancelling.Job().RetrySchedule != nil ||
			cancelling.Job().CancelRequestedAt == nil {
			t.Fatal("cancel request did not record intent and clear the retry schedule")
		}
		complete := cancelCompletionCommand{jobID: ref.JobID, at: at, eventIDs: []domain.EventID{"complete"}}
		token = changesToken(t, *s.snapshot, "complete", complete)
		result, err = s.cancelCompletion(token, complete)
		changesRequireCommitted(t, result, err, token, ref.JobID)
		cancelled := changesState(t, path).records[0]
		if cancelled.Job().Status != domain.JobCancelled || !reflect.DeepEqual(cancelling.Attempts(), cancelled.Attempts()) {
			t.Fatal("cancellation completion did not preserve the terminal attempt")
		}
	})
}

func TestStoreChangesRejectDomainViolationsWithoutPublishing(t *testing.T) {
	initial := modelRecord(t, "job-a", "attempt-a", "created")
	at := initial.Job().CreatedAt.UTC().Add(time.Second)
	ref := domain.AttemptRef{JobID: "job-a", AttemptID: "attempt-a", Generation: 1}
	binding := domain.AttemptBindingRef{AttemptRef: ref, BindingRevision: 1, AgentInstanceID: "agent-a"}
	badRef, staleBinding := ref, binding
	badRef.Generation++
	staleBinding.BindingRevision++
	proof := domain.AttemptReselectionProof{Target: binding, Fact: domain.TerminationFact{
		Kind: domain.TerminationFactNeverDispatched, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager}, ConfirmedAt: at,
	}}
	started, err := initial.WithAttemptIntent(ref, binding.AgentInstanceID, at, "intent")
	if err != nil {
		t.Fatal(err)
	}
	authorized, binding := modelAuthorizeAttempt(t, initial, at, "authorized", false)
	for _, tc := range []struct {
		name   string
		source domain.JobRecord
		bad    changesSubmission
		guard  string
	}{
		{"intent with the wrong generation", initial,
			changesSubmit(attemptIntentCommand{ref: badRef, target: "agent-a", at: at, eventIDs: []domain.EventID{"intent"}}, (*Store).attemptIntent), "INV-17"},
		{"reselection of a stale binding", started,
			changesSubmit(attemptReselectionCommand{ref: staleBinding, newTarget: "agent-b", proof: proof, at: at, eventIDs: []domain.EventID{"reselect"}}, (*Store).attemptReselection), "INV-17"},
		{"authorization of a stale binding", started,
			changesSubmit(attemptDispatchAuthorizationCommand{ref: staleBinding, at: at, eventIDs: []domain.EventID{"authorize"}}, (*Store).attemptDispatchAuthorization), "INV-17"},
		{"observation without prior authorization", started,
			changesSubmit(attemptObservationCommand{observation: domain.AttemptObservation{Target: binding, Admission: &domain.AdmissionEvidence{Kind: domain.AdmissionAccepted, ObservedAt: at}},
				at: at, eventIDs: []domain.EventID{"attempt-running", "job-running"}}, (*Store).attemptObservation), "INV-17"},
		{"cancellation request without a needed Event ID", initial,
			changesSubmit(cancelRequestCommand{jobID: ref.JobID, at: at}, (*Store).cancelRequest), "INV-14"},
		{"cancellation completion without intent", authorized,
			changesSubmit(cancelCompletionCommand{jobID: ref.JobID, at: at, eventIDs: []domain.EventID{"complete"}}, (*Store).cancelCompletion), "INV-08"},
		{"retry without scheduling", initial,
			changesSubmit(retryCommand{jobID: ref.JobID, expectedAttemptID: ref.AttemptID, expectedGeneration: 1,
				newAttemptID: "retry", at: at, eventIDs: []domain.EventID{"attempt-retry", "job-queued"}}, (*Store).retry), "INV-07"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := changesOpen(t, tc.source)
			before := readFilesystemFixture(t, filepath.Join(path, snapshotName))
			expected := changesState(t, path)
			result, err := tc.bad.run(s, changesToken(t, expected, "guard-rejection", tc.bad.input))
			if result.outcome != commandRejected || result.receipt != (commitReceipt{}) {
				t.Fatalf("guard rejection had receipt or wrong outcome: %+v", result)
			}
			requireFilesystemError(t, err, string(kindInvalidCommand), nil)
			if cause := errors.Unwrap(err); cause == nil || !strings.Contains(cause.Error(), tc.guard) {
				t.Fatalf("domain error cause = %v, want %s", cause, tc.guard)
			}
			if s.blocked != nil || !reflect.DeepEqual(expected, *s.snapshot) ||
				!bytes.Equal(before, readFilesystemFixture(t, filepath.Join(path, snapshotName))) {
				t.Fatal("domain rejection mutated or blocked the authoritative snapshot")
			}
		})
	}
}

func TestStoreChangesPersistEvidenceWithoutEventsAndKeepNoopFile(t *testing.T) {
	initial := modelRecord(t, "job-a", "attempt-a", "created")
	at := initial.Job().CreatedAt.UTC().Add(time.Second)
	authorized, ref := modelAuthorizeAttempt(t, initial, at, "evidence", false)
	s, path := changesOpen(t, authorized)
	base := changesState(t, path)
	sent := at
	input := attemptObservationCommand{
		observation: domain.AttemptObservation{Target: ref, Transmission: &domain.TransmissionObservation{Evidence: domain.TransmissionEvidence{
			Kind: domain.TransmissionDelivered, ObservedAt: at, SentAt: &sent,
		}}},
		at: at, eventIDs: []domain.EventID{"", "bad\xff"}, // Neither surplus ID is used.
	}
	token := changesToken(t, base, "evidence", input)
	result, err := s.attemptObservation(token, input)
	changesRequireCommitted(t, result, err, token, ref.JobID)
	sent = sent.Add(time.Hour)
	input.observation.Transmission.Evidence.ObservedAt = sent
	input.eventIDs[0] = "mutated"
	persisted := changesState(t, path)
	attempt, ok := persisted.records[0].CurrentAttempt()
	if !ok || attempt.Bindings[0].Transmission == nil || !attempt.Bindings[0].Transmission.SentAt.Equal(at) ||
		!reflect.DeepEqual(persisted.records[0].Events(), base.records[0].Events()) || !reflect.DeepEqual(persisted, *s.snapshot) {
		t.Fatal("event-less evidence did not persist or it aliases caller data")
	}

	input.observation.Transmission.Evidence.ObservedAt = at
	input.observation.Transmission.Evidence.SentAt = &at
	input.at = time.Time{} // Domain accepts the duplicate even without a decision time.
	before := readFilesystemFixture(t, filepath.Join(path, snapshotName))
	info, err := os.Stat(filepath.Join(path, snapshotName))
	if err != nil {
		t.Fatal(err)
	}
	result, err = s.attemptObservation(changesToken(t, persisted, "noop", input), input)
	if err != nil || result.outcome != commandUnchanged || result.receipt != (commitReceipt{}) {
		t.Fatalf("duplicate evidence returned %+v, %v", result, err)
	}
	afterInfo, err := os.Stat(filepath.Join(path, snapshotName))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before, readFilesystemFixture(t, filepath.Join(path, snapshotName))) || !os.SameFile(info, afterInfo) ||
		!reflect.DeepEqual(persisted, *s.snapshot) {
		t.Fatal("normal no-op published a new image or changed memory")
	}
}

func TestStoreChangesReplayBeforeBaseAndSerializeCompetingSubmissions(t *testing.T) {
	initial := modelRecord(t, "job-a", "attempt-a", "created")
	at := initial.Job().CreatedAt.UTC().Add(time.Second)
	s, path := changesOpen(t, initial)
	intent := attemptIntentCommand{
		ref:    domain.AttemptRef{JobID: "job-a", AttemptID: "attempt-a", Generation: 1},
		target: "agent", at: at, eventIDs: []domain.EventID{"intent"},
	}
	intentToken := changesToken(t, *s.snapshot, "reusable-id", intent)
	type response struct {
		result commandResult
		err    error
	}
	responses := make(chan response, 2)
	submitSame := make(chan struct{})
	for range 2 {
		go func() {
			<-submitSame
			got, err := s.attemptIntent(intentToken, intent)
			responses <- response{got, err}
		}()
	}
	close(submitSame)
	var committed, replayed int
	for range 2 {
		got := <-responses
		if got.err != nil || got.result.receipt.resultRevision != 1 {
			t.Fatalf("identical concurrent submission = %+v, %v", got.result, got.err)
		}
		switch got.result.outcome {
		case commandCommitted:
			committed++
		case commandReplayed:
			replayed++
		}
	}
	if committed != 1 || replayed != 1 {
		t.Fatalf("identical concurrent submission committed %d times, replayed %d times", committed, replayed)
	}

	auth := attemptDispatchAuthorizationCommand{ref: domain.AttemptBindingRef{
		AttemptRef: intent.ref, BindingRevision: 1, AgentInstanceID: intent.target,
	}, at: at, eventIDs: []domain.EventID{"authorize"}}
	cancel := cancelRequestCommand{jobID: "job-a", at: at, eventIDs: []domain.EventID{"cancel"}}
	// Raw CommitID reuse is valid in a different scoped base.
	authToken := changesToken(t, *s.snapshot, "reusable-id", auth)
	cancelToken := changesToken(t, *s.snapshot, "cancel", cancel)
	for _, tc := range []struct {
		name   string
		token  commitToken
		submit changesSubmission
	}{
		{"authorize", authToken, changesSubmit(auth, (*Store).attemptDispatchAuthorization)},
		{"cancel", cancelToken, changesSubmit(cancel, (*Store).cancelRequest)},
	} {
		t.Run(tc.name+" is valid on its own", func(t *testing.T) {
			control, _ := changesOpenSnapshot(t, changesState(t, path))
			result, err := tc.submit.run(control, tc.token)
			changesRequireCommitted(t, result, err, tc.token, "job-a")
		})
	}
	start := make(chan struct{})
	var ready sync.WaitGroup
	ready.Add(2)
	go func() {
		ready.Done()
		<-start
		got, err := s.attemptDispatchAuthorization(authToken, auth)
		responses <- response{got, err}
	}()
	go func() {
		ready.Done()
		<-start
		got, err := s.cancelRequest(cancelToken, cancel)
		responses <- response{got, err}
	}()
	ready.Wait()
	close(start)
	var successes int
	for range 2 {
		got := <-responses
		if got.err == nil {
			if got.result.outcome != commandCommitted || got.result.receipt.resultRevision != 2 {
				t.Fatalf("unexpected successful response: %+v", got.result)
			}
			successes++
		} else {
			if got.result.outcome != commandRejected {
				t.Fatalf("unexpected failed response: %+v / %v", got.result, got.err)
			}
			requireFilesystemError(t, got.err, string(kindBaseConflict), nil)
		}
	}
	base := changesState(t, path)
	if successes != 1 || base.revision != 2 || s.blocked != nil {
		t.Fatalf("same-base competition produced %d successes, revision %d, blocked %v", successes, base.revision, s.blocked)
	}
	before := readFilesystemFixture(t, filepath.Join(path, snapshotName))
	result, err := s.attemptIntent(intentToken, intent)
	if err != nil || result.outcome != commandReplayed || result.receipt.resultRevision != 1 {
		t.Fatalf("historical committed intent was rerun or rejected: %+v, %v", result, err)
	}
	intent.at = at.Add(time.Second)
	mismatch := changesToken(t, snapshot{storeID: base.storeID, revision: 0}, intentToken.commitID, intent)
	result, err = s.attemptIntent(mismatch, intent)
	if err == nil || result.outcome != commandRejected {
		t.Fatalf("token-key collision was accepted: %+v, %v", result, err)
	}
	requireFilesystemError(t, err, string(kindTokenConflict), nil)
	for _, tc := range []struct {
		fork snapshot
		kind errorKind
	}{
		{snapshot{storeID: base.storeID, revision: 0}, kindBaseConflict},
		{snapshot{storeID: base.storeID, revision: base.revision + 1}, kindBaseConflict},
		{snapshot{storeID: "00000000000000000000000000000002", revision: base.revision}, kindStoreMismatch},
	} {
		token := changesToken(t, tc.fork, "never-used", cancel)
		result, err = s.cancelRequest(token, cancel)
		if err == nil || result.outcome != commandRejected {
			t.Fatalf("invalid basis succeeded: %+v, %v", result, err)
		}
		requireFilesystemError(t, err, string(tc.kind), nil)
	}
	if s.blocked != nil || !reflect.DeepEqual(base, *s.snapshot) ||
		!bytes.Equal(before, readFilesystemFixture(t, filepath.Join(path, snapshotName))) {
		t.Fatal("replay or basis rejection mutated or blocked the store")
	}
}

func TestStoreChangesRejectEventIDCollisionsAcrossJobs(t *testing.T) {
	s, path := changesOpenSnapshot(t, modelSnapshot(t))
	at := s.snapshot.records[0].Job().CreatedAt.UTC().Add(time.Second)
	control := cancelRequestCommand{jobID: "job-b", at: at, eventIDs: []domain.EventID{"cross-job-event"}}
	token := changesToken(t, *s.snapshot, "control", control)
	result, err := s.cancelRequest(token, control)
	changesRequireCommitted(t, result, err, token, "job-b")
	before := readFilesystemFixture(t, filepath.Join(path, snapshotName))
	state := changesState(t, path)
	conflict := cancelRequestCommand{jobID: "job-a", at: at, eventIDs: control.eventIDs}
	result, err = s.cancelRequest(changesToken(t, state, "conflict", conflict), conflict)
	requireFilesystemError(t, err, string(kindInvalidSnapshot), nil)
	if result.outcome != commandRejected || result.receipt != (commitReceipt{}) || s.blocked != nil ||
		!bytes.Equal(before, readFilesystemFixture(t, filepath.Join(path, snapshotName))) ||
		!reflect.DeepEqual(state, *s.snapshot) {
		t.Fatal("candidate event conflict published, returned a receipt, or changed the confirmed state")
	}
}

func TestStoreChangeReplayRequiresReceiptJobAttribution(t *testing.T) {
	for _, absent := range []bool{false, true} {
		name := "receipt names another valid job"
		if absent {
			name = "receipt job missing from memory"
		}
		t.Run(name, func(t *testing.T) {
			s, path := openAdmissionTestStore(t)
			jobA := admissionInput(admissionKeyA, "a")
			jobB := admissionInput(admissionKeyB, "b")
			committedAdmission(t, s, jobA, "admit-a")
			committedAdmission(t, s, jobB, "admit-b")
			input := cancelRequestCommand{jobID: jobA.initialJob.JobID, at: jobA.initialJob.At, eventIDs: []domain.EventID{"cancel-a"}}
			token := changesToken(t, *s.snapshot, "cancel-a", input)
			committed, err := s.cancelRequest(token, input)
			changesRequireCommitted(t, committed, err, token, input.jobID)
			replayed, err := s.cancelRequest(token, input)
			if err != nil || replayed.outcome != commandReplayed || replayed.receipt != committed.receipt {
				t.Fatalf("healthy replay = %v, %v", replayed.outcome, err)
			}

			if !absent {
				fixture := s.snapshot.clone()
				fixture.recentCommits[len(fixture.recentCommits)-1].jobID = jobB.initialJob.JobID
				if err := s.Close(); err != nil {
					t.Fatal(err)
				}
				writeAdmissionFixture(t, path, fixture)
				s = reopenAdmissionTestStore(t, path)
			} else {
				// Open rejects a missing reference on disk. Simulate a
				// missing in-memory record to exercise the replay guard.
				s.snapshot.records = []domain.JobRecord{s.snapshot.records[s.snapshot.recordIndex(jobB.initialJob.JobID)]}
			}
			before := s.snapshot.clone()
			wire := readAdmissionFile(t, path)
			result, err := s.cancelRequest(token, input)
			requireFilesystemError(t, err, string(kindInvalidSnapshot), nil)
			if !reflect.DeepEqual(result, commandResult{}) {
				t.Fatal("inconsistent replay returned a receipt or record")
			}

			fresh := cancelRequestCommand{jobID: jobB.initialJob.JobID, at: jobB.initialJob.At, eventIDs: []domain.EventID{"cancel-b"}}
			result, err = s.cancelRequest(changesToken(t, before, "cancel-b", fresh), fresh)
			requireFilesystemError(t, err, string(kindStoreBlocked), nil)
			if !reflect.DeepEqual(result, commandResult{}) {
				t.Fatal("blocked change returned a result")
			}
			result, err = s.admit(token.storeID, nil, jobB)
			requireRejectedAdmission(t, result, err, kindStoreBlocked)
			if !reflect.DeepEqual(*s.snapshot, before) || !bytes.Equal(readAdmissionFile(t, path), wire) ||
				!bytes.Equal(s.wire, wire) || s.pending != nil {
				t.Fatal("integrity rejection changed the confirmed model or exact file")
			}
		})
	}
}

type changesSubmission struct {
	input fingerprintCommand
	run   func(*Store, commitToken) (commandResult, error)
}

func changesSubmit[C fingerprintCommand](input C, method func(*Store, commitToken, C) (commandResult, error)) changesSubmission {
	return changesSubmission{input: input, run: func(s *Store, token commitToken) (commandResult, error) {
		return method(s, token, input)
	}}
}

func changesToken(t *testing.T, state snapshot, id string, input fingerprintCommand) commitToken {
	t.Helper()
	token := commitToken{storeID: state.storeID, baseRevision: state.revision, commitID: id, fingerprintVersion: 1}
	digest, err := commandFingerprint(token, input)
	if err != nil {
		t.Fatal(err)
	}
	token.fingerprint = digest
	return token
}

func changesRequireCommitted(t *testing.T, got commandResult, err error, token commitToken, jobID domain.JobID) {
	t.Helper()
	want := commitReceipt{
		storeID: token.storeID, baseRevision: token.baseRevision, resultRevision: token.baseRevision + 1,
		commitID: token.commitID, fingerprintVersion: token.fingerprintVersion, fingerprint: token.fingerprint, jobID: jobID,
	}
	if err != nil || got.outcome != commandCommitted || got.receipt != want {
		t.Fatalf("change = %+v, %v, want committed receipt %+v", got, err, want)
	}
}

func changesSnapshot(record domain.JobRecord) snapshot {
	s := newSnapshot(modelStoreID)
	s.records = append(s.records, record)
	s.admissions = append(s.admissions, admissionRecord{
		key: "ozam:00000000-0000-0000-0000-000000000001", jobID: record.Job().ID, requestComparisonVersion: 1,
	})
	return s
}

func changesOpen(t *testing.T, record domain.JobRecord) (*Store, string) {
	t.Helper()
	return changesOpenSnapshot(t, changesSnapshot(record))
}

func changesOpenSnapshot(t *testing.T, seed snapshot) (*Store, string) {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	wire, err := encodeSnapshot(seed)
	if err != nil {
		t.Fatal(err)
	}
	// Prepare a valid fixture before Open takes ownership.
	writeFilesystemFixture(t, filepath.Join(path, snapshotName), wire)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	readyStoreTest(t, s)
	return s, path
}

func changesState(t *testing.T, path string) snapshot {
	t.Helper()
	wire := readFilesystemFixture(t, filepath.Join(path, snapshotName))
	got, err := decodeSnapshot(wire)
	if err != nil {
		t.Fatal(err)
	}
	return got
}
