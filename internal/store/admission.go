package store

import (
	"bytes"
	"slices"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const (
	admissionComparisonV1               = 1
	kindAdmissionConflict     errorKind = "admission_conflict"
	kindComparisonUnavailable errorKind = "comparison_unavailable"
)

// AdmitInput binds the normalized admission request to its prepared initial job.
type AdmitInput struct {
	Key                      string
	RequestComparisonVersion uint32
	NormalizedRequest        []byte
	ComparisonContext        *[]byte
	InitialJob               domain.InitialJobInput
}

func (input AdmitInput) private() admitCommand {
	return admitCommand{
		key: input.Key, requestComparisonVersion: input.RequestComparisonVersion,
		normalizedRequest: input.NormalizedRequest, comparisonContext: input.ComparisonContext,
		initialJob: input.InitialJob,
	}
}

// AdmissionLookup describes the normalized request for an existing key.
type AdmissionLookup struct {
	Key                      string
	RequestComparisonVersion uint32
	NormalizedRequest        []byte
	ComparisonContext        *[]byte
}

// Admit commits a prepared new job or returns an existing matching admission.
func (s *Store) Admit(token CommitToken, input AdmitInput) (CommandResult, error) {
	private := token.private()
	return publicCommandResult(s.admit(private.storeID, &private, input.private()))
}

// LookupAdmission returns the current matching job for an existing key.
// It never creates an admission or changes the stored job.
func (s *Store) LookupAdmission(storeID string, input AdmissionLookup) (CommandResult, error) {
	return publicCommandResult(s.admit(storeID, nil, admitCommand{
		key: input.Key, requestComparisonVersion: input.RequestComparisonVersion,
		normalizedRequest: input.NormalizedRequest, comparisonContext: input.ComparisonContext,
	}))
}

// admit applies a prepared admission or looks up an existing admission when
// token is nil. The caller must keep the token and input stable during copying.
func (s *Store) admit(storeID string, token *commitToken, input admitCommand) (commandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkAccess(); err != nil {
		return commandResult{}, err
	}
	if storeID != s.snapshot.storeID {
		return commandResult{}, failure(kindStoreMismatch, "check admission store identity", nil)
	}
	input = input.freeze()
	var (
		submitted  commitToken
		receipt    commitReceipt
		hasReceipt bool
	)
	if token != nil {
		submitted = *token
		var err error
		receipt, hasReceipt, err = s.checkToken(submitted, input)
		if err != nil {
			return commandResult{}, err
		}
	}
	index := slices.IndexFunc(s.snapshot.admissions, func(record admissionRecord) bool {
		return record.key == input.key
	})
	if hasReceipt && (index < 0 || s.snapshot.admissions[index].jobID != receipt.jobID) {
		return s.failSnapshotIntegrity("match admission receipt to key mapping")
	}
	if hasReceipt && receipt.jobID != input.initialJob.JobID {
		return s.failSnapshotIntegrity("match admission receipt to initial job")
	}
	if !validAdmissionKey(input.key) {
		return commandResult{}, failure(kindInvalidCommand, "check admission key format", nil)
	}
	if index >= 0 {
		admission := s.snapshot.admissions[index]
		recordIndex := s.snapshot.recordIndex(admission.jobID)
		if recordIndex < 0 {
			return s.failSnapshotIntegrity("resolve job in admission mapping")
		}
		if err := compareAdmissionRequest(admission, input); err != nil {
			return commandResult{}, err
		}
		record := s.snapshot.records[recordIndex]
		return commandResult{outcome: commandExistingAdmission, receipt: receipt, record: detachedRecord(record)}, nil
	}

	if token == nil {
		return commandResult{}, failure(kindNotFound, "find existing admission by key", nil)
	}
	if err := s.checkBase(submitted); err != nil {
		return commandResult{}, err
	}
	if input.requestComparisonVersion != admissionComparisonV1 {
		return commandResult{}, failure(kindComparisonUnavailable, "check new admission comparison version", nil)
	}
	record, err := domain.NewInitialJobRecord(input.initialJob)
	if err != nil {
		return commandResult{}, failure(kindInvalidCommand, "prepare initial job record", err)
	}
	candidate := s.snapshot.clone()
	candidate.records = append(candidate.records, record)
	candidate.admissions = append(candidate.admissions, admissionRecord{
		key:                      input.key,
		jobID:                    input.initialJob.JobID,
		requestComparisonVersion: input.requestComparisonVersion,
		normalizedRequest:        input.normalizedRequest,
		comparisonContext:        input.comparisonContext,
	})
	result, err := s.commit(submitted, input.initialJob.JobID, candidate)
	if result.outcome == commandCommitted {
		result.record = detachedRecord(record)
	}
	return result, err
}

func compareAdmissionRequest(stored admissionRecord, submitted admitCommand) error {
	if stored.requestComparisonVersion != admissionComparisonV1 ||
		submitted.requestComparisonVersion != stored.requestComparisonVersion {
		return failure(kindComparisonUnavailable, "compare admission request versions", nil)
	}
	oldContext, newContext := stored.comparisonContext, submitted.comparisonContext
	if (oldContext == nil) != (newContext == nil) || (oldContext != nil && !bytes.Equal(*oldContext, *newContext)) {
		return failure(kindComparisonUnavailable, "compare admission request contexts", nil)
	}
	if !bytes.Equal(stored.normalizedRequest, submitted.normalizedRequest) {
		return failure(kindAdmissionConflict, "compare normalized admission request", nil)
	}
	return nil
}
