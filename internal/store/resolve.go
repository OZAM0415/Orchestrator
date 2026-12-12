package store

import (
	"errors"
	"math"
	"unicode/utf8"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

// CommitToken binds a submitted command to a store lineage and base revision.
// Keep the exact input and token for replay or historical resolution.
type CommitToken struct {
	StoreID            string
	BaseRevision       uint64
	CommitID           string
	FingerprintVersion uint32
	Fingerprint        string
}

func (t CommitToken) private() commitToken {
	return commitToken{
		storeID: t.StoreID, baseRevision: t.BaseRevision, commitID: t.CommitID,
		fingerprintVersion: t.FingerprintVersion, fingerprint: t.Fingerprint,
	}
}

// CommitReceipt is evidence of one published commit, independent of any
// current job guard or dispatch eligibility.
type CommitReceipt struct {
	StoreID            string
	BaseRevision       uint64
	ResultRevision     uint64
	CommitID           string
	FingerprintVersion uint32
	Fingerprint        string
	JobID              domain.JobID
}

func publicReceipt(r commitReceipt) *CommitReceipt {
	return &CommitReceipt{
		StoreID: r.storeID, BaseRevision: r.baseRevision, ResultRevision: r.resultRevision, CommitID: r.commitID,
		FingerprintVersion: r.fingerprintVersion, Fingerprint: r.fingerprint, JobID: r.jobID,
	}
}

// ResolutionOutcome describes the evidence for a historical token.
type ResolutionOutcome string

const (
	ResolutionUncertain  ResolutionOutcome = "uncertain"
	ResolutionConfirmed  ResolutionOutcome = "confirmed"
	ResolutionNotApplied ResolutionOutcome = "not_applied"
)

// ResolutionReason distinguishes outcomes that have different next steps.
type ResolutionReason string

const (
	ResolutionAuthorityUnavailable ResolutionReason = "authority_unavailable"
	ResolutionInvalidToken         ResolutionReason = "invalid_token"
	ResolutionStoreMismatch        ResolutionReason = "store_mismatch"
	ResolutionFutureBase           ResolutionReason = "future_base"
	ResolutionReceiptExpired       ResolutionReason = "receipt_expired"
	ResolutionTokenConflict        ResolutionReason = "token_conflict"
	ResolutionVerifiedBase         ResolutionReason = "verified_base"
	ResolutionRevisionExhausted    ResolutionReason = "revision_exhausted"
	ResolutionOtherCommit          ResolutionReason = "other_commit"
	ResolutionMatchedReceipt       ResolutionReason = "matched_receipt"
)

// CommitResolution never contains a JobRecord. A receipt shows only that the
// historical command committed. Successful no-ops leave no receipt.
type CommitResolution struct {
	Outcome ResolutionOutcome
	Reason  ResolutionReason
	Receipt *CommitReceipt
}

// ResolveCommit resolves a token against the confirmed image of a healthy,
// READY store. It never consults a tentative image or reruns the command.
func (s *Store) ResolveCommit(token CommitToken) (CommitResolution, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkAccess(); err != nil {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionAuthorityUnavailable}, err
	}
	result, err := resolveSnapshotCommit(s.snapshot, token)
	var detail *storeError
	if errors.As(err, &detail) && detail.kind == kindInvalidSnapshot {
		s.blockLocked(err, faultIntegrity, "resolve commit receipt")
	}
	return result, err
}

func validCommitTokenKey(storeID, commitID string) bool {
	return lowerHex(storeID, 32) && storeID != "00000000000000000000000000000000" &&
		commitID != "" && utf8.ValidString(commitID)
}

// resolveSnapshotCommit requires a confirmed, exclusively owned image and a
// completed publisher. It inspects only the token and historical evidence.
func resolveSnapshotCommit(current *snapshot, token CommitToken) (CommitResolution, error) {
	if !validCommitTokenKey(token.StoreID, token.CommitID) ||
		token.FingerprintVersion != commandFingerprintVersion || !lowerHex(token.Fingerprint, 64) {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionInvalidToken},
			failure(kindInvalidCommand, "validate resolution token", nil)
	}
	if token.StoreID != current.storeID {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionStoreMismatch},
			failure(kindStoreMismatch, "check resolution store identity", nil)
	}
	count := min(current.revision, recentCommitLimit)
	if len(current.recentCommits) != int(count) {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionAuthorityUnavailable},
			failure(kindInvalidSnapshot, "validate retained receipt window", nil)
	}

	switch {
	case token.BaseRevision > current.revision:
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionFutureBase}, nil
	case token.BaseRevision == math.MaxUint64:
		return CommitResolution{Outcome: ResolutionNotApplied, Reason: ResolutionRevisionExhausted}, nil
	case token.BaseRevision == current.revision:
		return CommitResolution{Outcome: ResolutionNotApplied, Reason: ResolutionVerifiedBase}, nil
	}
	distance := current.revision - token.BaseRevision
	if distance > count {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionReceiptExpired}, nil
	}
	receipt := current.recentCommits[count-distance]
	if receipt.storeID != current.storeID || receipt.baseRevision != token.BaseRevision ||
		receipt.resultRevision != token.BaseRevision+1 || !validCommitTokenKey(receipt.storeID, receipt.commitID) ||
		receipt.fingerprintVersion != commandFingerprintVersion || !lowerHex(receipt.fingerprint, 64) ||
		current.recordIndex(receipt.jobID) < 0 {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionAuthorityUnavailable},
			failure(kindInvalidSnapshot, "validate expected revision receipt", nil)
	}
	if receipt.commitID != token.CommitID {
		return CommitResolution{Outcome: ResolutionNotApplied, Reason: ResolutionOtherCommit}, nil
	}
	if receipt.fingerprint != token.Fingerprint {
		return CommitResolution{Outcome: ResolutionUncertain, Reason: ResolutionTokenConflict},
			failure(kindTokenConflict, "match resolution fingerprint", nil)
	}
	return CommitResolution{
		Outcome: ResolutionConfirmed, Reason: ResolutionMatchedReceipt, Receipt: publicReceipt(receipt),
	}, nil
}
