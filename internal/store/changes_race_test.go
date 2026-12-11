//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestStoreChangesCompetingCommits(t *testing.T) {
	initial := modelRecord(t, "job-a", "attempt-a", "created")
	at := initial.Job().CreatedAt.UTC().Add(time.Second)
	cancel := func(jobID domain.JobID, at time.Time, attemptStatus domain.AttemptStatus) competingChange {
		id := domain.EventID("cancel-" + jobID)
		input := cancelRequestCommand{jobID: jobID, at: at, eventIDs: []domain.EventID{id}}
		return competingChange{
			name: string(id), submit: changesSubmit(input, (*Store).cancelRequest), jobID: jobID,
			jobStatus: domain.JobCancelling, attemptStatus: attemptStatus, newEvents: input.eventIDs,
		}
	}

	t.Run("different jobs at the same revision", func(t *testing.T) {
		runCompetingChanges(t, modelSnapshot(t), [2]competingChange{
			cancel("job-a", at, domain.AttemptCreated),
			cancel("job-b", at, domain.AttemptCreated),
		})
	})

	t.Run("terminal observation and cancellation", func(t *testing.T) {
		authorized, binding := modelAuthorizeAttempt(t, initial, at, "terminal-race", false)
		accepted := domain.AttemptObservation{Target: binding, Admission: &domain.AdmissionEvidence{
			Kind: domain.AdmissionAccepted, ObservedAt: at,
		}}
		running, _, err := authorized.WithAttemptObservation(accepted, domain.RetryAssessment{}, at, "running-attempt", "running-job")
		if err != nil {
			t.Fatal(err)
		}
		endedAt := at.Add(time.Second)
		payload := domain.Payload("result")
		terminal := attemptObservationCommand{
			observation: domain.AttemptObservation{Target: binding, Terminal: &domain.AttemptTerminalReport{
				Basis: domain.TerminationBasisTerminalObservation, Result: &payload,
				Facts: []domain.TerminationFact{observedTerminalFact(binding, endedAt)},
			}},
			at: endedAt, eventIDs: []domain.EventID{"succeeded-attempt", "succeeded-job"},
		}
		runCompetingChanges(t, changesSnapshot(running), [2]competingChange{
			{
				name: "terminal", submit: changesSubmit(terminal, (*Store).attemptObservation), jobID: binding.JobID,
				jobStatus: domain.JobSucceeded, attemptStatus: domain.AttemptSucceeded, newEvents: terminal.eventIDs,
			},
			cancel(binding.JobID, endedAt, domain.AttemptRunning),
		})
	})

	t.Run("retry creation and cancellation", func(t *testing.T) {
		authorized, binding := modelAuthorizeAttempt(t, initial, at, "retry-race", false)
		reason := domain.TerminationReason{Kind: domain.TerminationExecutionFailed, Code: "execution-failed"}
		assessment := domain.RetryAssessment{
			Decision: domain.RetryAllowed, PolicyVersion: initial.Job().RetryPolicy.Version,
			JobID: binding.JobID, AttemptID: binding.AttemptID, Generation: binding.Generation,
			Status: domain.AttemptFailed, Reason: reason,
		}
		failed := domain.AttemptObservation{Target: binding, Terminal: &domain.AttemptTerminalReport{
			Basis: domain.TerminationBasisTerminalObservation, Reason: &reason,
			Facts: []domain.TerminationFact{observedTerminalFact(binding, at)},
		}}
		waiting, _, err := authorized.WithAttemptObservation(failed, assessment, at, "failed-attempt", "waiting-job")
		if err != nil {
			t.Fatal(err)
		}
		schedule := waiting.Job().RetrySchedule
		if schedule == nil {
			t.Fatal("fixture has no scheduled retry")
		}
		retry := retryCommand{
			jobID: binding.JobID, expectedAttemptID: binding.AttemptID, expectedGeneration: binding.Generation,
			newAttemptID: "next-attempt", retry: assessment, at: schedule.NotBefore,
			eventIDs: []domain.EventID{"next-attempt-created", "queued-for-retry"},
		}
		runCompetingChanges(t, changesSnapshot(waiting), [2]competingChange{
			{
				name: "retry", submit: changesSubmit(retry, (*Store).retry), jobID: binding.JobID,
				jobStatus: domain.JobQueued, attemptStatus: domain.AttemptCreated, newEvents: retry.eventIDs,
				newAttemptID: retry.newAttemptID,
			},
			cancel(binding.JobID, schedule.NotBefore, domain.AttemptFailed),
		})
	})

	t.Run("reselection and old binding authorization", func(t *testing.T) {
		binding := domain.AttemptBindingRef{
			AttemptRef:      domain.AttemptRef{JobID: "job-a", AttemptID: "attempt-a", Generation: 1},
			BindingRevision: 1, AgentInstanceID: "first-agent",
		}
		started, err := initial.WithAttemptIntent(binding.AttemptRef, binding.AgentInstanceID, at, "intent")
		if err != nil {
			t.Fatal(err)
		}
		reselect := attemptReselectionCommand{
			ref: binding, newTarget: "second-agent", at: at,
			proof: domain.AttemptReselectionProof{Target: binding, Fact: domain.TerminationFact{
				Kind:        domain.TerminationFactNeverDispatched,
				Source:      domain.TerminationSource{Kind: domain.TerminationSourceManager},
				ConfirmedAt: at,
			}},
			eventIDs: []domain.EventID{"reselect"},
		}
		authorize := attemptDispatchAuthorizationCommand{
			ref: binding, at: at, eventIDs: []domain.EventID{"authorize-old-binding"},
		}
		runCompetingChanges(t, changesSnapshot(started), [2]competingChange{
			{
				name: "reselect", submit: changesSubmit(reselect, (*Store).attemptReselection), jobID: binding.JobID,
				jobStatus: domain.JobQueued, attemptStatus: domain.AttemptStarting, newEvents: reselect.eventIDs,
				bindingCount: 2,
			},
			{
				name: "authorize", submit: changesSubmit(authorize, (*Store).attemptDispatchAuthorization), jobID: binding.JobID,
				jobStatus: domain.JobQueued, attemptStatus: domain.AttemptStarting, newEvents: authorize.eventIDs,
				bindingCount: 1, dispatchAuthorized: true,
			},
		})
	})
}

func observedTerminalFact(ref domain.AttemptBindingRef, at time.Time) domain.TerminationFact {
	return domain.TerminationFact{
		Kind:        domain.TerminationFactTerminalObserved,
		Source:      domain.TerminationSource{Kind: domain.TerminationSourceAgent, ID: string(ref.AgentInstanceID)},
		ConfirmedAt: at,
	}
}

type competingChange struct {
	name               string
	submit             changesSubmission
	jobID              domain.JobID
	jobStatus          domain.JobStatus
	attemptStatus      domain.AttemptStatus
	newEvents          []domain.EventID
	newAttemptID       domain.AttemptID
	bindingCount       int
	dispatchAuthorized bool
}

func runCompetingChanges(t *testing.T, seed snapshot, changes [2]competingChange) {
	t.Helper()
	store, path := changesOpenSnapshot(t, seed)
	before := changesState(t, path)
	type control struct {
		token commitToken
		state snapshot
		wire  []byte
	}
	var controls [2]control
	for i, change := range changes {
		s, path := changesOpenSnapshot(t, seed)
		if !reflect.DeepEqual(before, *s.snapshot) {
			t.Fatalf("%s control has a different initial snapshot", change.name)
		}
		token := changesToken(t, before, change.name, change.submit.input)
		result, err := change.submit.run(s, token)
		changesRequireCommitted(t, result, err, token, change.jobID)
		controls[i] = control{token, changesState(t, path), readFilesystemFixture(t, filepath.Join(path, snapshotName))}
		checkCompetingChange(t, before, controls[i].state, change)
	}

	type response struct {
		index  int
		result commandResult
		err    error
	}
	start := make(chan struct{})
	ready := make(chan struct{}, len(changes))
	responses := make(chan response, len(changes))
	for i, change := range changes {
		go func() {
			ready <- struct{}{}
			<-start
			result, err := change.submit.run(store, controls[i].token)
			responses <- response{i, result, err}
		}()
	}
	for range changes {
		<-ready
	}
	close(start)

	winner, committed := 0, 0
	for range changes {
		got := <-responses
		if got.err == nil {
			winner = got.index
			committed++
			changesRequireCommitted(t, got.result, got.err, controls[winner].token, changes[winner].jobID)
			continue
		}
		requireFilesystemError(t, got.err, string(kindBaseConflict), nil)
		if !reflect.DeepEqual(got.result, commandResult{}) {
			t.Fatalf("%s returned a result on conflict: %+v", changes[got.index].name, got.result)
		}
	}
	persisted := changesState(t, path)
	if committed != 1 || persisted.revision != before.revision+1 || store.blocked != nil {
		t.Fatalf("commits=%d revision=%d blocked=%v", committed, persisted.revision, store.blocked)
	}
	if !reflect.DeepEqual(persisted, controls[winner].state) || !reflect.DeepEqual(persisted, *store.snapshot) ||
		!bytes.Equal(controls[winner].wire, store.wire) ||
		!bytes.Equal(store.wire, readFilesystemFixture(t, filepath.Join(path, snapshotName))) {
		t.Fatalf("file or memory differs from independent %s commit", changes[winner].name)
	}
}

func checkCompetingChange(t *testing.T, before, after snapshot, change competingChange) {
	t.Helper()
	if len(after.records) != len(before.records) || !reflect.DeepEqual(before.admissions, after.admissions) ||
		after.revision != before.revision+1 || len(after.recentCommits) != len(before.recentCommits)+1 {
		t.Fatalf("%s changed topology or did not advance exactly one revision", change.name)
	}
	for i, old := range before.records {
		record := after.records[i]
		if old.Job().ID != change.jobID {
			if !reflect.DeepEqual(old, record) {
				t.Fatalf("%s changed unrelated job %s", change.name, old.Job().ID)
			}
			continue
		}
		if record.Job().ID != change.jobID || record.Job().Status != change.jobStatus {
			t.Fatalf("%s produced job %s / %s, want %s / %s", change.name, record.Job().ID, record.Job().Status, change.jobID, change.jobStatus)
		}
		current, ok := record.CurrentAttempt()
		if !ok || current.Status != change.attemptStatus {
			t.Fatalf("%s produced current attempt %s, want %s", change.name, current.Status, change.attemptStatus)
		}
		oldAttempts, newAttempts := old.Attempts(), record.Attempts()
		if change.newAttemptID != "" {
			if current.ID != change.newAttemptID || len(newAttempts) != len(oldAttempts)+1 ||
				!reflect.DeepEqual(newAttempts[:len(oldAttempts)], oldAttempts) {
				t.Fatalf("%s changed previous attempts or appended the wrong attempt", change.name)
			}
		} else if len(newAttempts) != len(oldAttempts) || current.ID != old.Job().CurrentAttemptID {
			t.Fatalf("%s unexpectedly replaced an attempt", change.name)
		}
		if change.bindingCount != 0 && (len(current.Bindings) != change.bindingCount ||
			(current.Bindings[0].DispatchAuthorizedAt != nil) != change.dispatchAuthorized) {
			t.Fatalf("%s produced the wrong binding history", change.name)
		}
		oldEvents, newEvents := old.Events(), record.Events()
		if len(newEvents) != len(oldEvents)+len(change.newEvents) || !reflect.DeepEqual(oldEvents, newEvents[:len(oldEvents)]) {
			t.Fatalf("%s rewrote event history or added the wrong number of events", change.name)
		}
		for i, id := range change.newEvents {
			if newEvents[len(oldEvents)+i].ID != id {
				t.Fatalf("%s stored the wrong event at index %d", change.name, i)
			}
		}
	}
}
