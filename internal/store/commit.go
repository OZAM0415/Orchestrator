package store

import (
	"errors"
	"math"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

type commitToken struct {
	storeID            string
	baseRevision       uint64
	commitID           string
	fingerprintVersion uint32
	fingerprint        string
}

type commandOutcome uint8

const (
	commandRejected commandOutcome = iota
	commandUnchanged
	commandCommitted
	commandReplayed
	commandExistingAdmission
	commandNotApplied
	commandUncertain
)

// A commandCommitted result retains its receipt even if cleanup returns an
// error. A replay is a historical receipt. An admission may carry a detached
// record, which describes the state seen at the command's serialization point.
type commandResult struct {
	outcome commandOutcome
	receipt commitReceipt
	record  domain.JobRecord
}

// A pending write retains its exact images only while this process holds the
// handle. Recovery and readiness must be established through a separate boundary.
type pendingWrite struct {
	base      snapshotImage
	candidate snapshotImage
	token     commitToken
	phase     publicationPhase
}

// Package-private commands exercise the durable path on a verified handle.
// Future public commands and authoritative reads must also require READY.
func (s *Store) checkAccess() error {
	if s.lock == nil || s.snapshot == nil {
		return failure(kindStoreClosed, "access store handle", nil)
	}
	if s.blocked != nil {
		return failure(kindStoreBlocked, "access blocked store", s.blocked)
	}
	return nil
}

// failSnapshotIntegrity blocks further commands without replacing the image.
// The caller holds the store mutex.
func (s *Store) failSnapshotIntegrity(operation string) (commandResult, error) {
	err := failure(kindInvalidSnapshot, operation, nil)
	s.blocked = err
	return commandResult{}, err
}

// checkToken runs with the mutex held and before testing the current revision.
func (s *Store) checkToken(token commitToken, command fingerprintCommand) (commitReceipt, bool, error) {
	if token.storeID != s.snapshot.storeID {
		return commitReceipt{}, false, failure(kindStoreMismatch, "check token store ID", nil)
	}
	if token.commitID == "" || token.fingerprintVersion != commandFingerprintVersion || !lowerHex(token.fingerprint, 64) {
		return commitReceipt{}, false, failure(kindInvalidCommand, "validate commit token", nil)
	}
	fingerprint, err := commandFingerprint(token, command)
	if err != nil {
		return commitReceipt{}, false, failure(kindInvalidCommand, "compute command fingerprint", err)
	}
	if token.fingerprint != fingerprint {
		return commitReceipt{}, false, failure(kindTokenConflict, "match token to command fingerprint", nil)
	}
	for _, receipt := range s.snapshot.recentCommits {
		if receipt.storeID != token.storeID || receipt.baseRevision != token.baseRevision || receipt.commitID != token.commitID {
			continue
		}
		if receipt.fingerprintVersion != token.fingerprintVersion || receipt.fingerprint != token.fingerprint {
			return commitReceipt{}, false, failure(kindTokenConflict, "match retained receipt to token fingerprint", nil)
		}
		return receipt, true, nil
	}
	return commitReceipt{}, false, nil
}

func (s *Store) checkBase(token commitToken) error {
	if token.baseRevision != s.snapshot.revision {
		return failure(kindBaseConflict, "match token base to current revision", nil)
	}
	return nil
}

// commit takes an independent candidate derived from the current snapshot.
// The caller holds the mutex from token checks and the domain command through
// this call, so both the publisher and the old in-memory state stay exclusive.
func (s *Store) commit(token commitToken, jobID domain.JobID, candidate snapshot) (commandResult, error) {
	if s.snapshot.revision == math.MaxUint64 {
		return commandResult{}, failure(kindRevisionExhausted, "advance store revision", nil)
	}
	candidate.revision = s.snapshot.revision + 1
	receipt := commitReceipt{
		storeID: token.storeID, baseRevision: token.baseRevision, resultRevision: candidate.revision,
		commitID: token.commitID, fingerprintVersion: token.fingerprintVersion, fingerprint: token.fingerprint, jobID: jobID,
	}
	if len(candidate.recentCommits) == recentCommitLimit {
		copy(candidate.recentCommits, candidate.recentCommits[1:])
		candidate.recentCommits[len(candidate.recentCommits)-1] = receipt
	} else {
		candidate.recentCommits = append(candidate.recentCommits, receipt)
	}

	candidate.sortForPublication()
	image, err := encodeSnapshotImage(candidate)
	if err != nil {
		return commandResult{}, err
	}
	base := s.snapshotImage
	publication, phase, err := publishSnapshot(s.path, image.wire, s.ops)
	switch publication {
	case unpublished:
		if !retryableBeforeRename(phase, err) {
			s.blocked = err
		}
		return commandResult{outcome: commandNotApplied}, err
	case uncertainPublication:
		s.pending = &pendingWrite{base: base, candidate: image, token: token, phase: phase}
		s.blocked = err
		return commandResult{outcome: commandUncertain}, err
	default: // The directory Sync succeeded, even if its Close did not.
		s.snapshotImage = image
		if err != nil {
			s.blocked = err
		}
		return commandResult{outcome: commandCommitted, receipt: receipt}, err
	}
}

func retryableBeforeRename(phase publicationPhase, err error) bool {
	if phase != publicationTempCreate && phase != publicationTempWrite {
		return false
	}
	// Unwrap only a single chain. A joined error may include an additional
	// writeback or cleanup failure even if errors.Is reports ENOSPC.
	for err != nil {
		if isOutOfSpace(err) {
			return true
		}
		err = errors.Unwrap(err)
	}
	return false
}
