package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"strings"
)

type ApprovalPurpose string

const (
	ApprovalActivate ApprovalPurpose = "activate"
	ApprovalRecover  ApprovalPurpose = "recover"
)

type ShutdownHistory string

const (
	HistoryReviewed       ShutdownHistory = "reviewed"
	HistoryDeviceFault    ShutdownHistory = "device_fault"
	HistoryIntegrityFault ShutdownHistory = "integrity_fault"
)

// OperationalCheckpoint is the operator's independently recorded lower bound.
// A checksum, if provided, is for exactly MinimumRevision.
type OperationalCheckpoint struct {
	StoreID         string
	MinimumRevision uint64
	Checksum        string
}

// OperatorReview is the authenticated local operator's account of independent
// evidence. The store checks its scope and consistency with the verified image.
type OperatorReview struct {
	Record        string
	History       ShutdownHistory
	Checkpoint    *OperationalCheckpoint
	VerifiedImage *SnapshotTarget
}

type ApprovalChallenge struct {
	Purpose ApprovalPurpose
	Nonce   string
	Target  SnapshotTarget
}

type ApprovalSubmission struct {
	Challenge ApprovalChallenge
	Review    OperatorReview
}

// The transport creates sessions only after verifying OS peer credentials.
// Identity is this connection's object, never a peer-supplied identifier.
type adminSession struct {
	store         *Store
	ctx           context.Context
	peerConnected func() bool
}

func (session *adminSession) connected() bool {
	// The transport's probe does not consume input or wait for socket I/O.
	return session.ctx != nil && (session.peerConnected == nil || session.peerConnected()) && session.ctx.Err() == nil
}

type approvalEpoch struct {
	store *Store
}

type issuedApproval struct {
	request ApprovalChallenge
	session *adminSession
	epoch   *approvalEpoch
}

func (s *Store) invalidateApprovalLocked() {
	s.challenge = nil
	s.epoch = &approvalEpoch{store: s}
}

func (s *Store) openAdminSession(ctx context.Context, peerConnected func() bool) (*adminSession, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkOwnershipLocked(); err != nil {
		return nil, err
	}
	session := &adminSession{store: s, ctx: ctx, peerConnected: peerConnected}
	if !session.connected() {
		return nil, failure(kindApprovalInvalid, "open live management connection", nil)
	}
	s.challenge = nil
	s.session = session
	return s.session, nil
}

func (s *Store) closeAdminSession(session *adminSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if session != nil && s.session == session {
		s.session = nil
		s.challenge = nil
	}
}

func (s *Store) checkSessionLocked(session *adminSession) error {
	if err := s.checkOwnershipLocked(); err != nil {
		return err
	}
	if session == nil || s.session != session || session.store != s || !session.connected() {
		return failure(kindApprovalInvalid, "match authenticated management connection", nil)
	}
	return nil
}

func (s *Store) beginApproval(session *adminSession, purpose ApprovalPurpose) (ApprovalChallenge, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSessionLocked(session); err != nil {
		return ApprovalChallenge{}, err
	}
	var target SnapshotTarget
	switch purpose {
	case ApprovalActivate:
		if s.phase == phaseBlocked {
			return ApprovalChallenge{}, failure(kindStoreBlocked, "prepare activation", s.blocked)
		}
		if s.phase != phaseInactive {
			return ApprovalChallenge{}, failure(kindApprovalInvalid, "prepare activation of inactive store", nil)
		}
		target = snapshotTarget(s.snapshotImage)
	case ApprovalRecover:
		if s.phase == phaseBlocked && s.fault.class == faultIntegrity {
			return ApprovalChallenge{}, failure(kindStoreBlocked, "recover store integrity externally", s.blocked)
		}
		if s.phase != phaseBlocked && s.phase != phaseInactive {
			return ApprovalChallenge{}, failure(kindApprovalInvalid, "prepare recovery of inactive or blocked store", nil)
		}
		var err error
		target, err = s.recoveryTargetLocked()
		if err != nil {
			return ApprovalChallenge{}, err
		}
	default:
		return ApprovalChallenge{}, failure(kindApprovalInvalid, "check approval purpose", nil)
	}

	var nonce [32]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return ApprovalChallenge{}, failure(kindIO, "generate approval nonce", err)
	}
	challenge := ApprovalChallenge{Purpose: purpose, Nonce: hex.EncodeToString(nonce[:]), Target: target}
	s.challenge = &issuedApproval{request: challenge, session: session, epoch: s.epoch}
	return challenge, nil
}

func (s *Store) submitApproval(session *adminSession, input ApprovalSubmission) (CommitResolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkSessionLocked(session); err != nil {
		return CommitResolution{}, err
	}
	issued := s.challenge
	if issued == nil || issued.session != session || issued.epoch != s.epoch || issued.request != input.Challenge {
		return CommitResolution{}, failure(kindApprovalInvalid, "match approval challenge", nil)
	}
	review := input.Review
	if strings.TrimSpace(review.Record) == "" {
		return CommitResolution{}, failure(kindApprovalInvalid, "confirm independent operating record", nil)
	}
	switch review.History {
	case HistoryReviewed, HistoryDeviceFault, HistoryIntegrityFault:
	default:
		return CommitResolution{}, failure(kindApprovalInvalid, "confirm shutdown and fault history", nil)
	}

	if review.History == HistoryIntegrityFault {
		err := failure(kindInvalidSnapshot, "confirm previously observed integrity failure", nil)
		s.blockLocked(err, faultIntegrity, "operator_review")
		return CommitResolution{}, err
	}
	if review.History == HistoryDeviceFault && (s.phase != phaseBlocked || s.fault.class < faultDevice) {
		err := failure(kindRecoveryRequired, "confirm previously observed storage device failure", nil)
		s.blockLocked(err, faultDevice, "operator_review")
		// The transition revokes an activation challenge. An already matched
		// recovery request may continue in this same critical section.
	}
	target := issued.request.Target
	if err := s.checkCheckpointLocked(target, review.Checkpoint); err != nil {
		return CommitResolution{}, err
	}
	if issued.request.Purpose == ApprovalRecover {
		return s.submitRecoveryLocked(target, review)
	}
	if s.phase == phaseBlocked {
		return CommitResolution{}, failure(kindRecoveryRequired, "recover before activation", s.blocked)
	}
	if s.phase != phaseInactive {
		return CommitResolution{}, failure(kindApprovalInvalid, "activate inactive store", nil)
	}

	s.challenge = nil
	if err := s.verifyActivationLocked(target); err != nil {
		return CommitResolution{}, err
	}
	if err := s.checkSessionLocked(session); err != nil {
		return CommitResolution{}, err
	}
	s.phase = phaseReady
	return CommitResolution{}, nil
}

func (s *Store) submitRecoveryLocked(target SnapshotTarget, review OperatorReview) (CommitResolution, error) {
	if s.phase != phaseBlocked || s.fault.class == faultIntegrity {
		if s.phase == phaseBlocked {
			return CommitResolution{}, failure(kindStoreBlocked, "recover store integrity externally", s.blocked)
		}
		return CommitResolution{}, failure(kindRecoveryRequired, "confirm prior fault before recovery", nil)
	}
	confirmed := review.History == HistoryDeviceFault && review.VerifiedImage != nil && *review.VerifiedImage == target
	if s.fault.class == faultDevice && !confirmed {
		return CommitResolution{}, failure(kindRecoveryRequired, "confirm independently verified device and exact image", s.blocked)
	}
	s.challenge = nil
	return s.recoverLocked(target, confirmed)
}

func (s *Store) checkCheckpointLocked(target SnapshotTarget, checkpoint *OperationalCheckpoint) error {
	if checkpoint == nil {
		return nil
	}
	if !lowerHex(checkpoint.StoreID, 32) || checkpoint.StoreID == strings.Repeat("0", 32) ||
		(checkpoint.Checksum != "" && !lowerHex(checkpoint.Checksum, 64)) {
		return failure(kindApprovalInvalid, "validate operating checkpoint", nil)
	}
	var operation string
	switch {
	case checkpoint.StoreID != target.StoreID:
		operation = "match store lineage to operating checkpoint"
	case target.Revision < checkpoint.MinimumRevision:
		operation = "detect revision behind operating checkpoint"
	case target.Revision == checkpoint.MinimumRevision && checkpoint.Checksum != "" && checkpoint.Checksum != target.Checksum:
		operation = "match checksum to operating checkpoint"
	default:
		return nil
	}
	err := failure(kindInvalidSnapshot, operation, nil)
	s.blockLocked(err, faultIntegrity, "operator_checkpoint")
	return err
}

func (s *Store) verifyActivationLocked(target SnapshotTarget) error {
	file, image, err := s.openRecoveryImageLocked()
	if err != nil {
		return err
	}
	if target != snapshotTarget(image) {
		err = failure(kindInvalidSnapshot, "match exact activation image", nil)
		err = addCleanupError(err, closeFile(file, "close changed activation image", s.ops))
		s.blockLocked(err, faultIntegrity, "activation_image")
		return err
	}
	if synced, err := syncSnapshotFile(file, "sync state.json before activation", s.ops); err != nil {
		step := publicationRecoveryFileSync
		if synced {
			step = publicationRecoveryFileClose
		}
		s.blockLocked(err, classifyPublicationFault(step, err), step.String())
		return err
	}
	if synced, err := syncDirectory(s.path, "sync store directory before activation", s.ops); err != nil {
		step := publicationDirectorySync
		if synced {
			step = publicationDirectoryClose
		}
		s.blockLocked(err, classifyPublicationFault(step, err), step.String())
		return err
	}
	return nil
}
