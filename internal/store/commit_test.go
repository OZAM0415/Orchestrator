//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const commitTestStoreID = "00000000000000000000000000000042"
const commitTestKey = "ozam:00000000-0000-0000-0000-000000000042"

var commitTestTime = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)

func openCommitFixture(t *testing.T, initial snapshot, ops fileOps) *Store {
	t.Helper()
	if !fileLockingSupported {
		t.Skip("platform does not support store locking")
	}
	data, err := encodeSnapshot(initial)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "store")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, snapshotName), data, storeFileMode); err != nil {
		t.Fatal(err)
	}
	handle, err := open(path, ops)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := handle.Close(); err != nil {
			t.Error(err)
		}
	})
	readyStoreTest(t, handle)
	return handle
}

func commitTestSnapshot(t *testing.T, revision uint64) snapshot {
	t.Helper()
	job, err := domain.NewInitialJobRecord(domain.InitialJobInput{
		JobID: "job-42", AttemptID: "attempt-42",
		JobAcceptedEventID: "accepted-42", AttemptCreatedEventID: "created-42",
		Execution:   domain.ExecutionSpec{Module: "m", ModuleVersion: "v1", Backend: "b", Timeout: time.Second},
		RetryPolicy: domain.RetryPolicy{MaxAttempts: 1, Version: "v1"}, At: commitTestTime,
	})
	if err != nil {
		t.Fatal(err)
	}
	s := newSnapshot(commitTestStoreID)
	s.revision = revision
	s.records = append(s.records, job)
	s.admissions = append(s.admissions, admissionRecord{
		key: commitTestKey, jobID: job.Job().ID, requestComparisonVersion: 1, normalizedRequest: []byte("request"),
	})
	count := min(revision, recentCommitLimit)
	for i := uint64(0); i < count; i++ {
		result := revision - count + 1 + i
		s.recentCommits = append(s.recentCommits, commitReceipt{
			storeID: s.storeID, baseRevision: result - 1, resultRevision: result,
			commitID: "commit", fingerprintVersion: 1, fingerprint: fmt.Sprintf("%064x", result), jobID: job.Job().ID,
		})
	}
	return s
}

func commitTestToken(t *testing.T, input fingerprintCommand, revision uint64, id string) commitToken {
	t.Helper()
	token := commitToken{storeID: commitTestStoreID, baseRevision: revision, commitID: id, fingerprintVersion: 1}
	var err error
	token.fingerprint, err = commandFingerprint(token, input)
	if err != nil {
		t.Fatal(err)
	}
	return token
}

func TestCommitPublicationFailures(t *testing.T) {
	if !fileLockingSupported {
		t.Skip("platform does not support store locking")
	}
	for _, tc := range []struct {
		name    string
		hook    func(*fileOps, *bool)
		outcome commandOutcome
		blocked bool
		onDisk  uint64
	}{
		{"temp create ENOSPC", func(ops *fileOps, _ *bool) {
			ops.createTemp = func(string, string) (*os.File, error) { return nil, syscall.ENOSPC }
		}, commandNotApplied, false, 0},
		{"temp create EIO", func(ops *fileOps, _ *bool) {
			ops.createTemp = func(string, string) (*os.File, error) { return nil, syscall.EIO }
		}, commandNotApplied, true, 0},
		{"temp write ENOSPC", func(ops *fileOps, _ *bool) {
			ops.write = func(*os.File, []byte) (int, error) { return 0, syscall.ENOSPC }
		}, commandNotApplied, false, 0},
		{"temp write ENOSPC joined with close EIO", func(ops *fileOps, _ *bool) {
			ops.write = func(*os.File, []byte) (int, error) { return 0, syscall.ENOSPC }
			ops.close = func(f *os.File) error {
				err := f.Close()
				if filepath.Ext(f.Name()) == ".tmp" {
					return errors.Join(err, syscall.EIO)
				}
				return err
			}
		}, commandNotApplied, true, 0},
		{"temp write short", func(ops *fileOps, _ *bool) {
			ops.write = func(f *os.File, data []byte) (int, error) { return f.Write(data[:len(data)/2]) }
		}, commandNotApplied, true, 0},
		{"temp sync", func(ops *fileOps, _ *bool) {
			ops.sync = func(f *os.File) error {
				if filepath.Ext(f.Name()) == ".tmp" {
					return syscall.ENOSPC
				}
				return f.Sync()
			}
		}, commandNotApplied, true, 0},
		{"temp close", func(ops *fileOps, _ *bool) {
			ops.close = func(f *os.File) error {
				err := f.Close()
				if filepath.Ext(f.Name()) == ".tmp" {
					return errors.Join(err, errors.New("unspecified close failure"))
				}
				return err
			}
		}, commandNotApplied, true, 0},
		{"rename invocation failed", func(ops *fileOps, _ *bool) {
			ops.rename = func(string, string) error { return syscall.ENOSPC }
		}, commandUncertain, true, 0},
		{"rename returned error after replacement", func(ops *fileOps, _ *bool) {
			ops.rename = func(from, to string) error {
				if err := os.Rename(from, to); err != nil {
					return err
				}
				return syscall.EIO
			}
		}, commandUncertain, true, 1},
		{"directory sync", func(ops *fileOps, armed *bool) {
			ops.sync = func(f *os.File) error {
				if *armed && filepath.Base(f.Name()) == "store" {
					return syscall.EIO
				}
				return f.Sync()
			}
		}, commandUncertain, true, 1},
		{"directory close after durable commit", func(ops *fileOps, armed *bool) {
			ops.close = func(f *os.File) error {
				err := f.Close()
				if *armed && filepath.Base(f.Name()) == "store" {
					return errors.Join(err, errors.New("unspecified directory cleanup error"))
				}
				return err
			}
		}, commandCommitted, true, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := cancelRequestCommand{jobID: "job-42", at: commitTestTime.Add(time.Second), eventIDs: []domain.EventID{"cancel-42"}}
			token := commitTestToken(t, input, 0, "candidate")
			control := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
			controlResult, err := control.cancelRequest(token, input)
			if err != nil || controlResult.outcome != commandCommitted {
				t.Fatalf("control command = %v, %v", controlResult.outcome, err)
			}

			var ops fileOps
			armed := false
			tc.hook(&ops, &armed)
			handle := openCommitFixture(t, commitTestSnapshot(t, 0), ops)
			armed = true
			before := bytes.Clone(handle.wire)
			beforeRecords := handle.snapshot.records[0].Events()
			result, err := handle.cancelRequest(token, input)
			if err == nil || result.outcome != tc.outcome || (handle.blocked != nil) != tc.blocked {
				t.Fatalf("command outcome = %v, err = %v, blocked = %t", result.outcome, err, handle.blocked != nil)
			}
			disk, err := os.ReadFile(filepath.Join(handle.path, snapshotName))
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := decodeSnapshot(disk)
			if err != nil || decoded.revision != tc.onDisk {
				t.Fatalf("disk revision = %d, %v", decoded.revision, err)
			}
			switch result.outcome {
			case commandCommitted:
				if result.receipt != controlResult.receipt || handle.snapshot.revision != 1 ||
					handle.snapshot.recentCommits[0] != result.receipt || !bytes.Equal(handle.wire, disk) {
					t.Fatal("cleanup failure lost the committed state or receipt")
				}
			default:
				if handle.snapshot.revision != 0 || !bytes.Equal(handle.wire, before) ||
					!reflect.DeepEqual(handle.snapshot.records[0].Events(), beforeRecords) {
					t.Fatal("an unconfirmed candidate changed the published memory state")
				}
			}
			if tc.outcome == commandUncertain {
				if handle.pending == nil || handle.pending.token != token ||
					!bytes.Equal(handle.pending.base.wire, before) || !bytes.Equal(handle.pending.candidate.wire, control.wire) {
					t.Fatal("uncertain publication did not preserve both exact images and token")
				}
			} else if handle.pending != nil {
				t.Fatal("a known result left an unresolved write")
			}
			if tc.blocked {
				if _, err := handle.cancelRequest(token, input); !hasCommitErrorKind(err, kindStoreBlocked) {
					t.Fatalf("blocked write returned %v", err)
				}
				admit := admitCommand{key: commitTestKey, requestComparisonVersion: 1, normalizedRequest: []byte("request")}
				if _, err := handle.admit(commitTestStoreID, nil, admit); !hasCommitErrorKind(err, kindStoreBlocked) {
					t.Fatalf("blocked existing admission returned %v", err)
				}
			}
		})
	}
}

func hasCommitErrorKind(err error, kind errorKind) bool {
	var detail interface{ Kind() string }
	return errors.As(err, &detail) && detail.Kind() == string(kind)
}

func TestCommitRetainsOriginalImageAndAbsolutePath(t *testing.T) {
	if !fileLockingSupported {
		t.Skip("platform does not support store locking")
	}
	base := t.TempDir()
	dir := filepath.Join(base, "store")
	if err := Create(dir); err != nil {
		t.Fatal(err)
	}
	original := commitTestSnapshot(t, 0)
	canonical, err := encodeSnapshot(original)
	if err != nil {
		t.Fatal(err)
	}
	var envelope struct {
		Body json.RawMessage `json:"snapshot"`
	}
	if err := json.Unmarshal(canonical, &envelope); err != nil {
		t.Fatal(err)
	}
	body := bytes.Replace(envelope.Body, []byte(`"SchemaVersion":1`), []byte(`"\u0053chemaVersion" : 1`), 1)
	checksum := fmt.Sprintf("%x", sha256.Sum256(body))
	wire := []byte(fmt.Sprintf(" \n{ \"sha256\": \"%s\",\n \"snapshot\": %s }\n", checksum, body))
	if err := os.WriteFile(filepath.Join(dir, snapshotName), wire, storeFileMode); err != nil {
		t.Fatal(err)
	}

	t.Chdir(base)
	handle, err := open("store", fileOps{rename: func(from, to string) error {
		if to != filepath.Join(dir, snapshotName) {
			t.Fatalf("rename used unexpected destination %q", to)
		}
		if err := os.Rename(from, to); err != nil {
			return err
		}
		return syscall.EIO
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = handle.Close() })
	readyStoreTest(t, handle)
	t.Chdir(t.TempDir())
	input := cancelRequestCommand{jobID: "job-42", at: commitTestTime, eventIDs: []domain.EventID{"cancel-42"}}
	token := commitTestToken(t, input, 0, "candidate")
	result, err := handle.cancelRequest(token, input)
	if result.outcome != commandUncertain || !errors.Is(err, syscall.EIO) {
		t.Fatalf("commit = %v, %v", result.outcome, err)
	}
	pending := handle.pending
	if pending == nil || pending.base.checksum != checksum || !bytes.Equal(pending.base.wire, wire) ||
		!bytes.Equal(pending.base.body, body) || pending.phase != publicationRename {
		t.Fatal("original wire snapshot was not preserved exactly")
	}
	onDisk, err := os.ReadFile(filepath.Join(dir, snapshotName))
	if err != nil || !bytes.Equal(pending.candidate.wire, onDisk) {
		t.Fatalf("candidate wire differs from disk: %v", err)
	}
}

func TestCommitWindowAndRevisionLimit(t *testing.T) {
	t.Run("255 then 256", func(t *testing.T) {
		initial := commitTestSnapshot(t, 255)
		input := cancelRequestCommand{jobID: "job-42", at: commitTestTime, eventIDs: []domain.EventID{"cancel-42"}}
		first := commitTestToken(t, input, 0, "commit")
		// The fixture holds A plus 254 later receipts.
		initial.recentCommits[0].fingerprint = first.fingerprint
		handle := openCommitFixture(t, initial, fileOps{})
		tok := commitTestToken(t, input, 255, "commit")
		// Same CommitID at a different base remains valid.
		result, err := handle.cancelRequest(tok, input)
		if err != nil || result.outcome != commandCommitted || handle.snapshot.revision != 256 {
			t.Fatalf("command at 255 = %v, %v", result, err)
		}
		got, err := handle.cancelRequest(first, input)
		if err != nil || got.outcome != commandReplayed || got.receipt.baseRevision != 0 {
			t.Fatalf("A at revision 256 = %v, %v", got, err)
		}
		previous := handle.snapshot
		previousReceipts := append([]commitReceipt(nil), previous.recentCommits...)
		// Use an admitted second job to make one more actual change.
		newJob := admitCommand{key: "ozam:00000000-0000-0000-0000-000000000043", requestComparisonVersion: 1,
			initialJob: domain.InitialJobInput{
				JobID: "job-43", AttemptID: "attempt-43", JobAcceptedEventID: "accepted-43", AttemptCreatedEventID: "created-43",
				Execution:   domain.ExecutionSpec{Module: "m", ModuleVersion: "v1", Backend: "b", Timeout: time.Second},
				RetryPolicy: domain.RetryPolicy{MaxAttempts: 1, Version: "v1"}, At: commitTestTime,
			}}
		next := commitTestToken(t, newJob, 256, "commit")
		got, err = handle.admit(commitTestStoreID, &next, newJob)
		if err != nil || got.outcome != commandCommitted || len(handle.snapshot.recentCommits) != 256 ||
			handle.snapshot.recentCommits[0].resultRevision != 2 || !reflect.DeepEqual(previous.recentCommits, previousReceipts) {
			t.Fatalf("window advance failed: %v, %v", got.outcome, err)
		}
		if _, err := handle.cancelRequest(first, input); !hasCommitErrorKind(err, kindBaseConflict) || handle.blocked != nil {
			t.Fatalf("expired A returned %v, blocked = %t", err, handle.blocked != nil)
		}
	})
	t.Run("maximum permits reads and no-op", func(t *testing.T) {
		initial := commitTestSnapshot(t, math.MaxUint64)
		input := cancelRequestCommand{jobID: "job-42", at: commitTestTime, eventIDs: []domain.EventID{"cancel-42"}}
		first := commitTestToken(t, input, math.MaxUint64-1, "commit")
		initial.recentCommits[len(initial.recentCommits)-1].fingerprint = first.fingerprint
		cancelled, changed, err := initial.records[0].WithCancelRequest(input.at, input.eventIDs...)
		if err != nil || !changed {
			t.Fatalf("prepare cancelling job: changed = %t, err = %v", changed, err)
		}
		initial.records[0] = cancelled
		handle := openCommitFixture(t, initial, fileOps{})
		if got, err := handle.cancelRequest(first, input); err != nil || got.outcome != commandReplayed {
			t.Fatalf("replay at MaxUint64 = %v, %v", got.outcome, err)
		}
		tok := commitTestToken(t, input, math.MaxUint64, "noop")
		if got, err := handle.cancelRequest(tok, input); err != nil || got.outcome != commandUnchanged {
			t.Fatalf("no-op at MaxUint64 = %v, %v", got.outcome, err)
		}
		existing := admitCommand{key: commitTestKey, requestComparisonVersion: 1, normalizedRequest: []byte("request")}
		if got, err := handle.admit(commitTestStoreID, nil, existing); err != nil || got.outcome != commandExistingAdmission {
			t.Fatalf("admission return at MaxUint64 = %v, %v", got.outcome, err)
		}
	})
	t.Run("maximum rejects a real change", func(t *testing.T) {
		handle := openCommitFixture(t, commitTestSnapshot(t, math.MaxUint64), fileOps{})
		input := cancelRequestCommand{jobID: "job-42", at: commitTestTime, eventIDs: []domain.EventID{"cancel-42"}}
		tok := commitTestToken(t, input, math.MaxUint64, "cannot-write")
		if _, err := handle.cancelRequest(tok, input); !hasCommitErrorKind(err, kindRevisionExhausted) || handle.blocked != nil {
			t.Fatalf("real change at MaxUint64 = %v, blocked = %t", err, handle.blocked != nil)
		}
	})
}

func TestCommitSerializesCloseAndAccessAcrossDirectorySync(t *testing.T) {
	enterSync := make(chan struct{})
	releaseSync := make(chan struct{})
	release := sync.OnceFunc(func() { close(releaseSync) })
	defer release()
	armed := false
	var handle *Store
	var revisionBeforeSync uint64
	handle = openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{sync: func(f *os.File) error {
		if armed && filepath.Base(f.Name()) == "store" {
			// The publishing goroutine is still holding the store mutex.
			revisionBeforeSync = handle.snapshot.revision
			close(enterSync)
			<-releaseSync
		}
		return f.Sync()
	}})
	armed = true
	input := cancelRequestCommand{jobID: "job-42", at: commitTestTime, eventIDs: []domain.EventID{"cancel-42"}}
	token := commitTestToken(t, input, 0, "commit")
	type response struct {
		result commandResult
		err    error
	}
	writeDone := make(chan response, 1)
	go func() {
		result, err := handle.cancelRequest(token, input)
		writeDone <- response{result: result, err: err}
	}()
	select {
	case <-enterSync:
	case got := <-writeDone:
		t.Fatalf("command returned before directory sync: %v, %v", got.result.outcome, got.err)
	case <-time.After(5 * time.Second):
		t.Fatal("command did not reach directory sync")
	}
	if revisionBeforeSync != 0 {
		t.Fatal("publisher exposed new state before directory sync")
	}
	if handle.mu.TryLock() {
		handle.mu.Unlock()
		t.Fatal("publisher released the mutex before directory sync")
	}
	other, err := Open(handle.path)
	if err == nil {
		_ = other.Close()
		t.Fatal("store ownership was released before the publication outcome")
	}
	if !hasCommitErrorKind(err, kindLocked) {
		t.Fatalf("competing open returned %v", err)
	}
	readStarted := make(chan struct{})
	readDone := make(chan response, 1)
	go func() {
		close(readStarted)
		result, err := handle.cancelRequest(token, input)
		readDone <- response{result: result, err: err}
	}()
	closeStarted := make(chan struct{})
	closeDone := make(chan error, 1)
	go func() {
		close(closeStarted)
		closeDone <- handle.Close()
	}()
	<-readStarted
	<-closeStarted
	select {
	case <-closeDone:
		t.Fatal("Close completed before directory sync")
	case <-readDone:
		t.Fatal("command completed before directory sync")
	default:
	}
	release()
	if got := <-writeDone; got.err != nil || got.result.outcome != commandCommitted || got.result.receipt.resultRevision != 1 {
		t.Fatalf("publication = %v, %v", got.result, got.err)
	}
	if err := <-closeDone; err != nil {
		t.Fatalf("Close returned %v", err)
	}
	// The serialized replay can run immediately before or after Close.
	replayed := <-readDone
	if replayed.err == nil {
		if replayed.result.outcome != commandReplayed || replayed.result.receipt.resultRevision != 1 {
			t.Fatalf("competing command returned %v", replayed.result)
		}
	} else if !hasCommitErrorKind(replayed.err, kindStoreClosed) {
		t.Fatalf("competing command returned %v", replayed.err)
	}
	reopened, err := Open(handle.path)
	if err != nil {
		t.Fatal(err)
	}
	defer reopened.Close()
	if reopened.snapshot.revision != 1 || reopened.snapshot.records[0].Job().Status != domain.JobCancelling {
		t.Fatal("Close interrupted the durable commit")
	}
}

func TestDecodedImageOwnsExactWireBytes(t *testing.T) {
	source := []byte(" \n" + goldenSnapshotFile + "\n")
	expected := bytes.Clone(source)
	loaded, err := decodeSnapshotImage(source)
	if err != nil {
		t.Fatal(err)
	}
	for i := range source {
		source[i] = 0
	}
	if !bytes.Equal(loaded.wire, expected) || string(loaded.body) != goldenSnapshotBody ||
		loaded.checksum != "a6fe60f6ed3e5608ddc877dc328ecac91f13d4c8f8f9683682d859e30638954d" {
		t.Fatal("image shares the caller's input buffer or changed its bytes")
	}
}

func TestCommitPublishesCanonicalOrderWithoutReorderingBase(t *testing.T) {
	handle, path := openAdmissionTestStore(t)
	id := handle.snapshot.storeID
	committedAdmission(t, handle, admissionInput(admissionKeyA, "a"), "first")
	committedAdmission(t, handle, admissionInput(admissionKeyB, "b"), "second")
	// Reorder only the top-level arrays in the exact file. The v1 loader
	// accepts this, while a new publication must use the writer's order.
	var dto snapshotDTO
	if err := json.Unmarshal(handle.body, &dto); err != nil {
		t.Fatal(err)
	}
	dto.Records[0], dto.Records[1] = dto.Records[1], dto.Records[0]
	dto.Admissions[0], dto.Admissions[1] = dto.Admissions[1], dto.Admissions[0]
	body, err := json.Marshal(dto)
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(path, snapshotName)
	wire := fmt.Appendf(nil, `{"snapshot":%s,"sha256":"%x"}`, body, sha256.Sum256(body))
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, wire, storeFileMode); err != nil {
		t.Fatal(err)
	}
	handle = reopenAdmissionTestStore(t, path)
	base := handle.snapshot
	if base.records[0].Job().ID != "job-b" || base.admissions[0].key != admissionKeyB {
		t.Fatal("opening the file changed the original array order")
	}
	baseEvents := base.records[1].Events()
	input := cancelRequestCommand{jobID: "job-a", at: commitTestTime, eventIDs: []domain.EventID{"cancel-a"}}
	token := commitToken{storeID: id, baseRevision: 2, commitID: "cancel", fingerprintVersion: 1}
	token.fingerprint, err = commandFingerprint(token, input)
	if err != nil {
		t.Fatal(err)
	}
	if result, err := handle.cancelRequest(token, input); err != nil || result.outcome != commandCommitted {
		t.Fatalf("commit = %v, %v", result.outcome, err)
	}
	if base.records[0].Job().ID != "job-b" || base.admissions[0].key != admissionKeyB ||
		!reflect.DeepEqual(base.records[1].Events(), baseEvents) {
		t.Fatal("new publication modified the original model")
	}
	encoded := readAdmissionFile(t, path)
	fromDisk, err := decodeSnapshot(encoded)
	if err != nil {
		t.Fatal(err)
	}
	current := handle.snapshot
	if current.records[0].Job().ID != "job-a" || current.admissions[0].key != admissionKeyA ||
		!reflect.DeepEqual(*current, fromDisk) || !bytes.Equal(handle.wire, encoded) {
		t.Fatal("the committed in-memory model and the file are out of order")
	}
}
