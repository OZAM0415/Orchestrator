package store

import (
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

// CommandOutcome distinguishes a new durable write from replays and no-ops.
type CommandOutcome uint8

const (
	CommandRejected          CommandOutcome = CommandOutcome(commandRejected)
	CommandUnchanged         CommandOutcome = CommandOutcome(commandUnchanged)
	CommandCommitted         CommandOutcome = CommandOutcome(commandCommitted)
	CommandReplayed          CommandOutcome = CommandOutcome(commandReplayed)
	CommandExistingAdmission CommandOutcome = CommandOutcome(commandExistingAdmission)
	CommandNotApplied        CommandOutcome = CommandOutcome(commandNotApplied)
	CommandUncertain         CommandOutcome = CommandOutcome(commandUncertain)
)

// CommandResult preserves the receipt of a confirmed commit even if cleanup
// returns an error. Record, when present, is a detached admission result.
type CommandResult struct {
	Outcome CommandOutcome
	Receipt *CommitReceipt
	Record  *domain.JobRecord
}

func publicCommandResult(result commandResult, err error) (CommandResult, error) {
	public := CommandResult{Outcome: CommandOutcome(result.outcome)}
	if result.receipt != (commitReceipt{}) {
		public.Receipt = publicReceipt(result.receipt)
	}
	if result.record.Job().ID.IsValid() {
		public.Record = &result.record
	}
	return public, err
}

// AttemptIntentInput describes the first binding of an attempt.
type AttemptIntentInput struct {
	Ref      domain.AttemptRef
	Target   domain.AgentInstanceID
	At       time.Time
	EventIDs []domain.EventID
}

func (c AttemptIntentInput) private() attemptIntentCommand {
	return attemptIntentCommand{ref: c.Ref, target: c.Target, at: c.At, eventIDs: c.EventIDs}
}

// AttemptReselectionInput describes a supported binding change.
type AttemptReselectionInput struct {
	Ref       domain.AttemptBindingRef
	NewTarget domain.AgentInstanceID
	Proof     domain.AttemptReselectionProof
	At        time.Time
	EventIDs  []domain.EventID
}

func (c AttemptReselectionInput) private() attemptReselectionCommand {
	return attemptReselectionCommand{ref: c.Ref, newTarget: c.NewTarget, proof: c.Proof, at: c.At, eventIDs: c.EventIDs}
}

// AttemptDispatchAuthorizationInput describes one binding's dispatch record.
type AttemptDispatchAuthorizationInput struct {
	Ref      domain.AttemptBindingRef
	At       time.Time
	EventIDs []domain.EventID
}

func (c AttemptDispatchAuthorizationInput) private() attemptDispatchAuthorizationCommand {
	return attemptDispatchAuthorizationCommand{ref: c.Ref, at: c.At, eventIDs: c.EventIDs}
}

// AttemptObservationInput describes an observation and its retry assessment.
type AttemptObservationInput struct {
	Observation domain.AttemptObservation
	Retry       domain.RetryAssessment
	At          time.Time
	EventIDs    []domain.EventID
}

func (c AttemptObservationInput) private() attemptObservationCommand {
	return attemptObservationCommand{observation: c.Observation, retry: c.Retry, at: c.At, eventIDs: c.EventIDs}
}

// CancelRequestInput describes a request to cancel a job.
type CancelRequestInput struct {
	JobID    domain.JobID
	At       time.Time
	EventIDs []domain.EventID
}

func (c CancelRequestInput) private() cancelRequestCommand {
	return cancelRequestCommand{jobID: c.JobID, at: c.At, eventIDs: c.EventIDs}
}

// CancelCompletionInput describes finalizing a job's cancellation.
type CancelCompletionInput struct {
	JobID    domain.JobID
	At       time.Time
	EventIDs []domain.EventID
}

func (c CancelCompletionInput) private() cancelCompletionCommand {
	return cancelCompletionCommand{jobID: c.JobID, at: c.At, eventIDs: c.EventIDs}
}

// RetryInput describes a scheduled business retry of the current attempt.
type RetryInput struct {
	JobID              domain.JobID
	ExpectedAttemptID  domain.AttemptID
	ExpectedGeneration domain.Generation
	NewAttemptID       domain.AttemptID
	Retry              domain.RetryAssessment
	At                 time.Time
	EventIDs           []domain.EventID
}

func (c RetryInput) private() retryCommand {
	return retryCommand{
		jobID: c.JobID, expectedAttemptID: c.ExpectedAttemptID, expectedGeneration: c.ExpectedGeneration,
		newAttemptID: c.NewAttemptID, retry: c.Retry, at: c.At, eventIDs: c.EventIDs,
	}
}

// AttemptIntent commits the first binding under the current job's guards.
func (s *Store) AttemptIntent(token CommitToken, input AttemptIntentInput) (CommandResult, error) {
	return publicCommandResult(s.attemptIntent(token.private(), input.private()))
}

// AttemptReselection commits the verified change of target binding.
func (s *Store) AttemptReselection(token CommitToken, input AttemptReselectionInput) (CommandResult, error) {
	return publicCommandResult(s.attemptReselection(token.private(), input.private()))
}

// AttemptDispatchAuthorization records dispatch authorization for a current
// binding. A historical receipt does not authorize dispatch.
func (s *Store) AttemptDispatchAuthorization(token CommitToken, input AttemptDispatchAuthorizationInput) (CommandResult, error) {
	return publicCommandResult(s.attemptDispatchAuthorization(token.private(), input.private()))
}

// AttemptObservation applies a guarded observation to the current job.
func (s *Store) AttemptObservation(token CommitToken, input AttemptObservationInput) (CommandResult, error) {
	return publicCommandResult(s.attemptObservation(token.private(), input.private()))
}

// CancelRequest applies the current job's cancellation guard.
func (s *Store) CancelRequest(token CommitToken, input CancelRequestInput) (CommandResult, error) {
	return publicCommandResult(s.cancelRequest(token.private(), input.private()))
}

// CancelCompletion commits a verified cancellation completion.
func (s *Store) CancelCompletion(token CommitToken, input CancelCompletionInput) (CommandResult, error) {
	return publicCommandResult(s.cancelCompletion(token.private(), input.private()))
}

// Retry commits a business retry if it remains eligible at the current base.
func (s *Store) Retry(token CommitToken, input RetryInput) (CommandResult, error) {
	return publicCommandResult(s.retry(token.private(), input.private()))
}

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
