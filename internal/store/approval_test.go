//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sync"
	"syscall"
	"testing"
)

func openInactiveStoreTest(t *testing.T, ops fileOps) *Store {
	t.Helper()
	s, err := open(createFilesystemFixture(t), ops)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	return s
}

func testApproval(t *testing.T, s *Store, purpose ApprovalPurpose) (*adminSession, ApprovalSubmission) {
	t.Helper()
	session, err := s.openAdminSession(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.closeAdminSession(session) })
	challenge, err := s.beginApproval(session, purpose)
	if err != nil {
		t.Fatal(err)
	}
	return session, ApprovalSubmission{
		Challenge: challenge,
		Review:    OperatorReview{Record: "test-operator-record", History: HistoryReviewed},
	}
}

// readyStoreTest uses the same challenge and approval checks as the local
// adapter, with a synthetic authenticated connection limited to test code.
func readyStoreTest(t *testing.T, s *Store) ApprovalChallenge {
	t.Helper()
	session, request := testApproval(t, s, ApprovalActivate)
	defer s.closeAdminSession(session)
	if _, err := s.submitApproval(session, request); err != nil {
		t.Fatal(err)
	}
	return request.Challenge
}

func TestStoreApprovalLifecycle(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	if got := s.Diagnose(); got.Phase != "INACTIVE" || got.Target == nil {
		t.Fatalf("open diagnostics = %+v", got)
	}
	session, request := testApproval(t, s, ApprovalActivate)
	for _, wrong := range []struct {
		name string
		edit func(*ApprovalChallenge)
	}{
		{"nonce", func(c *ApprovalChallenge) { c.Nonce = "incorrect" }},
		{"store ID", func(c *ApprovalChallenge) { c.Target.StoreID = commitTestStoreID }},
		{"revision", func(c *ApprovalChallenge) { c.Target.Revision++ }},
		{"checksum", func(c *ApprovalChallenge) { c.Target.Checksum = "incorrect" }},
		{"wire digest", func(c *ApprovalChallenge) { c.Target.WireSHA256 = "incorrect" }},
		{"purpose", func(c *ApprovalChallenge) { c.Purpose = ApprovalRecover }},
	} {
		t.Run(wrong.name, func(t *testing.T) {
			input := request
			wrong.edit(&input.Challenge)
			if _, err := s.submitApproval(session, input); !hasCommitErrorKind(err, kindApprovalInvalid) {
				t.Fatalf("invalid approval = %v", err)
			}
		})
	}
	other, fresh := testApproval(t, s, ApprovalActivate)
	if _, err := s.submitApproval(other, request); !hasCommitErrorKind(err, kindApprovalInvalid) {
		t.Fatalf("old connection's nonce = %v", err)
	}
	if _, err := s.submitApproval(session, request); !hasCommitErrorKind(err, kindApprovalInvalid) {
		t.Fatalf("replaced connection's nonce = %v", err)
	}
	s.closeAdminSession(other)
	if _, err := s.submitApproval(other, fresh); !hasCommitErrorKind(err, kindApprovalInvalid) {
		t.Fatalf("ended session's approval = %v", err)
	}
	active, concurrent := testApproval(t, s, ApprovalActivate)
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		go func() {
			<-start
			_, err := s.submitApproval(active, concurrent)
			results <- err
		}()
	}
	close(start)
	var successes int
	for range 2 {
		if err := <-results; err == nil {
			successes++
		} else if !hasCommitErrorKind(err, kindApprovalInvalid) {
			t.Fatalf("replayed nonce = %v", err)
		}
	}
	if successes != 1 {
		t.Fatalf("approval consumed %d times", successes)
	}
	s.closeAdminSession(active)
	if got := s.Diagnose(); got.Phase != "READY" {
		t.Fatalf("closing approval connection revoked READY: %+v", got)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if got := s.Diagnose(); got.Phase != "CLOSED" || got.Target != nil {
		t.Fatalf("close diagnostics = %+v", got)
	}
}

func TestStoreApprovalRevalidatesExactImage(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	session, request := testApproval(t, s, ApprovalActivate)
	path := filepath.Join(s.path, snapshotName)
	altered := append([]byte(" \n"), s.wire...)
	if err := os.WriteFile(path, altered, storeFileMode); err != nil {
		t.Fatal(err)
	}
	if _, err := decodeSnapshotImage(altered); err != nil {
		t.Fatalf("control image should decode: %v", err)
	}
	_, err := s.submitApproval(session, request)
	requireFilesystemError(t, err, string(kindInvalidSnapshot), nil)
	if s.Diagnose().Phase != "BLOCKED" || !bytes.Equal(readFilesystemFixture(t, path), altered) {
		t.Fatal("a changed image was approved or rewritten")
	}
	if _, err := s.beginApproval(session, ApprovalActivate); !hasCommitErrorKind(err, kindStoreBlocked) {
		t.Fatalf("ordinary approval after integrity failure = %v", err)
	}
	if _, err := s.beginApproval(session, ApprovalRecover); !hasCommitErrorKind(err, kindStoreBlocked) {
		t.Fatalf("republication offered after integrity failure = %v", err)
	}
}

func TestStoreApprovalChecksIndependentCheckpoint(t *testing.T) {
	for _, tc := range []struct {
		name string
		edit func(*OperationalCheckpoint)
		ok   bool
	}{
		{"matching", func(*OperationalCheckpoint) {}, true},
		{"below minimum", func(c *OperationalCheckpoint) { c.MinimumRevision++ }, false},
		{"same revision with changed checksum", func(c *OperationalCheckpoint) { c.Checksum = string(bytes.Repeat([]byte{'0'}, 64)) }, false},
		{"later revision", func(c *OperationalCheckpoint) {
			c.MinimumRevision--
			c.Checksum = string(bytes.Repeat([]byte{'0'}, 64))
		}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := openInactiveStoreTest(t, fileOps{})
			// Make revision one a genuine persistent update, then reopen
			// without retaining the previous handle's activation.
			readyStoreTest(t, s)
			committedAdmission(t, s, admissionInput(admissionKeyA, "a"), "initial")
			path := s.path
			if err := s.Close(); err != nil {
				t.Fatal(err)
			}
			s, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer s.Close()
			session, request := testApproval(t, s, ApprovalActivate)
			checkpoint := &OperationalCheckpoint{StoreID: s.snapshot.storeID, MinimumRevision: 1, Checksum: s.checksum}
			tc.edit(checkpoint)
			request.Review.Checkpoint = checkpoint
			_, err = s.submitApproval(session, request)
			if tc.ok {
				if err != nil || s.Diagnose().Phase != "READY" {
					t.Fatalf("valid checkpoint = %v", err)
				}
			} else if !hasCommitErrorKind(err, kindInvalidSnapshot) || s.Diagnose().Phase != "BLOCKED" {
				t.Fatalf("conflicting checkpoint = %v, phase %s", err, s.Diagnose().Phase)
			}
		})
	}
}

func TestStoreKnownStartupDeviceErrorRequiresRepublicationAndFreshApproval(t *testing.T) {
	var renames int
	s := openInactiveStoreTest(t, fileOps{rename: func(from, to string) error {
		renames++
		return os.Rename(from, to)
	}})
	before := bytes.Clone(s.wire)
	session, request := testApproval(t, s, ApprovalActivate)
	request.Review.History = HistoryDeviceFault
	if _, err := s.submitApproval(session, request); !hasCommitErrorKind(err, kindRecoveryRequired) ||
		!s.Diagnose().RequiresDeviceReview || s.Diagnose().Phase != "BLOCKED" {
		t.Fatalf("ordinary activation with known fault = %v, %+v", err, s.Diagnose())
	}
	if _, err := s.beginApproval(session, ApprovalActivate); !hasCommitErrorKind(err, kindStoreBlocked) {
		t.Fatalf("known fault allowed another ordinary approval = %v", err)
	}
	session, repair := testApproval(t, s, ApprovalRecover)
	repair.Review.History = HistoryDeviceFault
	if _, err := s.submitApproval(session, repair); !hasCommitErrorKind(err, kindRecoveryRequired) || renames != 0 {
		t.Fatalf("repair without verified device image = %v, renames %d", err, renames)
	}
	verified := repair.Challenge.Target
	repair.Review.VerifiedImage = &verified
	if _, err := s.submitApproval(session, repair); err != nil || s.Diagnose().Phase != "INACTIVE" || renames != 1 {
		t.Fatalf("reviewed device repair = %v, renames %d, %+v", err, renames, s.Diagnose())
	}
	if !bytes.Equal(readFilesystemFixture(t, filepath.Join(s.path, snapshotName)), before) {
		t.Fatal("device repair changed persisted bytes")
	}
	if _, err := s.submitApproval(session, repair); !hasCommitErrorKind(err, kindApprovalInvalid) {
		t.Fatalf("repair confirmation reuse = %v", err)
	}
	readyStoreTest(t, s)
	if s.Diagnose().Phase != "READY" {
		t.Fatal("fresh approval failed to re-enable the repaired store")
	}
}

func TestStoreFaultRetainsEarlierDeviceEvidence(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	readyStoreTest(t, s)
	s.mu.Lock()
	s.blockLocked(syscall.EIO, faultDevice, "write")
	s.blockLocked(syscall.EINTR, faultRetryable, "recovery sync")
	class, primary, prior := s.fault.class, s.blocked, s.fault.device
	s.mu.Unlock()
	if class != faultDevice || !errors.Is(primary, syscall.EIO) || !errors.Is(prior, syscall.EIO) || !s.Diagnose().RequiresDeviceReview {
		t.Fatalf("later fault lost device evidence: class=%v primary=%v device=%v", class, primary, prior)
	}
}

func TestStoreApprovalRacesClose(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	session, request := testApproval(t, s, ApprovalActivate)
	var wg sync.WaitGroup
	start := make(chan struct{})
	var approveResult CommitResolution
	var approveErr, closeErr error
	wg.Add(2)
	go func() {
		defer wg.Done()
		<-start
		approveResult, approveErr = s.submitApproval(session, request)
	}()
	go func() {
		defer wg.Done()
		<-start
		closeErr = s.Close()
	}()
	close(start)
	wg.Wait()
	if closeErr != nil || s.Diagnose().Phase != "CLOSED" ||
		(approveErr != nil && !hasCommitErrorKind(approveErr, kindStoreClosed)) ||
		!reflect.DeepEqual(approveResult, CommitResolution{}) {
		t.Fatalf("close/approve = %v, %v, %+v", closeErr, approveErr, approveResult)
	}
}

func TestStoreApprovalRejectsCanceledConnectionBeforeCleanup(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	session, err := s.openAdminSession(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := s.beginApproval(session, ApprovalActivate)
	if err != nil {
		t.Fatal(err)
	}
	// Cancellation is already known, but the socket teardown callback has
	// not yet removed the session from the store.
	cancel()
	_, err = s.submitApproval(session, ApprovalSubmission{
		Challenge: challenge, Review: OperatorReview{Record: "test-operator-record", History: HistoryReviewed},
	})
	if !hasCommitErrorKind(err, kindApprovalInvalid) || s.Diagnose().Phase != "INACTIVE" {
		t.Fatalf("canceled management connection activated state: %v, %s", err, s.Diagnose().Phase)
	}
}

func TestStoreApprovalChecksConnectionAfterDurabilityVerification(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	verifying := false
	s := openInactiveStoreTest(t, fileOps{sync: func(file *os.File) error {
		err := file.Sync()
		if verifying && filepath.Base(file.Name()) == snapshotName {
			cancel()
		}
		return err
	}})
	session, err := s.openAdminSession(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	challenge, err := s.beginApproval(session, ApprovalActivate)
	if err != nil {
		t.Fatal(err)
	}
	verifying = true
	_, err = s.submitApproval(session, ApprovalSubmission{
		Challenge: challenge, Review: OperatorReview{Record: "test-operator-record", History: HistoryReviewed},
	})
	if !hasCommitErrorKind(err, kindApprovalInvalid) || s.Diagnose().Phase != "INACTIVE" {
		t.Fatalf("connection ended before activation: %v, %s", err, s.Diagnose().Phase)
	}
}
