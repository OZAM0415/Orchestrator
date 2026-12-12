package store

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const commandFingerprintVersion uint32 = 1

// PrepareCommitToken fingerprints one of the eight package-defined command
// input values. It does not inspect a store or grant authority to mutate it.
// Keep the input stable during the call; submission fingerprints it again.
func PrepareCommitToken(base StoreVersion, commitID string, input any) (CommitToken, error) {
	if !validCommitTokenKey(base.StoreID, commitID) {
		return CommitToken{}, failure(kindInvalidCommand, "validate token key", nil)
	}
	var frozen fingerprintCommand
	switch command := input.(type) {
	case AdmitInput:
		frozen = command.private().freeze()
	case AttemptIntentInput:
		frozen = command.private().freeze()
	case AttemptReselectionInput:
		frozen = command.private().freeze()
	case AttemptDispatchAuthorizationInput:
		frozen = command.private().freeze()
	case AttemptObservationInput:
		frozen = command.private().freeze()
	case CancelRequestInput:
		frozen = command.private().freeze()
	case CancelCompletionInput:
		frozen = command.private().freeze()
	case RetryInput:
		frozen = command.private().freeze()
	default:
		return CommitToken{}, failure(kindInvalidCommand, "identify supported command input value", nil)
	}
	token := CommitToken{
		StoreID: base.StoreID, BaseRevision: base.Revision, CommitID: commitID, FingerprintVersion: commandFingerprintVersion,
	}
	fingerprint, err := commandFingerprint(token.private(), frozen)
	if err != nil {
		return CommitToken{}, failure(kindInvalidCommand, "compute command fingerprint", err)
	}
	token.Fingerprint = fingerprint
	return token, nil
}

type fingerprintCommand interface {
	name() string
	encode(*fingerprintEncoder)
}

// A caller must keep its input stable while freeze copies it. The resulting
// command is used for both the fingerprint and the domain change.
type admitCommand struct {
	key                      string
	requestComparisonVersion uint32
	normalizedRequest        []byte
	comparisonContext        *[]byte
	initialJob               domain.InitialJobInput
}

func (c admitCommand) freeze() admitCommand {
	c.normalizedRequest = slices.Clone(c.normalizedRequest)
	if c.comparisonContext != nil {
		context := slices.Clone(*c.comparisonContext)
		c.comparisonContext = &context
	}
	return c
}

func (admitCommand) name() string { return "admit" }

func (c admitCommand) encode(e *fingerprintEncoder) {
	e.text(c.key)
	e.u32(c.requestComparisonVersion)
	e.bytes(c.normalizedRequest)
	encodeFingerprintOption(e, c.comparisonContext, e.bytes)
	e.initialJob(c.initialJob)
}

type attemptIntentCommand struct {
	ref      domain.AttemptRef
	target   domain.AgentInstanceID
	at       time.Time
	eventIDs []domain.EventID
}

func (c attemptIntentCommand) freeze() attemptIntentCommand {
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (attemptIntentCommand) name() string { return "attempt_intent" }

func (c attemptIntentCommand) encode(e *fingerprintEncoder) {
	e.attemptRef(c.ref)
	e.text(string(c.target))
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

type attemptReselectionCommand struct {
	ref       domain.AttemptBindingRef
	newTarget domain.AgentInstanceID
	proof     domain.AttemptReselectionProof
	at        time.Time
	eventIDs  []domain.EventID
}

func (c attemptReselectionCommand) freeze() attemptReselectionCommand {
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (attemptReselectionCommand) name() string { return "attempt_reselection" }

func (c attemptReselectionCommand) encode(e *fingerprintEncoder) {
	e.bindingRef(c.ref)
	e.text(string(c.newTarget))
	e.bindingRef(c.proof.Target)
	e.fact(c.proof.Fact)
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

type attemptDispatchAuthorizationCommand struct {
	ref      domain.AttemptBindingRef
	at       time.Time
	eventIDs []domain.EventID
}

func (c attemptDispatchAuthorizationCommand) freeze() attemptDispatchAuthorizationCommand {
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (attemptDispatchAuthorizationCommand) name() string { return "attempt_dispatch_authorization" }

func (c attemptDispatchAuthorizationCommand) encode(e *fingerprintEncoder) {
	e.bindingRef(c.ref)
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

type attemptObservationCommand struct {
	observation domain.AttemptObservation
	retry       domain.RetryAssessment
	at          time.Time
	eventIDs    []domain.EventID
}

func (c attemptObservationCommand) freeze() attemptObservationCommand {
	c.observation = cloneCommandObservation(c.observation)
	c.retry.Reason.Details = cloneCommandPointer(c.retry.Reason.Details)
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (attemptObservationCommand) name() string { return "attempt_observation" }

func (c attemptObservationCommand) encode(e *fingerprintEncoder) {
	e.observation(c.observation)
	e.retryAssessment(c.retry)
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

type cancelRequestCommand struct {
	jobID    domain.JobID
	at       time.Time
	eventIDs []domain.EventID
}

func (c cancelRequestCommand) freeze() cancelRequestCommand {
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (cancelRequestCommand) name() string { return "cancel_request" }

func (c cancelRequestCommand) encode(e *fingerprintEncoder) {
	e.text(string(c.jobID))
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

type cancelCompletionCommand struct {
	jobID    domain.JobID
	at       time.Time
	eventIDs []domain.EventID
}

func (c cancelCompletionCommand) freeze() cancelCompletionCommand {
	return cancelCompletionCommand(cancelRequestCommand(c).freeze())
}

func (cancelCompletionCommand) name() string { return "cancel_completion" }

func (c cancelCompletionCommand) encode(e *fingerprintEncoder) {
	cancelRequestCommand(c).encode(e)
}

type retryCommand struct {
	jobID              domain.JobID
	expectedAttemptID  domain.AttemptID
	expectedGeneration domain.Generation
	newAttemptID       domain.AttemptID
	retry              domain.RetryAssessment
	at                 time.Time
	eventIDs           []domain.EventID
}

func (c retryCommand) freeze() retryCommand {
	c.retry.Reason.Details = cloneCommandPointer(c.retry.Reason.Details)
	c.eventIDs = slices.Clone(c.eventIDs)
	return c
}

func (retryCommand) name() string { return "retry" }

func (c retryCommand) encode(e *fingerprintEncoder) {
	e.text(string(c.jobID))
	e.text(string(c.expectedAttemptID))
	e.i64(int64(c.expectedGeneration))
	e.text(string(c.newAttemptID))
	e.retryAssessment(c.retry)
	e.timestamp(c.at)
	e.eventIDs(c.eventIDs)
}

func cloneCommandObservation(value domain.AttemptObservation) domain.AttemptObservation {
	value.Transmission = cloneCommandPointer(value.Transmission)
	if tx := value.Transmission; tx != nil {
		tx.Evidence.SentAt = cloneCommandPointer(tx.Evidence.SentAt)
		tx.ComparedWith = cloneCommandPointer(tx.ComparedWith)
		if tx.ComparedWith != nil {
			tx.ComparedWith.SentAt = cloneCommandPointer(tx.ComparedWith.SentAt)
		}
	}
	value.Admission = cloneCommandPointer(value.Admission)
	if value.Admission != nil {
		value.Admission.AcceptedAt = cloneCommandPointer(value.Admission.AcceptedAt)
	}
	value.RunRef = cloneCommandPointer(value.RunRef)
	if value.RunRef != nil {
		value.RunRef.Replaces = cloneCommandPointer(value.RunRef.Replaces)
	}
	value.Terminal = cloneCommandPointer(value.Terminal)
	if terminal := value.Terminal; terminal != nil {
		terminal.ObservedAt = cloneCommandPointer(terminal.ObservedAt)
		terminal.AgentEndedAt = cloneCommandPointer(terminal.AgentEndedAt)
		terminal.Result = cloneCommandPointer(terminal.Result)
		terminal.Reason = cloneCommandPointer(terminal.Reason)
		if terminal.Reason != nil {
			terminal.Reason.Details = cloneCommandPointer(terminal.Reason.Details)
		}
		terminal.Facts = slices.Clone(terminal.Facts)
		terminal.Equivalence = cloneCommandPointer(terminal.Equivalence)
	}
	value.Recovery = cloneCommandPointer(value.Recovery)
	if value.Recovery != nil {
		value.Recovery.Facts = slices.Clone(value.Recovery.Facts)
		value.Recovery.AgentEndedAt = cloneCommandPointer(value.Recovery.AgentEndedAt)
	}
	return value
}

func cloneCommandPointer[T any](value *T) *T {
	if value == nil {
		return nil
	}
	copy := *value
	return &copy
}

func commandFingerprint(token commitToken, command fingerprintCommand) (string, error) {
	data, err := encodeFingerprintCommand(token, command)
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(data)
	return hex.EncodeToString(digest[:]), nil
}

func encodeFingerprintCommand(token commitToken, command fingerprintCommand) ([]byte, error) {
	encoder := fingerprintEncoder{data: []byte("orchestrator-state-store-command-v1\x00")}
	encoder.text(token.storeID)
	encoder.u64(token.baseRevision)
	encoder.text(token.commitID)
	encoder.text(command.name())
	command.encode(&encoder)
	if encoder.err != nil {
		return nil, encoder.err
	}
	return encoder.data, nil
}

type fingerprintEncoder struct {
	data []byte
	err  error
}

func (e *fingerprintEncoder) u8(value uint8) {
	e.data = append(e.data, value)
}

func (e *fingerprintEncoder) u32(value uint32) {
	e.data = binary.BigEndian.AppendUint32(e.data, value)
}

func (e *fingerprintEncoder) u64(value uint64) {
	e.data = binary.BigEndian.AppendUint64(e.data, value)
}

func (e *fingerprintEncoder) i64(value int64) {
	e.u64(uint64(value))
}

func (e *fingerprintEncoder) flag(value bool) {
	if value {
		e.u8(1)
	} else {
		e.u8(0)
	}
}

func (e *fingerprintEncoder) text(value string) {
	e.u64(uint64(len(value)))
	e.data = append(e.data, value...)
}

func (e *fingerprintEncoder) bytes(value []byte) {
	e.u64(uint64(len(value)))
	e.data = append(e.data, value...)
}

func (e *fingerprintEncoder) payload(value domain.Payload) {
	// Payload is an immutable byte string in the domain model.
	e.text(string(value))
}

func (e *fingerprintEncoder) timestamp(value time.Time) {
	if e.err != nil {
		return
	}
	stamp, err := value.UTC().MarshalText()
	if err != nil {
		e.err = failure(kindInvalidFormat, "encode command fingerprint time", err)
		return
	}
	e.bytes(stamp)
}

func encodeFingerprintOption[T any](e *fingerprintEncoder, value *T, encode func(T)) {
	e.flag(value != nil)
	if value != nil {
		encode(*value)
	}
}

func (e *fingerprintEncoder) eventIDs(ids []domain.EventID) {
	e.flag(ids != nil)
	if ids != nil {
		e.u64(uint64(len(ids)))
		for _, id := range ids {
			e.text(string(id))
		}
	}
}

func (e *fingerprintEncoder) initialJob(value domain.InitialJobInput) {
	e.text(string(value.JobID))
	e.text(string(value.AttemptID))
	e.text(string(value.JobAcceptedEventID))
	e.text(string(value.AttemptCreatedEventID))
	e.text(value.Execution.Module)
	e.text(value.Execution.ModuleVersion)
	e.text(value.Execution.Backend)
	e.payload(value.Execution.Params)
	e.i64(int64(value.Execution.Timeout))
	e.i64(value.RetryPolicy.MaxAttempts)
	e.i64(int64(value.RetryPolicy.Delay))
	e.text(value.RetryPolicy.Version)
	e.timestamp(value.At)
}

func (e *fingerprintEncoder) attemptRef(value domain.AttemptRef) {
	e.text(string(value.JobID))
	e.text(string(value.AttemptID))
	e.i64(int64(value.Generation))
}

func (e *fingerprintEncoder) bindingRef(value domain.AttemptBindingRef) {
	e.attemptRef(value.AttemptRef)
	e.u64(uint64(value.BindingRevision))
	e.text(string(value.AgentInstanceID))
}

func (e *fingerprintEncoder) fact(value domain.TerminationFact) {
	e.text(string(value.Kind))
	e.text(string(value.Source.Kind))
	e.text(value.Source.ID)
	e.timestamp(value.ConfirmedAt)
}

func (e *fingerprintEncoder) facts(values []domain.TerminationFact) {
	e.flag(values != nil)
	if values != nil {
		e.u64(uint64(len(values)))
		for _, value := range values {
			e.fact(value)
		}
	}
}

func (e *fingerprintEncoder) observation(value domain.AttemptObservation) {
	e.bindingRef(value.Target)
	encodeFingerprintOption(e, value.Transmission, e.transmissionObservation)
	encodeFingerprintOption(e, value.Admission, e.admissionEvidence)
	encodeFingerprintOption(e, value.RunRef, e.runRef)
	encodeFingerprintOption(e, value.Terminal, e.terminal)
	encodeFingerprintOption(e, value.Recovery, e.recovery)
}

func (e *fingerprintEncoder) transmissionObservation(value domain.TransmissionObservation) {
	e.transmission(value.Evidence)
	e.u8(uint8(value.Relation))
	encodeFingerprintOption(e, value.ComparedWith, e.transmission)
}

func (e *fingerprintEncoder) transmission(value domain.TransmissionEvidence) {
	e.text(string(value.Kind))
	e.timestamp(value.ObservedAt)
	encodeFingerprintOption(e, value.SentAt, e.timestamp)
}

func (e *fingerprintEncoder) admissionEvidence(value domain.AdmissionEvidence) {
	e.text(string(value.Kind))
	e.timestamp(value.ObservedAt)
	encodeFingerprintOption(e, value.AcceptedAt, e.timestamp)
}

func (e *fingerprintEncoder) runRef(value domain.RunRefObservation) {
	e.text(string(value.Value))
	encodeFingerprintOption(e, value.Replaces, func(ref domain.RunRef) { e.text(string(ref)) })
}

func (e *fingerprintEncoder) terminal(value domain.AttemptTerminalReport) {
	e.text(string(value.Basis))
	encodeFingerprintOption(e, value.ObservedAt, e.timestamp)
	encodeFingerprintOption(e, value.AgentEndedAt, e.timestamp)
	encodeFingerprintOption(e, value.Result, e.payload)
	encodeFingerprintOption(e, value.Reason, e.reason)
	e.facts(value.Facts)
	encodeFingerprintOption(e, value.Equivalence, e.terminalEquivalence)
}

func (e *fingerprintEncoder) terminalEquivalence(value domain.TerminalValueEquivalence) {
	e.bindingRef(value.Target)
	e.text(string(value.Status))
	e.text(string(value.ReasonKind))
	e.text(value.ReasonCode)
	e.payload(value.Confirmed)
	e.payload(value.Reported)
}

func (e *fingerprintEncoder) recovery(value domain.AttemptRecoveryEvidence) {
	e.facts(value.Facts)
	e.flag(value.TerminalUnavailable)
	encodeFingerprintOption(e, value.AgentEndedAt, e.timestamp)
}

func (e *fingerprintEncoder) retryAssessment(value domain.RetryAssessment) {
	e.u8(uint8(value.Decision))
	e.text(value.PolicyVersion)
	e.text(string(value.JobID))
	e.text(string(value.AttemptID))
	e.i64(int64(value.Generation))
	e.text(string(value.Status))
	e.reason(value.Reason)
}

func (e *fingerprintEncoder) reason(value domain.TerminationReason) {
	e.text(string(value.Kind))
	e.text(value.Code)
	encodeFingerprintOption(e, value.Details, e.payload)
}
