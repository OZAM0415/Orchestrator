package store

import "github.com/OZAM0415/Orchestrator/internal/domain"

type jobChangeCommand interface {
	fingerprintCommand
	targetJob() domain.JobID
	apply(domain.JobRecord) (domain.JobRecord, bool, error)
}

func (s *Store) attemptIntent(token commitToken, input attemptIntentCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) attemptReselection(token commitToken, input attemptReselectionCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) attemptDispatchAuthorization(token commitToken, input attemptDispatchAuthorizationCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) attemptObservation(token commitToken, input attemptObservationCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) cancelRequest(token commitToken, input cancelRequestCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) cancelCompletion(token commitToken, input cancelCompletionCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

func (s *Store) retry(token commitToken, input retryCommand) (commandResult, error) {
	return s.change(token, input.freeze())
}

// change uses the same detached command for fingerprint validation and the
// domain decision. Callers must not mutate the inputs while they are copied.
func (s *Store) change(token commitToken, input jobChangeCommand) (commandResult, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if err := s.checkAccess(); err != nil {
		return commandResult{}, err
	}
	receipt, found, err := s.checkToken(token, input)
	if err != nil {
		return commandResult{}, err
	}
	jobID := input.targetJob()
	if found {
		if receipt.jobID != jobID || s.snapshot.recordIndex(jobID) < 0 {
			return s.failSnapshotIntegrity("match change receipt to target job")
		}
		return commandResult{outcome: commandReplayed, receipt: receipt}, nil
	}
	if err := s.checkBase(token); err != nil {
		return commandResult{}, err
	}

	index := s.snapshot.recordIndex(jobID)
	if index < 0 {
		return commandResult{}, failure(kindNotFound, "find job for change", nil)
	}
	record, changed, err := input.apply(s.snapshot.records[index])
	if err != nil {
		return commandResult{}, failure(kindInvalidCommand, "apply job command", err)
	}
	if !changed {
		return commandResult{outcome: commandUnchanged}, nil
	}

	candidate := s.snapshot.clone()
	candidate.records[index] = record
	return s.commit(token, jobID, candidate)
}

func (input attemptIntentCommand) targetJob() domain.JobID { return input.ref.JobID }

func (input attemptIntentCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	next, err := record.WithAttemptIntent(input.ref, input.target, input.at, input.eventIDs...)
	return next, err == nil, err
}

func (input attemptReselectionCommand) targetJob() domain.JobID { return input.ref.JobID }

func (input attemptReselectionCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	next, err := record.WithAttemptReselection(input.ref, input.newTarget, input.proof, input.at, input.eventIDs...)
	return next, err == nil, err
}

func (input attemptDispatchAuthorizationCommand) targetJob() domain.JobID { return input.ref.JobID }

func (input attemptDispatchAuthorizationCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	return record.WithAttemptDispatchAuthorization(input.ref, input.at, input.eventIDs...)
}

func (input attemptObservationCommand) targetJob() domain.JobID {
	return input.observation.Target.JobID
}

func (input attemptObservationCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	next, effect, err := record.WithAttemptObservation(input.observation, input.retry, input.at, input.eventIDs...)
	return next, effect != domain.ObservationUnchanged, err
}

func (input cancelRequestCommand) targetJob() domain.JobID { return input.jobID }

func (input cancelRequestCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	return record.WithCancelRequest(input.at, input.eventIDs...)
}

func (input cancelCompletionCommand) targetJob() domain.JobID { return input.jobID }

func (input cancelCompletionCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	return record.WithCancelCompletion(input.at, input.eventIDs...)
}

func (input retryCommand) targetJob() domain.JobID { return input.jobID }

func (input retryCommand) apply(record domain.JobRecord) (domain.JobRecord, bool, error) {
	next, err := record.WithRetry(input.expectedAttemptID, input.expectedGeneration, input.newAttemptID, input.retry, input.at, input.eventIDs...)
	return next, err == nil, err
}
