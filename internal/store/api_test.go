//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"encoding/json"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestAuthorityAPIsRejectInactiveBlockedAndClosedStore(t *testing.T) {
	s := openAuthorityAPITest(t, newSnapshot(modelStoreID))
	token := CommitToken{StoreID: modelStoreID}
	commandCalls := []struct {
		name string
		call func() (CommandResult, error)
	}{
		{"intent", func() (CommandResult, error) { return s.AttemptIntent(token, AttemptIntentInput{}) }},
		{"reselection", func() (CommandResult, error) { return s.AttemptReselection(token, AttemptReselectionInput{}) }},
		{"authorization", func() (CommandResult, error) {
			return s.AttemptDispatchAuthorization(token, AttemptDispatchAuthorizationInput{})
		}},
		{"observation", func() (CommandResult, error) { return s.AttemptObservation(token, AttemptObservationInput{}) }},
		{"cancel request", func() (CommandResult, error) { return s.CancelRequest(token, CancelRequestInput{}) }},
		{"cancel completion", func() (CommandResult, error) { return s.CancelCompletion(token, CancelCompletionInput{}) }},
		{"retry", func() (CommandResult, error) { return s.Retry(token, RetryInput{}) }},
		{"admit", func() (CommandResult, error) { return s.Admit(token, AdmitInput{}) }},
		{"lookup", func() (CommandResult, error) { return s.LookupAdmission(token.StoreID, AdmissionLookup{}) }},
	}
	check := func(t *testing.T, expected string) {
		t.Helper()
		for _, call := range commandCalls {
			got, err := call.call()
			requireFilesystemError(t, err, expected, nil)
			if got != (CommandResult{}) {
				t.Fatalf("%s revealed result: %+v", call.name, got)
			}
		}
		version, record, err := s.Get("job")
		requireFilesystemError(t, err, expected, nil)
		if version != (StoreVersion{}) || record.Job().ID != "" {
			t.Fatal("Get exposed state")
		}
		version, records, err := s.List()
		requireFilesystemError(t, err, expected, nil)
		if version != (StoreVersion{}) || records != nil {
			t.Fatal("List exposed state")
		}
		resolution, err := s.ResolveCommit(token)
		requireFilesystemError(t, err, expected, nil)
		if resolution.Outcome != ResolutionUncertain || resolution.Reason != ResolutionAuthorityUnavailable || resolution.Receipt != nil {
			t.Fatalf("ResolveCommit revealed evidence: %+v", resolution)
		}
	}
	check(t, "store_not_ready")
	s.mu.Lock()
	_, _ = s.failSnapshotIntegrity("test integrity block")
	s.mu.Unlock()
	check(t, "store_blocked")
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	check(t, "store_closed")
}

func TestAuthorityAPIViewsKeepOpenedOrderAndDetachedRecords(t *testing.T) {
	s := modelSnapshot(t)
	dto, err := toDTO(s)
	if err != nil {
		t.Fatal(err)
	}
	first, second := dto.Records[0].Job.ID, dto.Records[1].Job.ID
	dto.Records[0], dto.Records[1] = dto.Records[1], dto.Records[0]
	body, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	opened := openAuthorityAPIBytes(t, []byte(codecFile(string(body))))
	readyStoreTest(t, opened)

	version, records, err := opened.List()
	if err != nil || version != (StoreVersion{StoreID: s.storeID, Revision: s.revision}) ||
		len(records) != 2 || string(records[0].Job().ID) != second || string(records[1].Job().ID) != first {
		t.Fatalf("List must preserve the loaded order, got %+v %+v %v", version, records, err)
	}
	expected := records[0]
	events := records[0].Events()
	*events[1].AttemptID = "unrelated"
	records[0] = domain.JobRecord{}
	gotVersion, got, err := opened.Get(domain.JobID(second))
	if err != nil || version != gotVersion || !reflect.DeepEqual(expected, got) {
		t.Fatalf("Get after caller mutation = %+v %+v %v", gotVersion, got, err)
	}
}

func TestPublicPrepareCommitTokenSupportsExactlyEightValueInputs(t *testing.T) {
	at := time.Unix(42, 0).UTC()
	id := domain.JobID("job-test")
	events := []domain.EventID{"created"}
	nonzero := domain.AttemptRef{JobID: id, AttemptID: "at-1", Generation: 1}
	binding := domain.AttemptBindingRef{AttemptRef: nonzero, BindingRevision: 1, AgentInstanceID: "agent"}
	tests := []struct {
		name    string
		input   any
		private fingerprintCommand
	}{
		{"intent", AttemptIntentInput{Ref: nonzero, Target: "agent", At: at, EventIDs: events},
			attemptIntentCommand{ref: nonzero, target: "agent", at: at, eventIDs: events}},
		{"reselection", AttemptReselectionInput{Ref: binding, NewTarget: "second", At: at, EventIDs: events},
			attemptReselectionCommand{ref: binding, newTarget: "second", at: at, eventIDs: events}},
		{"authorization", AttemptDispatchAuthorizationInput{Ref: binding, At: at, EventIDs: events},
			attemptDispatchAuthorizationCommand{ref: binding, at: at, eventIDs: events}},
		{"observation", AttemptObservationInput{Observation: domain.AttemptObservation{Target: binding}, At: at, EventIDs: events},
			attemptObservationCommand{observation: domain.AttemptObservation{Target: binding}, at: at, eventIDs: events}},
		{"cancel request", CancelRequestInput{JobID: id, At: at, EventIDs: events},
			cancelRequestCommand{jobID: id, at: at, eventIDs: events}},
		{"cancel completion", CancelCompletionInput{JobID: id, At: at, EventIDs: events},
			cancelCompletionCommand{jobID: id, at: at, eventIDs: events}},
		{"retry", RetryInput{JobID: id, ExpectedAttemptID: "at-1", ExpectedGeneration: 1, NewAttemptID: "at-2", At: at, EventIDs: events},
			retryCommand{jobID: id, expectedAttemptID: "at-1", expectedGeneration: 1, newAttemptID: "at-2", at: at, eventIDs: events}},
		{"admit", AdmitInput{
			Key: admissionKeyA, RequestComparisonVersion: 1, NormalizedRequest: []byte("request"),
			InitialJob: domain.InitialJobInput{JobID: id, At: at},
		}, admitCommand{
			key: admissionKeyA, requestComparisonVersion: 1, normalizedRequest: []byte("request"),
			initialJob: domain.InitialJobInput{JobID: id, At: at},
		}},
	}
	base := StoreVersion{StoreID: modelStoreID, Revision: 73}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			token, err := PrepareCommitToken(base, "commit", tt.input)
			if err != nil {
				t.Fatal(err)
			}
			expected := commitToken{storeID: base.StoreID, baseRevision: base.Revision, commitID: "commit", fingerprintVersion: 1}
			expected.fingerprint, err = commandFingerprint(expected, tt.private)
			if err != nil || token.private() != expected {
				t.Fatalf("public token = %+v, want %+v; %v", token, expected, err)
			}
		})
	}
	for _, unsupported := range []any{nil, (*CancelRequestInput)(nil), &CancelRequestInput{}, struct{ CancelRequestInput }{}, untrustedFingerprint{}} {
		got, err := PrepareCommitToken(base, "commit", unsupported)
		requireFilesystemError(t, err, "invalid_command", nil)
		if got != (CommitToken{}) {
			t.Fatalf("unsupported input %T returned a token", unsupported)
		}
	}
}

type untrustedFingerprint struct{}

func (untrustedFingerprint) name() string               { panic("untrusted name invoked") }
func (untrustedFingerprint) encode(*fingerprintEncoder) { panic("untrusted encoder invoked") }

func TestAuthorityAPIPreparesSubmitsLooksUpAndStaysReady(t *testing.T) {
	s := openAuthorityAPITest(t, newSnapshot(modelStoreID))
	readyStoreTest(t, s)
	base, _, err := s.List()
	if err != nil {
		t.Fatal(err)
	}
	private := admissionInput(admissionKeyA, "a")
	input := AdmitInput{
		Key: private.key, RequestComparisonVersion: private.requestComparisonVersion,
		NormalizedRequest: []byte("original"), InitialJob: private.initialJob,
	}
	token, err := PrepareCommitToken(base, "admit", input)
	if err != nil {
		t.Fatal(err)
	}
	input.NormalizedRequest[0] = 'X'
	wrong, err := s.Admit(token, input)
	requireFilesystemError(t, err, "token_conflict", nil)
	if wrong != (CommandResult{}) {
		t.Fatal("changed input admitted")
	}
	input.NormalizedRequest[0] = 'o'
	committed, err := s.Admit(token, input)
	if err != nil || committed.Outcome != CommandCommitted || committed.Receipt == nil ||
		committed.Receipt.ResultRevision != base.Revision+1 || committed.Record == nil {
		t.Fatalf("admit = %+v, %v", committed, err)
	}
	*committed.Record = domain.JobRecord{}
	current, records, err := s.List()
	if err != nil || current.Revision != base.Revision+1 || len(records) != 1 || records[0].Job().ID != input.InitialJob.JobID {
		t.Fatalf("List after commit = %+v %+v %v", current, records, err)
	}
	got, err := s.LookupAdmission(base.StoreID, AdmissionLookup{
		Key: input.Key, RequestComparisonVersion: input.RequestComparisonVersion, NormalizedRequest: input.NormalizedRequest,
	})
	if err != nil || got.Outcome != CommandExistingAdmission || got.Receipt != nil ||
		got.Record == nil || got.Record.Job().ID != input.InitialJob.JobID {
		t.Fatalf("lookup = %+v, %v", got, err)
	}
}

func openAuthorityAPITest(t *testing.T, state snapshot) *Store {
	t.Helper()
	wire, err := encodeSnapshot(state)
	if err != nil {
		t.Fatal(err)
	}
	return openAuthorityAPIBytes(t, wire)
}

func openAuthorityAPIBytes(t *testing.T, wire []byte) *Store {
	t.Helper()
	dir := createFilesystemFixture(t)
	writeFilesystemFixture(t, filepath.Join(dir, snapshotName), wire)
	s, err := Open(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.Close(); err != nil {
			t.Error(err)
		}
	})
	return s
}
