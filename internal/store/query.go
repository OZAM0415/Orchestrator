package store

import "github.com/OZAM0415/Orchestrator/internal/domain"

// StoreVersion identifies one confirmed snapshot in a store lineage.
type StoreVersion struct {
	StoreID  string
	Revision uint64
}

// Get returns a detached record and the version of the same confirmed image.
func (s *Store) Get(id domain.JobID) (StoreVersion, domain.JobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkAccess(); err != nil {
		return StoreVersion{}, domain.JobRecord{}, err
	}
	index := s.snapshot.recordIndex(id)
	if index < 0 {
		return StoreVersion{}, domain.JobRecord{}, failure(kindNotFound, "find job", nil)
	}
	return s.snapshot.version(), detachedRecord(s.snapshot.records[index]), nil
}

// List returns detached records in the order of the confirmed snapshot.
func (s *Store) List() (StoreVersion, []domain.JobRecord, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.checkAccess(); err != nil {
		return StoreVersion{}, nil, err
	}
	records := make([]domain.JobRecord, len(s.snapshot.records))
	for i, record := range s.snapshot.records {
		records[i] = detachedRecord(record)
	}
	return s.snapshot.version(), records, nil
}

func (s snapshot) version() StoreVersion {
	return StoreVersion{StoreID: s.storeID, Revision: s.revision}
}

func detachedRecord(record domain.JobRecord) domain.JobRecord {
	return domain.NewJobRecord(record.Job(), record.Attempts(), record.Events())
}
