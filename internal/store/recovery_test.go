//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func interruptCommitForRecovery(t *testing.T, s *Store, exchange bool, cause error) *pendingWrite {
	t.Helper()
	if s.phase != phaseReady {
		t.Fatal("expected a ready fixture before injecting the interrupted write")
	}
	input := cancelRequestCommand{jobID: "job-42", at: commitTestTime.Add(time.Second), eventIDs: []domain.EventID{"recover-cancel"}}
	token := commitTestToken(t, input, s.snapshot.revision, "recover-cancel")
	s.ops.rename = func(source, destination string) error {
		if exchange {
			if err := os.Rename(source, destination); err != nil {
				return err
			}
		}
		return cause
	}
	result, err := s.cancelRequest(token, input)
	s.ops = (fileOps{}).withDefaults()
	if result.outcome != commandUncertain || !errors.Is(err, cause) || s.pending == nil || s.phase != phaseBlocked {
		t.Fatalf("expected blocked uncertain write, got outcome %v, error %v, phase %v", result.outcome, err, s.phase)
	}
	return s.pending
}

func recoveryTargetForTest(t *testing.T, s *Store) SnapshotTarget {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	target, err := s.recoveryTargetLocked()
	if err != nil {
		t.Fatal(err)
	}
	return target
}

func recoverForTest(s *Store, target SnapshotTarget, confirmed bool) (CommitResolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.recoverLocked(target, confirmed)
}

func TestRecoverInterruptedPublication(t *testing.T) {
	for _, tc := range []struct {
		name     string
		exchange bool
		want     ResolutionOutcome
	}{
		{"exact base", false, ResolutionNotApplied},
		{"exact candidate", true, ResolutionConfirmed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
			pending := interruptCommitForRecovery(t, s, tc.exchange, syscall.EINTR)
			if s.fault.class != faultRetryable {
				t.Fatalf("interrupted rename fault class = %v", s.fault.class)
			}
			want := pending.base
			if tc.exchange {
				want = pending.candidate
			}
			target := recoveryTargetForTest(t, s)
			if target != snapshotTarget(want) {
				t.Fatalf("target = %+v, want %+v", target, snapshotTarget(want))
			}
			entriesBefore, err := os.ReadDir(s.path)
			if err != nil {
				t.Fatal(err)
			}
			var synced []string
			s.ops.sync = func(file *os.File) error {
				synced = append(synced, file.Name())
				if file.Name() == filepath.Join(s.path, snapshotName) {
					verified := make([]byte, len(want.wire))
					if _, err := file.ReadAt(verified, 0); err != nil || !bytes.Equal(verified, want.wire) {
						t.Fatalf("file Sync on unexpected image: %v", err)
					}
				}
				return file.Sync()
			}
			s.ops.rename = func(_, _ string) error {
				t.Error("retryable recovery unexpectedly republished the file")
				return syscall.EIO
			}
			result, err := recoverForTest(s, target, false)
			if err != nil || result.Outcome != tc.want || s.phase != phaseInactive || s.pending != nil || s.blocked != nil {
				t.Fatalf("recover = %+v, %v; phase %v", result, err, s.phase)
			}
			if tc.exchange {
				if !reflect.DeepEqual(result.Receipt, publicReceipt(want.snapshot.recentCommits[0])) {
					t.Fatal("recovery did not confirm the original receipt")
				}
			} else if result.Receipt != nil {
				t.Fatal("base recovery returned a receipt")
			}
			if !reflect.DeepEqual(synced, []string{filepath.Join(s.path, snapshotName), s.path}) ||
				!bytes.Equal(s.wire, want.wire) || !reflect.DeepEqual(s.snapshot, want.snapshot) {
				t.Fatal("recovery did not sync the matched file and directory in order")
			}
			entriesAfter, err := os.ReadDir(s.path)
			if err != nil || !reflect.DeepEqual(entriesBefore, entriesAfter) {
				t.Fatalf("recovery touched orphan files: %v", err)
			}
		})
	}
}

func TestRecoverRejectsUnexplainedImage(t *testing.T) {
	for _, name := range []string{"same checksum different wire", "same revision different body", "other lineage", "missing", "corrupt"} {
		t.Run(name, func(t *testing.T) {
			s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
			pending := interruptCommitForRecovery(t, s, true, syscall.EINTR)
			target := recoveryTargetForTest(t, s)
			path := filepath.Join(s.path, snapshotName)
			existing := bytes.Clone(pending.candidate.wire)
			var modified []byte
			var err error
			switch name {
			case "same checksum different wire":
				modified = append(existing, '\n')
			case "same revision different body", "other lineage":
				other := pending.candidate.snapshot.clone()
				other.admissions[0].normalizedRequest = []byte("unexplained request")
				if name == "other lineage" {
					other.storeID = "00000000000000000000000000000043"
					other.recentCommits[0].storeID = other.storeID
				}
				modified, err = encodeSnapshot(other)
			case "corrupt":
				modified = existing[:len(existing)/2]
			case "missing":
				err = os.Remove(path)
			}
			if err == nil && modified != nil {
				err = os.WriteFile(path, modified, storeFileMode)
			}
			if err != nil {
				t.Fatal(err)
			}
			s.ops.sync = func(*os.File) error {
				t.Error("unexplained image was synced")
				return syscall.EIO
			}
			result, err := recoverForTest(s, target, false)
			if err == nil || result.Outcome != ResolutionUncertain || s.phase != phaseBlocked ||
				s.pending != pending || !bytes.Equal(s.wire, pending.base.wire) {
				t.Fatalf("unexplained image = %+v, %v; phase %v", result, err, s.phase)
			}
			got, err := os.ReadFile(path)
			if modified == nil {
				if !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("missing file unexpectedly changed: %v", err)
				}
			} else if err != nil || !bytes.Equal(got, modified) {
				t.Fatalf("unexplained image was altered: %v", err)
			}
		})
	}
}

func TestRecoverDeviceFaultRepublishesIdenticalBytes(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EIO)
	target := recoveryTargetForTest(t, s)
	// An unsuccessful recovery attempt and a readable, checksummed file do
	// not erase the first device failure.
	result, err := recoverForTest(s, target, false)
	if err == nil || result.Outcome != ResolutionUncertain || s.fault.class != faultDevice || s.pending != pending {
		t.Fatalf("device fault was accepted without confirmation: %+v, %v", result, err)
	}
	var writes int
	s.ops.write = func(file *os.File, data []byte) (int, error) {
		writes++
		if !bytes.Equal(data, pending.candidate.wire) {
			t.Error("republication changed candidate bytes")
		}
		return file.Write(data)
	}
	s.ops.sync = func(file *os.File) error {
		if file.Name() == s.path {
			return syscall.EINTR
		}
		return file.Sync()
	}
	result, err = recoverForTest(s, target, true)
	if !errors.Is(err, syscall.EINTR) || result.Outcome != ResolutionUncertain || s.fault.class != faultDevice || s.pending != pending {
		t.Fatalf("uncertain re-publication = %+v, %v, class %v", result, err, s.fault.class)
	}
	s.ops.sync = (*os.File).Sync
	s.ops.close = func(file *os.File) error {
		err := file.Close()
		if file.Name() == s.path {
			return errors.Join(err, syscall.EIO)
		}
		return err
	}
	result, err = recoverForTest(s, target, true)
	if !errors.Is(err, syscall.EIO) || result.Outcome != ResolutionConfirmed ||
		!reflect.DeepEqual(result.Receipt, publicReceipt(pending.candidate.snapshot.recentCommits[0])) ||
		s.phase != phaseBlocked || s.pending != pending || !bytes.Equal(s.wire, pending.base.wire) ||
		s.fault.durableRecovery == nil || *s.fault.durableRecovery != target {
		t.Fatalf("durable recovery with cleanup failure = %+v, %v; phase %v", result, err, s.phase)
	}
	s.ops.close = (*os.File).Close
	result, err = recoverForTest(s, target, true)
	if err != nil || result.Outcome != ResolutionConfirmed || s.phase != phaseInactive || writes != 3 ||
		!bytes.Equal(s.wire, pending.candidate.wire) || !reflect.DeepEqual(s.snapshot, pending.candidate.snapshot) ||
		!errors.Is(s.fault.device, syscall.EIO) {
		t.Fatalf("recover = %+v, %v; phase %v; writes = %d", result, err, s.phase, writes)
	}
}

func TestRecoverCannotReverseDurableDecisionAfterCleanupFailure(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EIO)
	firm := recoveryTargetForTest(t, s)
	s.ops.close = func(file *os.File) error {
		err := file.Close()
		if file.Name() == s.path {
			return errors.Join(err, syscall.EIO)
		}
		return err
	}
	result, err := recoverForTest(s, firm, true)
	if result.Outcome != ResolutionConfirmed || !errors.Is(err, syscall.EIO) || s.phase != phaseBlocked {
		t.Fatalf("expected durable candidate with cleanup error, got %+v, %v", result, err)
	}
	s.ops.close = (*os.File).Close
	if err := os.WriteFile(filepath.Join(s.path, snapshotName), pending.base.wire, storeFileMode); err != nil {
		t.Fatal(err)
	}
	// The original base is recognizable, but its appearance contradicts the
	// independently established durability of the candidate before Close failed.
	result, err = recoverForTest(s, snapshotTarget(pending.base), true)
	if err == nil || result.Outcome != ResolutionUncertain || s.fault.class != faultIntegrity ||
		s.phase != phaseBlocked || s.pending != pending || s.fault.durableRecovery == nil || *s.fault.durableRecovery != firm {
		t.Fatalf("unexpected rollback reversed a committed recovery: %+v, %v", result, err)
	}
}

func TestRecoverRejectsChangedConfirmationTarget(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EINTR)
	old := recoveryTargetForTest(t, s)
	// Both paths are known, but the confirmation is specific to the bytes
	// examined by the operator before submitting it.
	if err := os.WriteFile(filepath.Join(s.path, snapshotName), pending.base.wire, storeFileMode); err != nil {
		t.Fatal(err)
	}
	result, err := recoverForTest(s, old, false)
	if err == nil || result.Outcome != ResolutionUncertain || s.phase != phaseBlocked || s.pending != pending {
		t.Fatalf("outdated target accepted: %+v, %v", result, err)
	}
	current := recoveryTargetForTest(t, s)
	result, err = recoverForTest(s, current, false)
	if err != nil || result.Outcome != ResolutionNotApplied || s.phase != phaseInactive {
		t.Fatalf("newly confirmed base = %+v, %v", result, err)
	}
}

func TestRecoverLaterSyncFailureRequiresDeviceConfirmation(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EINTR)
	target := recoveryTargetForTest(t, s)
	s.ops.sync = func(file *os.File) error {
		// Fail at the verified state.json descriptor, before directory Sync.
		if file.Name() == filepath.Join(s.path, snapshotName) {
			return syscall.EIO
		}
		return file.Sync()
	}
	result, err := recoverForTest(s, target, false)
	if !errors.Is(err, syscall.EIO) || result.Outcome != ResolutionUncertain || s.fault.class != faultDevice ||
		s.phase != phaseBlocked || s.pending != pending || !bytes.Equal(s.wire, pending.base.wire) {
		t.Fatalf("failed recovery did not preserve its pending images or device fault: %+v, %v", result, err)
	}
	s.ops.sync = (*os.File).Sync
	result, err = recoverForTest(s, target, false)
	if err == nil || result.Outcome != ResolutionUncertain || s.phase != phaseBlocked || s.pending != pending {
		t.Fatalf("device fault was forgotten after a sync could succeed: %+v, %v", result, err)
	}
	result, err = recoverForTest(s, target, true)
	if err != nil || result.Outcome != ResolutionConfirmed || s.phase != phaseInactive || s.pending != nil {
		t.Fatalf("confirmed recovery did not finish: %+v, %v", result, err)
	}
}

func TestRecoverSerializesCloseAndAuthority(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EINTR)
	session, request := testApproval(t, s, ApprovalRecover)
	syncing, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	defer release()
	s.ops.sync = func(file *os.File) error {
		if file.Name() == s.path {
			close(syncing)
			<-proceed
		}
		return file.Sync()
	}
	type reply struct {
		result CommitResolution
		err    error
	}
	recovered := make(chan reply, 1)
	go func() {
		result, err := s.submitApproval(session, request)
		recovered <- reply{result, err}
	}()
	select {
	case <-syncing:
	case err := <-recovered:
		t.Fatalf("recovery returned before directory sync: %+v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("recovery did not reach directory sync")
	}
	if s.mu.TryLock() {
		s.mu.Unlock()
		t.Fatal("recovery released the store lock before directory sync")
	}
	if other, err := Open(s.path); !hasCommitErrorKind(err, kindLocked) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("competing owner during recovery = %v", err)
	}
	started := make(chan struct{}, 2)
	closed, queried := make(chan error, 1), make(chan error, 1)
	go func() { started <- struct{}{}; closed <- s.Close() }()
	go func() {
		started <- struct{}{}
		_, _, err := s.Get("job-42")
		queried <- err
	}()
	<-started
	<-started
	select {
	case <-closed:
		t.Fatal("Close completed during recovery")
	case <-queried:
		t.Fatal("lookup completed during recovery")
	default:
	}
	release()
	if got := <-recovered; got.err != nil || got.result.Outcome != ResolutionConfirmed ||
		!reflect.DeepEqual(got.result.Receipt, publicReceipt(pending.candidate.snapshot.recentCommits[0])) {
		t.Fatalf("serialized recovery = %+v", got)
	}
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if err := <-queried; !hasCommitErrorKind(err, kindStoreNotReady) && !hasCommitErrorKind(err, kindStoreClosed) {
		t.Fatalf("lookup through recovery/Close = %v", err)
	}
	if !bytes.Equal(readFilesystemFixture(t, filepath.Join(s.path, snapshotName)), pending.candidate.wire) {
		t.Fatal("recovery/Close changed the expected publication")
	}
	requireCanReopen(t, s.path)
}

func TestRecoverRestartedDevicePreservesExactNoncanonicalBytes(t *testing.T) {
	seed := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	path := seed.path
	wire := append(bytes.Clone(seed.wire), ' ', '\n')
	if err := seed.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(path, snapshotName), wire, storeFileMode); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	if s.pending != nil || s.phase != phaseInactive {
		t.Fatal("reopen unexpectedly carried in-memory publication evidence")
	}
	// Exercise only the core beneath authentication: approval has recorded
	// independent operator evidence of a prior device failure for this file.
	s.mu.Lock()
	s.blockLocked(failure(kindIO, "operator reported an earlier device failure", syscall.EIO), faultDevice, "startup review")
	s.mu.Unlock()
	target := recoveryTargetForTest(t, s)
	var writes int
	s.ops.write = func(file *os.File, data []byte) (int, error) {
		writes++
		if !bytes.Equal(data, wire) {
			t.Error("republication normalized the confirmed wire image")
		}
		return file.Write(data)
	}
	result, err := recoverForTest(s, target, true)
	if err != nil || result != (CommitResolution{}) || s.phase != phaseInactive || writes != 1 || !bytes.Equal(s.wire, wire) ||
		s.snapshot.revision != 0 || len(s.snapshot.recentCommits) != 0 {
		t.Fatalf("device recovery changed existing history: %+v, %v; writes %d", result, err, writes)
	}
}

func TestRecoveryFaultClassification(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase publicationPhase
		err   error
		want  faultClass
	}{
		{"sync interrupted", publicationDirectorySync, &os.PathError{Op: "sync", Err: syscall.EINTR}, faultRetryable},
		{"rename interrupted", publicationRename, syscall.EINTR, faultRetryable},
		{"sync writes out of space", publicationDirectorySync, syscall.ENOSPC, faultDevice},
		{"write out of space plus device error", publicationTempWrite, errors.Join(syscall.ENOSPC, syscall.EIO), faultDevice},
		{"sync interrupted plus device error", publicationDirectorySync, errors.Join(syscall.EINTR, syscall.EIO), faultDevice},
		{"close interrupted", publicationDirectoryClose, syscall.EINTR, faultDevice},
		{"unknown", publicationDirectorySync, errors.New("unknown"), faultDevice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := classifyPublicationFault(tc.phase, tc.err); got != tc.want {
				t.Errorf("classify = %v, want %v", got, tc.want)
			}
		})
	}
}
