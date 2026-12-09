package store

import (
	"encoding/base64"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const snapshotSchemaVersion uint32 = 1

// Field order defines the order used by the v1 writer.
type snapshotDTO struct {
	SchemaVersion uint32
	StoreID       string
	StoreRevision uint64
	Records       []recordDTO
	Admissions    []admissionDTO
	RecentCommits []receiptDTO
}

type recordDTO struct {
	Job      jobDTO
	Attempts []attemptDTO
	Events   []eventDTO
}

type jobDTO struct {
	ID                string
	Status            string
	Execution         executionDTO
	RetryPolicy       retryPolicyDTO
	CurrentAttemptID  string
	RetrySchedule     *retryScheduleDTO
	CancelRequestedAt *string
	FinalizedAt       *string
	CreatedAt         string
	UpdatedAt         string
}

type executionDTO struct {
	Module        string
	ModuleVersion string
	Backend       string
	Params        string
	TimeoutNS     int64
}

type retryPolicyDTO struct {
	MaxAttempts int64
	DelayNS     int64
	Version     string
}

type retryScheduleDTO struct {
	DecidedAt string
	NotBefore string
}

type attemptDTO struct {
	ID          string
	JobID       string
	Generation  int64
	Status      string
	Bindings    []bindingDTO
	Termination *terminationDTO
	CreatedAt   string
	UpdatedAt   string
}

type bindingDTO struct {
	Revision             uint64
	AgentInstanceID      string
	IntentRecordedAt     string
	DispatchAuthorizedAt *string
	Transmission         *transmissionDTO
	Admission            *admissionEvidenceDTO
	RunRef               *string
}

type transmissionDTO struct {
	Kind       string
	ObservedAt string
	SentAt     *string
}

type admissionEvidenceDTO struct {
	Kind       string
	ObservedAt string
	AcceptedAt *string
}

type terminationDTO struct {
	DecidedAt    string
	ObservedAt   *string
	AgentEndedAt *string
	Result       *string
	Reason       *reasonDTO
	Evidence     *terminationEvidenceDTO
}

type reasonDTO struct {
	Kind    string
	Code    string
	Details *string
}

type terminationEvidenceDTO struct {
	Basis           string
	BindingRevision uint64
	Facts           []factDTO
}

type factDTO struct {
	Kind        string
	Source      sourceDTO
	ConfirmedAt string
}

type sourceDTO struct {
	Kind string
	ID   string
}

type eventDTO struct {
	ID              string
	JobID           string
	AttemptID       *string
	Kind            string
	JobStatus       string
	AttemptStatus   string
	BindingRevision uint64
	RecordedAt      string
}

type admissionDTO struct {
	Key                      string
	JobID                    string
	RequestComparisonVersion uint32
	NormalizedRequest        string
	ComparisonContext        *string
}

type receiptDTO struct {
	StoreID            string
	BaseRevision       uint64
	ResultRevision     uint64
	CommitID           string
	FingerprintVersion uint32
	Fingerprint        string
	JobID              string
}

func toDTO(s snapshot) (snapshotDTO, error) {
	dto := snapshotDTO{SchemaVersion: snapshotSchemaVersion, StoreID: s.storeID, StoreRevision: s.revision}
	var conversion dtoConversion
	dto.Records = dtoIndexedSlice(s.records, "Records", conversion.writeRecord)
	if conversion.err != nil {
		return snapshotDTO{}, conversion.err
	}
	dto.Admissions = dtoSlice(s.admissions, func(a admissionRecord) admissionDTO {
		return admissionDTO{
			Key: a.key, JobID: string(a.jobID), RequestComparisonVersion: a.requestComparisonVersion,
			NormalizedRequest: base64.StdEncoding.EncodeToString(a.normalizedRequest),
			ComparisonContext: dtoPointer(a.comparisonContext, base64.StdEncoding.EncodeToString),
		}
	})
	dto.RecentCommits = dtoSlice(s.recentCommits, func(r commitReceipt) receiptDTO {
		return receiptDTO{
			StoreID: r.storeID, BaseRevision: r.baseRevision, ResultRevision: r.resultRevision, CommitID: r.commitID,
			FingerprintVersion: r.fingerprintVersion, Fingerprint: r.fingerprint, JobID: string(r.jobID),
		}
	})
	slices.SortFunc(dto.Records, func(a, b recordDTO) int { return strings.Compare(a.Job.ID, b.Job.ID) })
	slices.SortFunc(dto.Admissions, func(a, b admissionDTO) int { return strings.Compare(a.Key, b.Key) })
	return dto, nil
}

func fromDTO(dto snapshotDTO) (snapshot, error) {
	s := snapshot{storeID: dto.StoreID, revision: dto.StoreRevision}
	var conversion dtoConversion
	s.records = dtoIndexedSlice(dto.Records, "Records", conversion.readRecord)
	s.admissions = dtoIndexedSlice(dto.Admissions, "Admissions", func(a admissionDTO, field string) admissionRecord {
		return admissionRecord{
			key: a.Key, jobID: domain.JobID(a.JobID), requestComparisonVersion: a.RequestComparisonVersion,
			normalizedRequest: conversion.readBytes(field+".NormalizedRequest", a.NormalizedRequest),
			comparisonContext: dtoPointer(a.ComparisonContext, func(value string) []byte {
				return conversion.readBytes(field+".ComparisonContext", value)
			}),
		}
	})
	if conversion.err != nil {
		return snapshot{}, conversion.err
	}
	s.recentCommits = dtoSlice(dto.RecentCommits, func(r receiptDTO) commitReceipt {
		return commitReceipt{
			storeID: r.StoreID, baseRevision: r.BaseRevision, resultRevision: r.ResultRevision, commitID: r.CommitID,
			fingerprintVersion: r.FingerprintVersion, fingerprint: r.Fingerprint, jobID: domain.JobID(r.JobID),
		}
	})
	return s, nil
}

// dtoConversion retains the first value error while the field mapping stays explicit.
type dtoConversion struct {
	err error
}

type dtoValueError struct {
	field  string
	detail string
	cause  error
}

func (e *dtoValueError) Error() string { return e.field + ": " + e.detail }
func (e *dtoValueError) Unwrap() error { return e.cause }

func (c *dtoConversion) fail(field, detail string, cause error) {
	if c.err == nil {
		c.err = &dtoValueError{field: field, detail: detail, cause: cause}
	}
}

func dtoSlice[S, T any](source []S, convert func(S) T) []T {
	if source == nil {
		return nil
	}
	result := make([]T, len(source))
	for i, item := range source {
		result[i] = convert(item)
	}
	return result
}

func dtoIndexedSlice[S, T any](source []S, field string, convert func(S, string) T) []T {
	if source == nil {
		return nil
	}
	result := make([]T, len(source))
	for i, item := range source {
		result[i] = convert(item, fmt.Sprintf("%s[%d]", field, i))
	}
	return result
}

func dtoPointer[S, T any](source *S, convert func(S) T) *T {
	if source == nil {
		return nil
	}
	result := convert(*source)
	return &result
}

func (c *dtoConversion) writeTime(field string, value time.Time) string {
	text, err := value.UTC().MarshalText()
	if err != nil {
		c.fail(field, "time cannot be represented as UTC RFC3339Nano", err)
	}
	return string(text)
}

var utcTimePattern = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(\.[0-9]{1,9})?(Z|\+00:00)$`)

func (c *dtoConversion) readTime(field, value string) time.Time {
	if !utcTimePattern.MatchString(value) {
		c.fail(field, "expected a UTC RFC3339Nano time", nil)
		return time.Time{}
	}
	stamp, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		c.fail(field, "expected a valid UTC RFC3339Nano time", err)
	}
	return stamp.UTC()
}

func (c *dtoConversion) writeOptionalTime(field string, value *time.Time) *string {
	return dtoPointer(value, func(stamp time.Time) string { return c.writeTime(field, stamp) })
}

func (c *dtoConversion) readOptionalTime(field string, value *string) *time.Time {
	return dtoPointer(value, func(stamp string) time.Time { return c.readTime(field, stamp) })
}

func (c *dtoConversion) readBytes(field, value string) []byte {
	if value == "" {
		return []byte{}
	}
	decoded, err := base64.StdEncoding.Strict().DecodeString(value)
	if err != nil || base64.StdEncoding.EncodeToString(decoded) != value {
		c.fail(field, "expected canonical standard Base64", err)
		return nil
	}
	return decoded
}

func writePayload(value domain.Payload) string {
	return base64.StdEncoding.EncodeToString([]byte(value))
}

func (c *dtoConversion) readOptionalPayload(field string, value *string) *domain.Payload {
	return dtoPointer(value, func(payload string) domain.Payload {
		return domain.Payload(c.readBytes(field, payload))
	})
}

func (c *dtoConversion) writeRecord(record domain.JobRecord, field string) recordDTO {
	job := record.Job()
	jobPath := field + ".Job"
	return recordDTO{
		Job: jobDTO{
			ID: string(job.ID), Status: string(job.Status), CurrentAttemptID: string(job.CurrentAttemptID),
			Execution: executionDTO{
				Module: job.Execution.Module, ModuleVersion: job.Execution.ModuleVersion, Backend: job.Execution.Backend,
				Params: writePayload(job.Execution.Params), TimeoutNS: int64(job.Execution.Timeout),
			},
			RetryPolicy: retryPolicyDTO{
				MaxAttempts: job.RetryPolicy.MaxAttempts, DelayNS: int64(job.RetryPolicy.Delay), Version: job.RetryPolicy.Version,
			},
			RetrySchedule: dtoPointer(job.RetrySchedule, func(schedule domain.RetrySchedule) retryScheduleDTO {
				return retryScheduleDTO{
					DecidedAt: c.writeTime(jobPath+".RetrySchedule.DecidedAt", schedule.DecidedAt),
					NotBefore: c.writeTime(jobPath+".RetrySchedule.NotBefore", schedule.NotBefore),
				}
			}),
			CancelRequestedAt: c.writeOptionalTime(jobPath+".CancelRequestedAt", job.CancelRequestedAt),
			FinalizedAt:       c.writeOptionalTime(jobPath+".FinalizedAt", job.FinalizedAt),
			CreatedAt:         c.writeTime(jobPath+".CreatedAt", job.CreatedAt),
			UpdatedAt:         c.writeTime(jobPath+".UpdatedAt", job.UpdatedAt),
		},
		Attempts: dtoIndexedSlice(record.Attempts(), field+".Attempts", c.writeAttempt),
		Events: dtoIndexedSlice(record.Events(), field+".Events", func(event domain.Event, field string) eventDTO {
			return eventDTO{
				ID: string(event.ID), JobID: string(event.JobID),
				AttemptID: dtoPointer(event.AttemptID, func(id domain.AttemptID) string { return string(id) }),
				Kind:      string(event.Kind), JobStatus: string(event.JobStatus), AttemptStatus: string(event.AttemptStatus),
				BindingRevision: uint64(event.BindingRevision), RecordedAt: c.writeTime(field+".RecordedAt", event.RecordedAt),
			}
		}),
	}
}

func (c *dtoConversion) writeAttempt(attempt domain.Attempt, field string) attemptDTO {
	return attemptDTO{
		ID: string(attempt.ID), JobID: string(attempt.JobID), Generation: int64(attempt.Generation), Status: string(attempt.Status),
		Bindings: dtoIndexedSlice(attempt.Bindings, field+".Bindings", c.writeBinding),
		Termination: dtoPointer(attempt.Termination, func(termination domain.AttemptTermination) terminationDTO {
			return c.writeTermination(termination, field+".Termination")
		}),
		CreatedAt: c.writeTime(field+".CreatedAt", attempt.CreatedAt),
		UpdatedAt: c.writeTime(field+".UpdatedAt", attempt.UpdatedAt),
	}
}

func (c *dtoConversion) writeBinding(binding domain.AttemptBinding, field string) bindingDTO {
	return bindingDTO{
		Revision: uint64(binding.Revision), AgentInstanceID: string(binding.AgentInstanceID),
		IntentRecordedAt:     c.writeTime(field+".IntentRecordedAt", binding.IntentRecordedAt),
		DispatchAuthorizedAt: c.writeOptionalTime(field+".DispatchAuthorizedAt", binding.DispatchAuthorizedAt),
		Transmission: dtoPointer(binding.Transmission, func(transmission domain.TransmissionEvidence) transmissionDTO {
			return transmissionDTO{
				Kind: string(transmission.Kind), ObservedAt: c.writeTime(field+".Transmission.ObservedAt", transmission.ObservedAt),
				SentAt: c.writeOptionalTime(field+".Transmission.SentAt", transmission.SentAt),
			}
		}),
		Admission: dtoPointer(binding.Admission, func(admission domain.AdmissionEvidence) admissionEvidenceDTO {
			return admissionEvidenceDTO{
				Kind: string(admission.Kind), ObservedAt: c.writeTime(field+".Admission.ObservedAt", admission.ObservedAt),
				AcceptedAt: c.writeOptionalTime(field+".Admission.AcceptedAt", admission.AcceptedAt),
			}
		}),
		RunRef: dtoPointer(binding.RunRef, func(ref domain.RunRef) string { return string(ref) }),
	}
}

func (c *dtoConversion) writeTermination(termination domain.AttemptTermination, field string) terminationDTO {
	return terminationDTO{
		DecidedAt:    c.writeTime(field+".DecidedAt", termination.DecidedAt),
		ObservedAt:   c.writeOptionalTime(field+".ObservedAt", termination.ObservedAt),
		AgentEndedAt: c.writeOptionalTime(field+".AgentEndedAt", termination.AgentEndedAt),
		Result:       dtoPointer(termination.Result, writePayload),
		Reason: dtoPointer(termination.Reason, func(reason domain.TerminationReason) reasonDTO {
			return reasonDTO{Kind: string(reason.Kind), Code: reason.Code, Details: dtoPointer(reason.Details, writePayload)}
		}),
		Evidence: dtoPointer(termination.Evidence, func(evidence domain.TerminationEvidence) terminationEvidenceDTO {
			return terminationEvidenceDTO{
				Basis: string(evidence.Basis), BindingRevision: uint64(evidence.BindingRevision),
				Facts: dtoIndexedSlice(evidence.Facts, field+".Evidence.Facts", func(fact domain.TerminationFact, field string) factDTO {
					return factDTO{
						Kind: string(fact.Kind), Source: sourceDTO{Kind: string(fact.Source.Kind), ID: fact.Source.ID},
						ConfirmedAt: c.writeTime(field+".ConfirmedAt", fact.ConfirmedAt),
					}
				}),
			}
		}),
	}
}

func (c *dtoConversion) readRecord(record recordDTO, field string) domain.JobRecord {
	job := record.Job
	jobPath := field + ".Job"
	return domain.NewJobRecord(
		domain.Job{
			ID: domain.JobID(job.ID), Status: domain.JobStatus(job.Status), CurrentAttemptID: domain.AttemptID(job.CurrentAttemptID),
			Execution: domain.ExecutionSpec{
				Module: job.Execution.Module, ModuleVersion: job.Execution.ModuleVersion, Backend: job.Execution.Backend,
				Params: domain.Payload(c.readBytes(jobPath+".Execution.Params", job.Execution.Params)), Timeout: time.Duration(job.Execution.TimeoutNS),
			},
			RetryPolicy: domain.RetryPolicy{
				MaxAttempts: job.RetryPolicy.MaxAttempts, Delay: time.Duration(job.RetryPolicy.DelayNS), Version: job.RetryPolicy.Version,
			},
			RetrySchedule: dtoPointer(job.RetrySchedule, func(schedule retryScheduleDTO) domain.RetrySchedule {
				return domain.RetrySchedule{
					DecidedAt: c.readTime(jobPath+".RetrySchedule.DecidedAt", schedule.DecidedAt),
					NotBefore: c.readTime(jobPath+".RetrySchedule.NotBefore", schedule.NotBefore),
				}
			}),
			CancelRequestedAt: c.readOptionalTime(jobPath+".CancelRequestedAt", job.CancelRequestedAt),
			FinalizedAt:       c.readOptionalTime(jobPath+".FinalizedAt", job.FinalizedAt),
			CreatedAt:         c.readTime(jobPath+".CreatedAt", job.CreatedAt),
			UpdatedAt:         c.readTime(jobPath+".UpdatedAt", job.UpdatedAt),
		},
		dtoIndexedSlice(record.Attempts, field+".Attempts", c.readAttempt),
		dtoIndexedSlice(record.Events, field+".Events", func(event eventDTO, field string) domain.Event {
			return domain.Event{
				ID: domain.EventID(event.ID), JobID: domain.JobID(event.JobID),
				AttemptID: dtoPointer(event.AttemptID, func(id string) domain.AttemptID { return domain.AttemptID(id) }),
				Kind:      domain.EventKind(event.Kind), JobStatus: domain.JobStatus(event.JobStatus), AttemptStatus: domain.AttemptStatus(event.AttemptStatus),
				BindingRevision: domain.BindingRevision(event.BindingRevision), RecordedAt: c.readTime(field+".RecordedAt", event.RecordedAt),
			}
		}),
	)
}

func (c *dtoConversion) readAttempt(attempt attemptDTO, field string) domain.Attempt {
	return domain.Attempt{
		ID: domain.AttemptID(attempt.ID), JobID: domain.JobID(attempt.JobID),
		Generation: domain.Generation(attempt.Generation), Status: domain.AttemptStatus(attempt.Status),
		Bindings: dtoIndexedSlice(attempt.Bindings, field+".Bindings", c.readBinding),
		Termination: dtoPointer(attempt.Termination, func(termination terminationDTO) domain.AttemptTermination {
			return c.readTermination(termination, field+".Termination")
		}),
		CreatedAt: c.readTime(field+".CreatedAt", attempt.CreatedAt),
		UpdatedAt: c.readTime(field+".UpdatedAt", attempt.UpdatedAt),
	}
}

func (c *dtoConversion) readBinding(binding bindingDTO, field string) domain.AttemptBinding {
	return domain.AttemptBinding{
		Revision: domain.BindingRevision(binding.Revision), AgentInstanceID: domain.AgentInstanceID(binding.AgentInstanceID),
		IntentRecordedAt:     c.readTime(field+".IntentRecordedAt", binding.IntentRecordedAt),
		DispatchAuthorizedAt: c.readOptionalTime(field+".DispatchAuthorizedAt", binding.DispatchAuthorizedAt),
		Transmission: dtoPointer(binding.Transmission, func(transmission transmissionDTO) domain.TransmissionEvidence {
			return domain.TransmissionEvidence{
				Kind: domain.TransmissionKind(transmission.Kind), ObservedAt: c.readTime(field+".Transmission.ObservedAt", transmission.ObservedAt),
				SentAt: c.readOptionalTime(field+".Transmission.SentAt", transmission.SentAt),
			}
		}),
		Admission: dtoPointer(binding.Admission, func(admission admissionEvidenceDTO) domain.AdmissionEvidence {
			return domain.AdmissionEvidence{
				Kind: domain.AdmissionKind(admission.Kind), ObservedAt: c.readTime(field+".Admission.ObservedAt", admission.ObservedAt),
				AcceptedAt: c.readOptionalTime(field+".Admission.AcceptedAt", admission.AcceptedAt),
			}
		}),
		RunRef: dtoPointer(binding.RunRef, func(ref string) domain.RunRef { return domain.RunRef(ref) }),
	}
}

func (c *dtoConversion) readTermination(termination terminationDTO, field string) domain.AttemptTermination {
	return domain.AttemptTermination{
		DecidedAt:    c.readTime(field+".DecidedAt", termination.DecidedAt),
		ObservedAt:   c.readOptionalTime(field+".ObservedAt", termination.ObservedAt),
		AgentEndedAt: c.readOptionalTime(field+".AgentEndedAt", termination.AgentEndedAt),
		Result:       c.readOptionalPayload(field+".Result", termination.Result),
		Reason: dtoPointer(termination.Reason, func(reason reasonDTO) domain.TerminationReason {
			return domain.TerminationReason{
				Kind: domain.TerminationReasonKind(reason.Kind), Code: reason.Code,
				Details: c.readOptionalPayload(field+".Reason.Details", reason.Details),
			}
		}),
		Evidence: dtoPointer(termination.Evidence, func(evidence terminationEvidenceDTO) domain.TerminationEvidence {
			return domain.TerminationEvidence{
				Basis: domain.TerminationBasis(evidence.Basis), BindingRevision: domain.BindingRevision(evidence.BindingRevision),
				Facts: dtoIndexedSlice(evidence.Facts, field+".Evidence.Facts", func(fact factDTO, field string) domain.TerminationFact {
					return domain.TerminationFact{
						Kind: domain.TerminationFactKind(fact.Kind),
						Source: domain.TerminationSource{
							Kind: domain.TerminationSourceKind(fact.Source.Kind), ID: fact.Source.ID,
						},
						ConfirmedAt: c.readTime(field+".ConfirmedAt", fact.ConfirmedAt),
					}
				}),
			}
		}),
	}
}
