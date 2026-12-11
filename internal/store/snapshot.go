package store

import (
	"bytes"
	"fmt"
	"slices"
	"strings"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const recentCommitLimit = 256

type snapshot struct {
	storeID       string
	revision      uint64
	records       []domain.JobRecord
	admissions    []admissionRecord
	recentCommits []commitReceipt
}

type admissionRecord struct {
	key                      string
	jobID                    domain.JobID
	requestComparisonVersion uint32
	normalizedRequest        []byte
	comparisonContext        *[]byte
}

type commitReceipt struct {
	storeID            string
	baseRevision       uint64
	resultRevision     uint64
	commitID           string
	fingerprintVersion uint32
	fingerprint        string
	jobID              domain.JobID
}

func newSnapshot(storeID string) snapshot {
	return snapshot{
		storeID:       storeID,
		records:       []domain.JobRecord{},
		admissions:    []admissionRecord{},
		recentCommits: []commitReceipt{},
	}
}

func (s snapshot) recordIndex(id domain.JobID) int {
	return slices.IndexFunc(s.records, func(record domain.JobRecord) bool {
		return record.Job().ID == id
	})
}

func (s snapshot) clone() snapshot {
	// A JobRecord is immutable through its public API. The array of records,
	// and the admission bytes owned here, must still be independent.
	s.records = slices.Clone(s.records)
	s.recentCommits = slices.Clone(s.recentCommits)
	s.admissions = slices.Clone(s.admissions)
	for i := range s.admissions {
		admission := &s.admissions[i]
		admission.normalizedRequest = bytes.Clone(admission.normalizedRequest)
		if admission.comparisonContext != nil {
			context := bytes.Clone(*admission.comparisonContext)
			admission.comparisonContext = &context
		}
	}
	return s
}

func (s snapshot) sortForPublication() {
	slices.SortFunc(s.records, func(a, b domain.JobRecord) int {
		return strings.Compare(string(a.Job().ID), string(b.Job().ID))
	})
	slices.SortFunc(s.admissions, func(a, b admissionRecord) int {
		return strings.Compare(a.key, b.key)
	})
}

func (s snapshot) validate() error {
	if !lowerHex(s.storeID, 32) || s.storeID == "00000000000000000000000000000000" {
		return fmt.Errorf("StoreID: must be a nonzero 128-bit lowercase hexadecimal value")
	}
	if s.records == nil || s.admissions == nil || s.recentCommits == nil {
		return fmt.Errorf("Records, Admissions, and RecentCommits must be arrays")
	}

	jobs := make(map[domain.JobID]struct{}, len(s.records))
	attempts := make(map[domain.AttemptID]struct{})
	events := make(map[domain.EventID]struct{})
	for i, record := range s.records {
		if err := record.Validate(); err != nil {
			return fmt.Errorf("Records[%d]: %w", i, err)
		}
		jobID := record.Job().ID
		if _, duplicate := jobs[jobID]; duplicate {
			return fmt.Errorf("Records[%d].Job.ID: duplicate job ID", i)
		}
		jobs[jobID] = struct{}{}
		for j, attempt := range record.Attempts() {
			if _, duplicate := attempts[attempt.ID]; duplicate {
				return fmt.Errorf("Records[%d].Attempts[%d].ID: duplicate attempt ID", i, j)
			}
			attempts[attempt.ID] = struct{}{}
		}
		for j, event := range record.Events() {
			if _, duplicate := events[event.ID]; duplicate {
				return fmt.Errorf("Records[%d].Events[%d].ID: duplicate event ID", i, j)
			}
			events[event.ID] = struct{}{}
		}
	}
	if err := validateAdmissions(s.admissions, jobs); err != nil {
		return err
	}
	return s.validateReceipts(jobs)
}

func validateAdmissions(admissions []admissionRecord, jobs map[domain.JobID]struct{}) error {
	usedKeys := make(map[string]struct{}, len(admissions))
	mappedJobs := make(map[domain.JobID]struct{}, len(admissions))
	for i, admission := range admissions {
		if !validAdmissionKey(admission.key) {
			return fmt.Errorf("Admissions[%d].Key: must contain a lowercase UUID with the ozam prefix", i)
		}
		if _, duplicate := usedKeys[admission.key]; duplicate {
			return fmt.Errorf("Admissions[%d].Key: duplicate admission key", i)
		}
		usedKeys[admission.key] = struct{}{}
		if _, exists := jobs[admission.jobID]; !exists {
			return fmt.Errorf("Admissions[%d].JobID: referenced job does not exist", i)
		}
		if _, duplicate := mappedJobs[admission.jobID]; duplicate {
			return fmt.Errorf("Admissions[%d].JobID: job already has an admission mapping", i)
		}
		mappedJobs[admission.jobID] = struct{}{}
		if admission.requestComparisonVersion == 0 {
			return fmt.Errorf("Admissions[%d].RequestComparisonVersion: must be positive", i)
		}
	}
	if len(mappedJobs) != len(jobs) {
		return fmt.Errorf("Admissions: every job must have exactly one admission mapping")
	}
	return nil
}

func (s snapshot) validateReceipts(jobs map[domain.JobID]struct{}) error {
	count := min(s.revision, recentCommitLimit)
	if len(s.recentCommits) != int(count) {
		return fmt.Errorf("RecentCommits: receipt count does not match the revision window")
	}
	if count == 0 {
		return nil
	}

	// The store is fixed and each base revision occurs once, so distinct
	// positions in the window also guarantee distinct revision-scoped keys.
	firstRevision := s.revision - count + 1
	for i, receipt := range s.recentCommits {
		if receipt.resultRevision != firstRevision+uint64(i) {
			return fmt.Errorf("RecentCommits[%d].ResultRevision: result revision is not in window order", i)
		}
		if receipt.baseRevision != receipt.resultRevision-1 {
			return fmt.Errorf("RecentCommits[%d].BaseRevision: must precede the result revision", i)
		}
		if receipt.storeID != s.storeID {
			return fmt.Errorf("RecentCommits[%d].StoreID: receipt belongs to another store", i)
		}
		if receipt.commitID == "" {
			return fmt.Errorf("RecentCommits[%d].CommitID: must be nonempty", i)
		}
		if receipt.fingerprintVersion != 1 {
			return fmt.Errorf("RecentCommits[%d].FingerprintVersion: unsupported fingerprint version", i)
		}
		if !lowerHex(receipt.fingerprint, 64) {
			return fmt.Errorf("RecentCommits[%d].Fingerprint: must be a lowercase SHA-256 value", i)
		}
		if _, exists := jobs[receipt.jobID]; !exists {
			return fmt.Errorf("RecentCommits[%d].JobID: referenced job does not exist", i)
		}
	}
	return nil
}

func validAdmissionKey(key string) bool {
	uuid, ok := strings.CutPrefix(key, "ozam:")
	return ok && len(uuid) == 36 && uuid[8] == '-' && uuid[13] == '-' && uuid[18] == '-' && uuid[23] == '-' &&
		lowerHex(uuid[:8], 8) && lowerHex(uuid[9:13], 4) && lowerHex(uuid[14:18], 4) &&
		lowerHex(uuid[19:23], 4) && lowerHex(uuid[24:], 12)
}

func lowerHex(value string, size int) bool {
	if len(value) != size {
		return false
	}
	for _, octet := range []byte(value) {
		if !(octet >= '0' && octet <= '9') && !(octet >= 'a' && octet <= 'f') {
			return false
		}
	}
	return true
}
