package store

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"syscall"
)

// classifyPublicationFault allows simple resynchronization only after an
// isolated interruption at one of these steps. A joined error may include a
// writeback or cleanup failure and requires an operator-confirmed republication.
func classifyPublicationFault(phase publicationPhase, err error) faultClass {
	switch phase {
	case publicationTempSync, publicationRename, publicationDirectorySync, publicationRecoveryFileSync:
		for err != nil {
			if err == syscall.EINTR {
				return faultRetryable
			}
			err = errors.Unwrap(err)
		}
	}
	return faultDevice
}

func isWritebackError(err error) bool {
	return errors.Is(err, syscall.EIO)
}

// recoveryTargetLocked describes the verified main file without establishing
// durability. An authenticated session must confirm this target before recovery.
func (s *Store) recoveryTargetLocked() (SnapshotTarget, error) {
	if err := s.checkOwnershipLocked(); err != nil {
		return SnapshotTarget{}, err
	}
	if s.phase == phaseBlocked && s.fault.class == faultIntegrity {
		return SnapshotTarget{}, failure(kindStoreBlocked, "recover snapshot integrity failure", s.blocked)
	}
	file, image, err := s.openRecoveryImageLocked()
	if err != nil {
		return SnapshotTarget{}, err
	}
	if err := closeFile(file, "close verified recovery image", s.ops); err != nil {
		s.blockLocked(err, faultDevice, "inspect recovery image")
		return SnapshotTarget{}, err
	}
	return snapshotTarget(image), nil
}

// openRecoveryImageLocked compares the exact bytes from the verified
// descriptor. The retained images come from the original synchronous write;
// the mutex and the fixed lock exclude late publication by any store owner.
func (s *Store) openRecoveryImageLocked() (*os.File, snapshotImage, error) {
	if err := checkStoreDirectory(s.path); err != nil {
		s.blockLocked(err, recoveryImageFault(err), "inspect recovery directory")
		return nil, snapshotImage{}, err
	}
	lockInfo, err := s.lock.Stat()
	if err != nil {
		err = fileFailure("inspect held state.lock", err)
		s.blockLocked(err, faultDevice, "inspect recovery lock")
		return nil, snapshotImage{}, err
	}
	pathInfo, err := regularFileMetadata(filepath.Join(s.path, lockName), "inspect state.lock before recovery")
	if err == nil && (!os.SameFile(lockInfo, pathInfo) || pathInfo.Mode()&permissionBits != storeFileMode) {
		err = failure(kindInvalidFile, "match held state.lock and permissions to its path", nil)
	}
	if err != nil {
		s.blockLocked(err, recoveryImageFault(err), "inspect recovery lock")
		return nil, snapshotImage{}, err
	}
	file, image, err := openSnapshotImage(filepath.Join(s.path, snapshotName), lockInfo, s.ops)
	if err != nil {
		s.blockLocked(err, recoveryImageFault(err), "read recovery image")
		return nil, snapshotImage{}, err
	}
	matched := bytes.Equal(image.wire, s.wire)
	if s.pending != nil {
		matched = bytes.Equal(image.wire, s.pending.base.wire) || bytes.Equal(image.wire, s.pending.candidate.wire)
	}
	if !matched {
		err = failure(kindInvalidSnapshot, "match exact recovery image to known publication", nil)
	} else if durable := s.fault.durableRecovery; s.phase == phaseBlocked && durable != nil && snapshotTarget(image) != *durable {
		err = failure(kindInvalidSnapshot, "match recovery image to established durability", nil)
	}
	if err != nil {
		err = addCleanupError(err, closeFile(file, "close unexplained recovery image", s.ops))
		s.blockLocked(err, faultIntegrity, "compare recovery image")
		return nil, snapshotImage{}, err
	}
	return file, image, nil
}

func recoveryImageFault(err error) faultClass {
	var detail *storeError
	if errors.As(err, &detail) {
		switch detail.kind {
		case kindInvalidFile, kindInvalidFormat, kindChecksumMismatch, kindUnsupportedSchema, kindInvalidSnapshot:
			return faultIntegrity
		}
	}
	return faultDevice
}

// recoverLocked accepts only a target checked by the authenticated management
// session. deviceConfirmed is set only after an explicit device and exact
// image confirmation, including when the fault was reported on startup.
func (s *Store) recoverLocked(expected SnapshotTarget, deviceConfirmed bool) (CommitResolution, error) {
	unavailable := CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionAuthorityUnavailable}
	if err := s.checkOwnershipLocked(); err != nil {
		return unavailable, err
	}
	if s.phase != phaseBlocked {
		return unavailable, failure(kindInvalidCommand, "recover a store without a pending fault", nil)
	}
	if s.fault.class == faultIntegrity {
		return unavailable, failure(kindStoreBlocked, "recover snapshot integrity failure", s.blocked)
	}
	if s.fault.class == faultDevice && !deviceConfirmed {
		return unavailable, failure(kindStoreBlocked, "confirm device and recovery image before republication", s.blocked)
	}
	file, image, err := s.openRecoveryImageLocked()
	if err != nil {
		return unavailable, err
	}
	if snapshotTarget(image) != expected {
		err = failure(kindInvalidCommand, "match the confirmed recovery target", nil)
		cleanup := closeFile(file, "close changed recovery target", s.ops)
		if cleanup != nil {
			s.blockLocked(cleanup, faultDevice, "close changed recovery target")
		}
		return unavailable, addCleanupError(err, cleanup)
	}
	result, err := s.recoveryResolutionLocked(image)
	if err != nil {
		err = addCleanupError(err, closeFile(file, "close invalid recovery target", s.ops))
		s.blockLocked(err, faultIntegrity, "resolve pending recovery token")
		return unavailable, err
	}
	state, step, err := s.restoreDurabilityLocked(file, image, deviceConfirmed)
	if err != nil {
		s.blockLocked(err, classifyPublicationFault(step, err), step.String())
		if state == published {
			// A successful directory Sync fixes the disposition even if the
			// handle cannot be reactivated because cleanup failed.
			s.fault.durableRecovery = &expected
			return result, err
		}
		return unavailable, err
	}
	s.finishRecoveryLocked(image)
	return result, nil
}

func (s *Store) restoreDurabilityLocked(file *os.File, image snapshotImage, republish bool) (publication, publicationPhase, error) {
	if republish {
		if err := closeFile(file, "close verified recovery image before republication", s.ops); err != nil {
			return unpublished, publicationRecoveryFileClose, err
		}
		return publishSnapshot(s.path, image.wire, s.ops)
	}
	if synced, err := syncSnapshotFile(file, "sync verified recovery image", s.ops); err != nil {
		if !synced {
			return uncertainPublication, publicationRecoveryFileSync, err
		}
		return uncertainPublication, publicationRecoveryFileClose, err
	}
	synced, err := syncDirectory(s.path, "sync directory after recovery", s.ops)
	if !synced {
		return uncertainPublication, publicationDirectorySync, err
	}
	return published, publicationDirectoryClose, err
}

func (s *Store) recoveryResolutionLocked(image snapshotImage) (CommitResolution, error) {
	pending := s.pending
	if pending == nil {
		return CommitResolution{}, nil
	}
	token := pending.token
	base := pending.base.snapshot
	if base == nil || token.storeID != base.storeID || token.baseRevision != base.revision {
		return CommitResolution{}, failure(kindInvalidSnapshot, "match pending recovery token to its base", nil)
	}
	if bytes.Equal(image.wire, pending.base.wire) {
		return CommitResolution{Outcome: ResolutionNotApplied, Reason: ResolutionVerifiedBase}, nil
	}
	receipts := image.snapshot.recentCommits
	if len(receipts) != 0 {
		last := receipts[len(receipts)-1]
		if last.storeID == token.storeID && last.baseRevision == token.baseRevision &&
			last.commitID == token.commitID && last.fingerprintVersion == token.fingerprintVersion &&
			last.fingerprint == token.fingerprint {
			return CommitResolution{Outcome: ResolutionConfirmed, Reason: ResolutionMatchedReceipt, Receipt: publicReceipt(last)}, nil
		}
	}
	return CommitResolution{}, failure(kindInvalidSnapshot, "match recovered receipt to pending token", nil)
}
