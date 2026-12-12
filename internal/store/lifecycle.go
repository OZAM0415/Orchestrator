package store

import (
	"crypto/sha256"
	"fmt"
)

type storePhase uint8

const (
	phaseInactive storePhase = iota
	phaseReady
	phaseBlocked
	phaseClosed
)

func (phase storePhase) String() string {
	switch phase {
	case phaseInactive:
		return "INACTIVE"
	case phaseReady:
		return "READY"
	case phaseBlocked:
		return "BLOCKED"
	default:
		return "CLOSED"
	}
}

type faultClass uint8

const (
	faultRetryable faultClass = iota
	faultDevice
	faultIntegrity
)

type storeFault struct {
	class           faultClass
	stage           string
	latest          error
	device          error
	durableRecovery *SnapshotTarget
}

// SnapshotTarget identifies both the snapshot object and its exact file image.
// WireSHA256 is diagnostic metadata, not part of the persisted format.
type SnapshotTarget struct {
	StoreID    string
	Revision   uint64
	Checksum   string
	WireSHA256 string
}

// StoreDiagnostic contains no records or token data. While blocked, Target
// identifies the last in-memory image, without attesting its current authority.
type StoreDiagnostic struct {
	Phase                string
	Target               *SnapshotTarget
	FailureStage         string
	RequiresDeviceReview bool
	Pending              bool
	DurableRecovery      *SnapshotTarget
}

// Diagnose returns state metadata even when authoritative access is disabled.
func (s *Store) Diagnose() StoreDiagnostic {
	if s == nil {
		return StoreDiagnostic{Phase: phaseClosed.String()}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.lock == nil {
		return StoreDiagnostic{Phase: phaseClosed.String()}
	}
	target := snapshotTarget(s.snapshotImage)
	diagnostic := StoreDiagnostic{
		Phase: s.phase.String(), Target: &target, FailureStage: s.fault.stage,
		RequiresDeviceReview: s.phase == phaseBlocked && s.fault.class == faultDevice,
		Pending:              s.pending != nil,
	}
	if s.fault.durableRecovery != nil {
		durable := *s.fault.durableRecovery
		diagnostic.DurableRecovery = &durable
	}
	return diagnostic
}

func snapshotTarget(image snapshotImage) SnapshotTarget {
	return SnapshotTarget{
		StoreID: image.snapshot.storeID, Revision: image.snapshot.revision, Checksum: image.checksum,
		WireSHA256: fmt.Sprintf("%x", sha256.Sum256(image.wire)),
	}
}

// checkOwnershipLocked and checkAccess require the store mutex. The latter
// gates all authoritative commands and lookup under their own lock.
func (s *Store) checkOwnershipLocked() error {
	if s.lock == nil || s.snapshot == nil || s.phase == phaseClosed {
		return failure(kindStoreClosed, "access store handle", nil)
	}
	return nil
}

func (s *Store) checkAccess() error {
	if err := s.checkOwnershipLocked(); err != nil {
		return err
	}
	if s.phase == phaseBlocked || s.blocked != nil {
		return failure(kindStoreBlocked, "access blocked store", s.blocked)
	}
	if s.phase != phaseReady {
		return failure(kindStoreNotReady, "access inactive store", nil)
	}
	return nil
}

// blockLocked preserves the first fault and the strongest classification.
// A later failure updates diagnostic context without discarding writeback evidence.
func (s *Store) blockLocked(err error, class faultClass, stage string) {
	if s.phase != phaseBlocked {
		s.fault = storeFault{class: class}
		s.blocked = err
	} else if class > s.fault.class {
		s.fault.class = class
		s.blocked = addCleanupError(s.blocked, err)
	}
	if (class == faultDevice || isWritebackError(err)) && (s.fault.device == nil ||
		(!isWritebackError(s.fault.device) && isWritebackError(err))) {
		s.fault.device = err
	}
	s.phase = phaseBlocked
	s.fault.stage, s.fault.latest = stage, err
	s.invalidateApprovalLocked()
}

func (s *Store) finishRecoveryLocked(image snapshotImage) {
	s.snapshotImage = image
	s.pending = nil
	s.blocked = nil
	s.phase = phaseInactive
	s.invalidateApprovalLocked()
}
