//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const (
	admissionKeyA = "ozam:00000000-0000-0000-0000-00000000000a"
	admissionKeyB = "ozam:00000000-0000-0000-0000-00000000000b"
)

func admissionInput(key, name string) admitCommand {
	return admitCommand{
		key: key, requestComparisonVersion: 1, normalizedRequest: []byte{0xff, 'a'},
		initialJob: domain.InitialJobInput{
			JobID: domain.JobID("job-" + name), AttemptID: domain.AttemptID("attempt-" + name),
			JobAcceptedEventID: domain.EventID("accepted-" + name), AttemptCreatedEventID: domain.EventID("created-" + name),
			Execution: domain.ExecutionSpec{
				Module: "example", ModuleVersion: "v1", Backend: "test", Params: "\xff\x00", Timeout: time.Minute,
			},
			RetryPolicy: domain.RetryPolicy{Version: "v1", MaxAttempts: 2, Delay: time.Second},
			At:          time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC),
		},
	}
}

func openAdmissionTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	if !fileLockingSupported {
		t.Skip("store file locking is unsupported")
	}
	path := filepath.Join(t.TempDir(), "store")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	return reopenAdmissionTestStore(t, path), path
}

func reopenAdmissionTestStore(t *testing.T, path string) *Store {
	t.Helper()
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
	return s
}

func admissionToken(t *testing.T, id string, base uint64, commitID string, input admitCommand) commitToken {
	t.Helper()
	token := commitToken{storeID: id, baseRevision: base, commitID: commitID, fingerprintVersion: 1}
	var err error
	token.fingerprint, err = commandFingerprint(token, input)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func committedAdmission(t *testing.T, s *Store, input admitCommand, commitID string) commitToken {
	t.Helper()
	token := admissionToken(t, s.snapshot.storeID, s.snapshot.revision, commitID, input)
	result, err := s.admit(s.snapshot.storeID, &token, input)
	if err != nil || result.outcome != commandCommitted || result.receipt.jobID != input.initialJob.JobID ||
		result.receipt.resultRevision != token.baseRevision+1 || result.record.Job().ID != input.initialJob.JobID {
		t.Fatalf("initial admission: outcome %v, receipt %v, error %v", result.outcome, result.receipt, err)
	}
	return token
}

func writeAdmissionFixture(t *testing.T, path string, s snapshot) {
	t.Helper()
	wire, err := encodeSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, snapshotName), wire, storeFileMode); err != nil {
		t.Fatal(err)
	}
}

func readAdmissionFile(t *testing.T, path string) []byte {
	t.Helper()
	wire, err := os.ReadFile(filepath.Join(path, snapshotName))
	if err != nil {
		t.Fatal(err)
	}
	return wire
}

func requireExistingAdmission(t *testing.T, result commandResult, err error, id domain.JobID) {
	t.Helper()
	if err != nil || result.outcome != commandExistingAdmission || result.record.Job().ID != id {
		t.Fatalf("existing admission: outcome %v, job %q, error %v", result.outcome, result.record.Job().ID, err)
	}
}

func requireRejectedAdmission(t *testing.T, result commandResult, err error, kind errorKind) {
	t.Helper()
	requireFilesystemError(t, err, string(kind), nil)
	if !reflect.DeepEqual(result, commandResult{}) {
		t.Fatalf("rejected admission exposed outcome %v, receipt %v or a record", result.outcome, result.receipt)
	}
}

func TestAdmissionPersistsMappingAndReturnsLatestWithoutRecreating(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	oldRequest := bytes.Clone(input.normalizedRequest)
	context := []byte{0, 1}
	input.comparisonContext = &context
	token := committedAdmission(t, s, input, "original")
	expected, err := domain.NewInitialJobRecord(input.initialJob)
	if err != nil {
		t.Fatal(err)
	}

	input.normalizedRequest[0] = 0
	context[0] = 2
	if !bytes.Equal(s.snapshot.admissions[0].normalizedRequest, oldRequest) ||
		!bytes.Equal(*s.snapshot.admissions[0].comparisonContext, []byte{0, 1}) {
		t.Fatal("committed mapping borrowed submission byte slices")
	}
	if s.snapshot.revision != 1 || !reflect.DeepEqual(s.snapshot.records[0], expected) ||
		s.snapshot.admissions[0].jobID != expected.Job().ID {
		t.Fatal("initial commit did not include the domain record and its mapping")
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}

	// A valid persisted fixture with a newer job state must be returned for a
	// replay, whether the request includes a retained token or no token.
	fixture, err := decodeSnapshot(readAdmissionFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	latest, changed, err := expected.WithCancelRequest(input.initialJob.At.Add(time.Second), "cancel")
	if err != nil || !changed {
		t.Fatalf("build later job fixture: changed %v, error %v", changed, err)
	}
	fixture.records[0] = latest
	fixture.revision = 2
	fixture.recentCommits = append(fixture.recentCommits, modelReceipt(fixture, 2))
	writeAdmissionFixture(t, path, fixture)
	before := readAdmissionFile(t, path)
	reopened := reopenAdmissionTestStore(t, path)
	input.normalizedRequest = oldRequest
	context[0] = 0
	result, err := reopened.admit(id, &token, input)
	requireExistingAdmission(t, result, err, expected.Job().ID)
	if result.receipt != fixture.recentCommits[0] || !reflect.DeepEqual(result.record, latest) {
		t.Fatal("retained admission did not return the old receipt and the latest record")
	}

	input.initialJob = domain.InitialJobInput{}
	result, err = reopened.admit(id, nil, input)
	requireExistingAdmission(t, result, err, expected.Job().ID)
	if result.receipt != (commitReceipt{}) || !reflect.DeepEqual(result.record, latest) {
		t.Fatal("tokenless lookup reran admission or returned a receipt")
	}
	*result.record.Job().CancelRequestedAt = time.Time{}
	*result.record.Events()[1].AttemptID = "mutated"
	if !reflect.DeepEqual(reopened.snapshot.records[0], latest) ||
		reopened.snapshot.revision != fixture.revision || !bytes.Equal(readAdmissionFile(t, path), before) {
		t.Fatal("replay rewrote the snapshot or shared result state")
	}
}

func TestAdmissionDistinguishesComparisonScopeAndInputConflict(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	original := admissionInput(admissionKeyA, "a")
	committedAdmission(t, s, original, "initial")
	before := readAdmissionFile(t, path)

	for _, tc := range []struct {
		name   string
		kind   errorKind
		change func(*admitCommand)
	}{
		{"different normalized request", kindAdmissionConflict, func(input *admitCommand) {
			input.normalizedRequest = []byte("sensitive request raw data")
		}},
		{"unsupported comparison version", kindComparisonUnavailable, func(input *admitCommand) {
			input.requestComparisonVersion = 2
		}},
		{"present empty context", kindComparisonUnavailable, func(input *admitCommand) {
			empty := []byte{}
			input.comparisonContext = &empty
		}},
		{"different context bytes", kindComparisonUnavailable, func(input *admitCommand) {
			other := []byte("sensitive comparison context")
			input.comparisonContext = &other
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			baseline, err := s.admit(id, nil, original)
			requireExistingAdmission(t, baseline, err, original.initialJob.JobID)
			input := original
			tc.change(&input)
			result, err := s.admit(id, nil, input)
			requireRejectedAdmission(t, result, err, tc.kind)
			if bytes.Contains([]byte(err.Error()), []byte("sensitive")) {
				t.Fatal("diagnostic exposed submission data")
			}
		})
	}

	other := admissionInput(admissionKeyB, "b")
	other.requestComparisonVersion = 2
	token := admissionToken(t, id, 1, "unsupported", other)
	result, err := s.admit(id, &token, other)
	requireRejectedAdmission(t, result, err, kindComparisonUnavailable)
	if s.snapshot.revision != 1 || !bytes.Equal(readAdmissionFile(t, path), before) {
		t.Fatal("failed comparison wrote an admission")
	}
}

func TestAdmissionPresentEmptyContextAndEmptyRequest(t *testing.T) {
	s, _ := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	var nilBytes []byte
	input.normalizedRequest = nil
	input.comparisonContext = &nilBytes
	committedAdmission(t, s, input, "empty")

	empty := []byte{}
	input.normalizedRequest = empty
	input.comparisonContext = &empty
	result, err := s.admit(id, nil, input)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)
	input.comparisonContext = nil
	result, err = s.admit(id, nil, input)
	requireRejectedAdmission(t, result, err, kindComparisonUnavailable)
}

func TestAdmissionCannotUseUnsupportedStoredComparisonVersion(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fixture := modelSnapshot(t)
	writeAdmissionFixture(t, path, fixture)
	s = reopenAdmissionTestStore(t, path)
	valid := admissionInput(fixture.admissions[1].key, "b")
	valid.normalizedRequest = fixture.admissions[1].normalizedRequest
	result, err := s.admit(fixture.storeID, nil, valid)
	requireExistingAdmission(t, result, err, "job-b")

	old := admissionInput(fixture.admissions[0].key, "a")
	old.normalizedRequest = fixture.admissions[0].normalizedRequest
	for _, version := range []uint32{1, math.MaxUint32} {
		old.requestComparisonVersion = version
		result, err := s.admit(fixture.storeID, nil, old)
		requireRejectedAdmission(t, result, err, kindComparisonUnavailable)
	}
}

func TestAdmissionValidatesTokenBeforeExistingKey(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	token := committedAdmission(t, s, input, "initial")
	before := readAdmissionFile(t, path)
	result, err := s.admit(id, &token, input)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)

	changed := input
	changed.initialJob.RetryPolicy.Version = "different-defaults"
	rehashed := admissionToken(t, id, token.baseRevision, token.commitID, changed)
	result, err = s.admit(id, &rehashed, changed)
	requireRejectedAdmission(t, result, err, kindTokenConflict)
	// Without reusing the old command token, proposed defaults are irrelevant.
	newToken := admissionToken(t, id, 1, "new-attempt-at-admission", changed)
	result, err = s.admit(id, &newToken, changed)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)
	if result.record.Job().RetryPolicy != input.initialJob.RetryPolicy {
		t.Fatal("existing admission applied new policy")
	}

	result, err = s.admit("other", nil, input)
	requireRejectedAdmission(t, result, err, kindStoreMismatch)
	other := admissionInput(admissionKeyB, "b")
	result, err = s.admit(id, nil, other)
	requireRejectedAdmission(t, result, err, kindNotFound)
	old := admissionToken(t, id, 0, "old-new-key", other)
	result, err = s.admit(id, &old, other)
	requireRejectedAdmission(t, result, err, kindBaseConflict)
	if s.snapshot.revision != 1 || !bytes.Equal(readAdmissionFile(t, path), before) {
		t.Fatal("token checks or existing key lookup changed the file")
	}
}

func TestAdmissionRetainedReceiptRequiresMatchingCurrentMapping(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	token := committedAdmission(t, s, input, "initial")
	committedAdmission(t, s, admissionInput(admissionKeyB, "b"), "other")
	result, err := s.admit(id, &token, input)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	fixture, err := decodeSnapshot(readAdmissionFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	// This swap preserves the loader's one-to-one mapping and job references.
	// Only the original submission and matching receipt expose the conflict.
	fixture.admissions[0].jobID, fixture.admissions[1].jobID = fixture.admissions[1].jobID, fixture.admissions[0].jobID
	writeAdmissionFixture(t, path, fixture)
	before := readAdmissionFile(t, path)

	s = reopenAdmissionTestStore(t, path)
	result, err = s.admit(id, &token, input)
	requireRejectedAdmission(t, result, err, kindInvalidSnapshot)
	result, err = s.admit(id, nil, input)
	requireRejectedAdmission(t, result, err, kindStoreBlocked)
	if !bytes.Equal(readAdmissionFile(t, path), before) {
		t.Fatal("corruption handling rewrote the snapshot")
	}
}

func TestAdmissionRetainedReceiptRequiresOriginalJobID(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	original := committedAdmission(t, s, input, "initial")
	other := admissionInput(admissionKeyB, "b")
	committedAdmission(t, s, other, "other")
	healthyBytes := readAdmissionFile(t, path)
	result, err := s.admit(id, &original, input)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)
	if result.receipt != s.snapshot.recentCommits[0] {
		t.Fatal("exact replay did not return the original receipt")
	}

	proposed := admissionInput(admissionKeyA, "proposed")
	fresh := admissionToken(t, id, s.snapshot.revision, "fresh-proposal", proposed)
	for _, token := range []*commitToken{nil, &fresh} {
		result, err := s.admit(id, token, proposed)
		requireExistingAdmission(t, result, err, input.initialJob.JobID)
		if result.receipt != (commitReceipt{}) || !bytes.Equal(readAdmissionFile(t, path), healthyBytes) {
			t.Fatal("an ordinary repeat admission created a new receipt or file state")
		}
	}

	fixture := s.snapshot.clone()
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	// Preserve every structural reference and the original digest. Changing
	// both the key and receipt targets fools a check of only their agreement.
	fixture.admissions[0].jobID, fixture.admissions[1].jobID = fixture.admissions[1].jobID, fixture.admissions[0].jobID
	fixture.recentCommits[0].jobID = other.initialJob.JobID
	writeAdmissionFixture(t, path, fixture)
	before := readAdmissionFile(t, path)
	s = reopenAdmissionTestStore(t, path)
	if !reflect.DeepEqual(*s.snapshot, fixture) {
		t.Fatal("valid structural fixture changed while opening")
	}
	result, err = s.admit(id, &original, input)
	requireRejectedAdmission(t, result, err, kindInvalidSnapshot)
	result, err = s.admit(id, nil, other)
	requireRejectedAdmission(t, result, err, kindStoreBlocked)
	newInput := admissionInput("ozam:00000000-0000-0000-0000-00000000000c", "c")
	newToken := admissionToken(t, id, fixture.revision, "new-admission", newInput)
	result, err = s.admit(id, &newToken, newInput)
	requireRejectedAdmission(t, result, err, kindStoreBlocked)
	if !bytes.Equal(readAdmissionFile(t, path), before) || !reflect.DeepEqual(*s.snapshot, fixture) {
		t.Fatal("replay attribution failure changed the file or committed model")
	}
}

func TestAdmissionRetainedReceiptRejectsMissingMappingOrJob(t *testing.T) {
	for _, tc := range []struct {
		name   string
		remove func(*snapshot)
	}{
		{"mapping", func(s *snapshot) { s.admissions = []admissionRecord{} }},
		{"referenced job", func(s *snapshot) { s.records = []domain.JobRecord{} }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, path := openAdmissionTestStore(t)
			id := s.snapshot.storeID
			input := admissionInput(admissionKeyA, "a")
			token := committedAdmission(t, s, input, "initial")
			result, err := s.admit(id, &token, input)
			requireExistingAdmission(t, result, err, input.initialJob.JobID)
			before := readAdmissionFile(t, path)
			// Open would reject these invalid snapshots. Inject the missing
			// member to isolate the existing token path's integrity checks.
			tc.remove(s.snapshot)
			result, err = s.admit(id, &token, input)
			requireRejectedAdmission(t, result, err, kindInvalidSnapshot)
			result, err = s.admit(id, &token, input)
			requireRejectedAdmission(t, result, err, kindStoreBlocked)
			if !bytes.Equal(readAdmissionFile(t, path), before) {
				t.Fatal("missing references caused a file write")
			}
		})
	}
}

func TestAdmissionRetainedReceiptForMalformedKeyBlocksStore(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	input := admissionInput(admissionKeyA, "a")
	token := committedAdmission(t, s, input, "initial")
	malformed := input
	malformed.key = "invalid-admission-key"
	contradictory := admissionToken(t, id, token.baseRevision, token.commitID, malformed)

	result, err := s.admit(id, nil, malformed)
	requireRejectedAdmission(t, result, err, kindInvalidCommand)
	result, err = s.admit(id, &token, input)
	requireExistingAdmission(t, result, err, input.initialJob.JobID)
	fixture := s.snapshot.clone()
	fixture.recentCommits[0].fingerprint = contradictory.fingerprint
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	writeAdmissionFixture(t, path, fixture)
	s = reopenAdmissionTestStore(t, path)

	result, err = s.admit(id, &contradictory, malformed)
	requireRejectedAdmission(t, result, err, kindInvalidSnapshot)
	result, err = s.admit(id, nil, input)
	requireRejectedAdmission(t, result, err, kindStoreBlocked)
}

func TestAdmissionRejectsGlobalCollisionWithoutPublishing(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	first := admissionInput(admissionKeyA, "a")
	committedAdmission(t, s, first, "initial")
	before := readAdmissionFile(t, path)
	input := admissionInput(admissionKeyB, "b")
	input.initialJob.AttemptID = first.initialJob.AttemptID
	if _, err := domain.NewInitialJobRecord(input.initialJob); err != nil {
		t.Fatalf("collision fixture must be valid on its own: %v", err)
	}
	token := admissionToken(t, id, 1, "colliding", input)
	result, err := s.admit(id, &token, input)
	requireRejectedAdmission(t, result, err, kindInvalidSnapshot)
	if s.snapshot.revision != 1 || len(s.snapshot.admissions) != 1 || !bytes.Equal(readAdmissionFile(t, path), before) {
		t.Fatal("invalid candidate changed the committed state")
	}
	committedAdmission(t, s, admissionInput(admissionKeyB, "b"), "new")
}

func TestAdmissionRecentReceiptExpiryAndMaxRevision(t *testing.T) {
	for _, revision := range []uint64{257, math.MaxUint64} {
		t.Run(fmt.Sprint(revision), func(t *testing.T) {
			s, path := openAdmissionTestStore(t)
			id := s.snapshot.storeID
			input := admissionInput(admissionKeyA, "a")
			expired := committedAdmission(t, s, input, "expired")
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			fixture, err := decodeSnapshot(readAdmissionFile(t, path))
			if err != nil {
				t.Fatal(err)
			}
			fixture.revision = revision
			fixture.recentCommits = nil
			for i := uint64(0); i < recentCommitLimit; i++ {
				receipt := modelReceipt(fixture, revision-recentCommitLimit+1+i)
				fixture.recentCommits = append(fixture.recentCommits, receipt)
			}
			writeAdmissionFixture(t, path, fixture)
			before := readAdmissionFile(t, path)
			s = reopenAdmissionTestStore(t, path)
			result, err := s.admit(id, &expired, input)
			requireExistingAdmission(t, result, err, input.initialJob.JobID)
			if result.receipt != (commitReceipt{}) {
				t.Fatal("expired token unexpectedly returned a receipt")
			}
			// Even at the maximum revision, checking an existing key does not
			// require a revision increment.
			fresh := admissionToken(t, id, revision, "fresh", input)
			result, err = s.admit(id, &fresh, input)
			requireExistingAdmission(t, result, err, input.initialJob.JobID)
			if revision == math.MaxUint64 {
				other := admissionInput(admissionKeyB, "b")
				token := admissionToken(t, id, revision, "fresh-new-key", other)
				result, err = s.admit(id, &token, other)
				requireRejectedAdmission(t, result, err, kindRevisionExhausted)
			}
			if !bytes.Equal(readAdmissionFile(t, path), before) {
				t.Fatal("existing admission or rejected mutation changed the file")
			}
		})
	}
}

func TestAdmissionConcurrentSameKeyCommitsOnce(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	id := s.snapshot.storeID
	inputs := []admitCommand{admissionInput(admissionKeyA, "a"), admissionInput(admissionKeyA, "b")}
	tokens := []commitToken{admissionToken(t, id, 0, "a", inputs[0]), admissionToken(t, id, 0, "b", inputs[1])}
	results, failures := raceAdmissions(s, id, tokens, inputs)
	counts := map[commandOutcome]int{}
	for i, result := range results {
		if failures[i] != nil {
			t.Fatalf("submission %d: %v", i, failures[i])
		}
		counts[result.outcome]++
	}
	first, second := results[0].record.Job().ID, results[1].record.Job().ID
	if counts[commandCommitted] != 1 || counts[commandExistingAdmission] != 1 || first == "" || first != second {
		t.Fatalf("duplicate admission did not resolve to one job: outcomes %v, job IDs %q and %q", counts, first, second)
	}
	restored, err := decodeSnapshot(readAdmissionFile(t, path))
	if err != nil {
		t.Fatal(err)
	}
	if restored.revision != 1 || len(restored.records) != 1 || len(restored.admissions) != 1 ||
		len(restored.recentCommits) != 1 || restored.admissions[0].jobID != first ||
		restored.recentCommits[0].jobID != first {
		t.Fatal("competing new admissions published more than one job or mismatched metadata")
	}
}

func TestAdmissionConcurrentSameKeyDifferentRequestsConflict(t *testing.T) {
	s, path := openAdmissionTestStore(t)
	base := s.snapshot.clone()
	inputs := []admitCommand{admissionInput(admissionKeyA, "a"), admissionInput(admissionKeyA, "b")}
	inputs[1].normalizedRequest = []byte{0xff, 'b'}
	tokens := []commitToken{
		admissionToken(t, base.storeID, base.revision, "a", inputs[0]),
		admissionToken(t, base.storeID, base.revision, "b", inputs[1]),
	}
	for i, input := range inputs {
		control, controlPath := openAdmissionTestStore(t)
		if err := control.Close(); err != nil {
			t.Fatal(err)
		}
		writeAdmissionFixture(t, controlPath, base)
		control = reopenAdmissionTestStore(t, controlPath)
		result, err := control.admit(base.storeID, &tokens[i], input)
		if err != nil || result.outcome != commandCommitted || result.record.Job().ID != input.initialJob.JobID {
			t.Fatalf("submission %d could not commit on its own from the same base: outcome %v, error %v", i, result.outcome, err)
		}
	}

	results, failures := raceAdmissions(s, base.storeID, tokens, inputs)
	winner := -1
	for i, result := range results {
		if result.outcome == commandCommitted && failures[i] == nil {
			if winner >= 0 {
				t.Fatal("both admissions committed from the same base and key")
			}
			winner = i
			continue
		}
		requireRejectedAdmission(t, result, failures[i], kindAdmissionConflict)
	}
	if winner < 0 {
		t.Fatal("neither competing submission committed")
	}
	input, token := inputs[winner], tokens[winner]
	expectedRecord, err := domain.NewInitialJobRecord(input.initialJob)
	if err != nil {
		t.Fatal(err)
	}
	expectedReceipt := commitReceipt{
		storeID: base.storeID, baseRevision: base.revision, resultRevision: 1, commitID: token.commitID,
		fingerprintVersion: 1, fingerprint: token.fingerprint, jobID: input.initialJob.JobID,
	}
	if !reflect.DeepEqual(results[winner].record, expectedRecord) || results[winner].receipt != expectedReceipt {
		t.Fatal("winning result did not carry the original job history and receipt")
	}
	expected := snapshot{
		storeID: base.storeID, revision: 1, records: []domain.JobRecord{expectedRecord},
		admissions: []admissionRecord{{
			key: admissionKeyA, jobID: input.initialJob.JobID, requestComparisonVersion: 1,
			normalizedRequest: bytes.Clone(input.normalizedRequest),
		}},
		recentCommits: []commitReceipt{expectedReceipt},
	}
	wire := readAdmissionFile(t, path)
	restored, err := decodeSnapshot(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored, expected) || !reflect.DeepEqual(*s.snapshot, expected) {
		t.Fatal("competing requests did not leave exactly the winning state in memory and on disk")
	}
	latest, err := s.admit(base.storeID, nil, input)
	requireExistingAdmission(t, latest, err, input.initialJob.JobID)
	if !reflect.DeepEqual(latest.record, expectedRecord) || latest.receipt != (commitReceipt{}) ||
		!bytes.Equal(readAdmissionFile(t, path), wire) {
		t.Fatal("reading the winner changed or lost its committed history")
	}
}

func raceAdmissions(s *Store, id string, tokens []commitToken, inputs []admitCommand) ([]commandResult, []error) {
	results := make([]commandResult, len(inputs))
	failures := make([]error, len(inputs))
	start := make(chan struct{})
	ready := make(chan struct{}, len(inputs))
	var requests sync.WaitGroup
	for i := range inputs {
		requests.Add(1)
		go func() {
			defer requests.Done()
			ready <- struct{}{}
			<-start
			results[i], failures[i] = s.admit(id, &tokens[i], inputs[i])
		}()
	}
	for range inputs {
		<-ready
	}
	close(start)
	requests.Wait()
	return results, failures
}
