package store

import (
	"math"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const modelStoreID = "00000000000000000000000000000001"

func modelRecord(t *testing.T, job, attempt, event string) domain.JobRecord {
	t.Helper()
	record, err := domain.NewInitialJobRecord(domain.InitialJobInput{
		JobID: domain.JobID(job), AttemptID: domain.AttemptID(attempt),
		JobAcceptedEventID: domain.EventID(event), AttemptCreatedEventID: domain.EventID(event + "-attempt"),
		Execution: domain.ExecutionSpec{
			Module: "module", ModuleVersion: "v1", Backend: "backend",
			Params: domain.Payload("\xff\x00"), Timeout: 10 * time.Second,
		},
		RetryPolicy: domain.RetryPolicy{Version: "policy", MaxAttempts: 3, Delay: time.Second},
		At:          time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.FixedZone("example", 2*60*60)),
	})
	if err != nil {
		t.Fatal(err)
	}
	return record
}

func modelSnapshot(t *testing.T) snapshot {
	t.Helper()
	s := newSnapshot(modelStoreID)
	s.records = append(s.records, modelRecord(t, "job-a", "attempt-a", "event-a"), modelRecord(t, "job-b", "attempt-b", "event-b"))
	s.admissions = append(s.admissions,
		admissionRecord{key: "ozam:00000000-0000-0000-0000-000000000001", jobID: "job-a", requestComparisonVersion: math.MaxUint32},
		admissionRecord{key: "ozam:00000000-0000-0000-0000-000000000002", jobID: "job-b", requestComparisonVersion: 1},
	)
	return s
}

func modelReceipt(s snapshot, revision uint64) commitReceipt {
	return commitReceipt{
		storeID: s.storeID, baseRevision: revision - 1, resultRevision: revision,
		commitID: "example-id", fingerprintVersion: 1, fingerprint: strings.Repeat("a", 64), jobID: "job-a",
	}
}

func TestSnapshotValidationRejectsGlobalInconsistency(t *testing.T) {
	for _, tc := range []struct {
		name   string
		field  string
		change func(*snapshot)
	}{
		{"zero StoreID", "StoreID", func(s *snapshot) { s.storeID = strings.Repeat("0", 32) }},
		{"uppercase StoreID", "StoreID", func(s *snapshot) { s.storeID = strings.Repeat("A", 32) }},
		{"duplicate Job ID", "Records[1].Job.ID", func(s *snapshot) {
			s.records[1] = modelRecord(t, "job-a", "attempt-other", "event-other")
		}},
		{"cross-job Attempt ID collision", "Records[1].Attempts[0].ID", func(s *snapshot) {
			s.records[1] = modelRecord(t, "job-b", "attempt-a", "event-other")
		}},
		{"cross-job Event ID collision", "Records[1].Events[0].ID", func(s *snapshot) {
			s.records[1] = modelRecord(t, "job-b", "attempt-other", "event-a")
		}},
		{"missing Job mapping", "Admissions", func(s *snapshot) { s.admissions = s.admissions[:1] }},
		{"duplicate Job mapping", "Admissions[1].JobID", func(s *snapshot) { s.admissions[1].jobID = "job-a" }},
		{"orphan Job", "Admissions[1].JobID", func(s *snapshot) { s.admissions[1].jobID = "nonexistent" }},
		{"duplicate key", "Admissions[1].Key", func(s *snapshot) { s.admissions[1].key = s.admissions[0].key }},
		{"wrong key prefix", "Admissions[0].Key", func(s *snapshot) { s.admissions[0].key = "other:00000000-0000-0000-0000-000000000001" }},
		{"uppercase UUID", "Admissions[0].Key", func(s *snapshot) { s.admissions[0].key = "ozam:00000000-0000-0000-0000-00000000000A" }},
		{"zero comparison version", "Admissions[0].RequestComparisonVersion", func(s *snapshot) { s.admissions[0].requestComparisonVersion = 0 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := modelSnapshot(t)
			if err := s.validate(); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			tc.change(&s)
			if err := s.validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("validate() = %v, want %s violation", err, tc.field)
			}
		})
	}
}

func TestSnapshotValidationReceiptWindow(t *testing.T) {
	s := modelSnapshot(t)
	if err := s.validate(); err != nil {
		t.Fatalf("restored revision zero with records and admissions: %v", err)
	}
	s.recentCommits = append(s.recentCommits, modelReceipt(s, 1))
	if err := s.validate(); err == nil {
		t.Fatal("revision zero accepted a receipt")
	}

	for _, revision := range []uint64{1, 255, 256, 257, math.MaxUint64} {
		s := modelSnapshot(t)
		s.revision = revision
		count := min(revision, 256)
		for i := uint64(0); i < count; i++ {
			s.recentCommits = append(s.recentCommits, modelReceipt(s, revision-count+1+i))
		}
		// Reusing a raw CommitID in distinct revision-scoped keys is permitted.
		if err := s.validate(); err != nil {
			t.Fatalf("revision %d: %v", revision, err)
		}
		if revision == math.MaxUint64 {
			wire, err := encodeSnapshot(s)
			if err != nil {
				t.Fatal(err)
			}
			restored, err := decodeSnapshot(wire)
			if err != nil {
				t.Fatal(err)
			}
			if restored.revision != revision || !reflect.DeepEqual(restored.recentCommits, s.recentCommits) {
				t.Fatal("JSON round trip changed the maximum revision or its receipt window")
			}
		}
		s.recentCommits = s.recentCommits[1:]
		if err := s.validate(); err == nil {
			t.Fatalf("revision %d accepted a missing receipt", revision)
		}
	}
}

func TestSnapshotValidationRejectsInvalidReceipt(t *testing.T) {
	for _, tc := range []struct {
		name   string
		field  string
		change func(*snapshot)
	}{
		{"wrong lineage", "RecentCommits[1].StoreID", func(s *snapshot) { s.recentCommits[1].storeID = strings.Repeat("1", 32) }},
		{"result out of order", "RecentCommits[0].ResultRevision", func(s *snapshot) {
			s.recentCommits[0], s.recentCommits[1] = s.recentCommits[1], s.recentCommits[0]
		}},
		{"repeated result", "RecentCommits[1].ResultRevision", func(s *snapshot) { s.recentCommits[1].resultRevision-- }},
		{"wrong base", "RecentCommits[1].BaseRevision", func(s *snapshot) { s.recentCommits[1].baseRevision = math.MaxUint64 }},
		{"missing commit identifier", "RecentCommits[1].CommitID", func(s *snapshot) { s.recentCommits[1].commitID = "" }},
		{"wrong fingerprint version", "RecentCommits[1].FingerprintVersion", func(s *snapshot) { s.recentCommits[1].fingerprintVersion = 2 }},
		{"noncanonical fingerprint", "RecentCommits[1].Fingerprint", func(s *snapshot) { s.recentCommits[1].fingerprint = strings.Repeat("A", 64) }},
		{"wrong fingerprint length", "RecentCommits[1].Fingerprint", func(s *snapshot) { s.recentCommits[1].fingerprint = "a" }},
		{"missing Job reference", "RecentCommits[1].JobID", func(s *snapshot) { s.recentCommits[1].jobID = "nonexistent" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := modelSnapshot(t)
			s.revision = 2
			s.recentCommits = append(s.recentCommits, modelReceipt(s, 1), modelReceipt(s, 2))
			if err := s.validate(); err != nil {
				t.Fatalf("valid control: %v", err)
			}
			tc.change(&s)
			if err := s.validate(); err == nil || !strings.Contains(err.Error(), tc.field) {
				t.Fatalf("validate() = %v, want %s violation", err, tc.field)
			}
		})
	}
}

func TestDTOOrderingAndOwnedOptionalValues(t *testing.T) {
	s := modelSnapshot(t)
	s.records[0], s.records[1] = s.records[1], s.records[0]
	s.admissions[0], s.admissions[1] = s.admissions[1], s.admissions[0]
	empty := []byte{}
	s.admissions[0].comparisonContext = &empty
	s.admissions[0].normalizedRequest = []byte{255, 0}
	dto, err := toDTO(s)
	if err != nil {
		t.Fatal(err)
	}
	if dto.Records[0].Job.ID != "job-a" || dto.Admissions[0].JobID != "job-a" ||
		s.records[0].Job().ID != "job-b" || s.admissions[0].jobID != "job-b" {
		t.Fatal("writer did not sort its own copies")
	}
	if dto.Admissions[0].NormalizedRequest != "" || dto.Admissions[0].ComparisonContext != nil ||
		dto.Admissions[1].NormalizedRequest != "/wA=" || dto.Admissions[1].ComparisonContext == nil ||
		*dto.Admissions[1].ComparisonContext != "" {
		t.Fatal("writer lost binary or optional data")
	}
	dto.Records[0], dto.Records[1] = dto.Records[1], dto.Records[0]
	dto.Admissions[0], dto.Admissions[1] = dto.Admissions[1], dto.Admissions[0]
	got, err := fromDTO(dto)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.validate(); err != nil {
		t.Fatal(err)
	}
	if got.records[0].Job().ID != "job-b" || got.admissions[0].jobID != "job-b" {
		t.Fatal("reader changed valid array order")
	}
	if !reflect.DeepEqual(got.admissions[0].normalizedRequest, []byte{255, 0}) ||
		got.admissions[0].comparisonContext == nil || *got.admissions[0].comparisonContext == nil ||
		len(*got.admissions[0].comparisonContext) != 0 || got.admissions[1].comparisonContext != nil ||
		!got.records[0].Job().CreatedAt.Equal(s.records[0].Job().CreatedAt) ||
		got.records[0].Job().Execution.Params != s.records[0].Job().Execution.Params {
		t.Fatal("reader lost bytes, pointer presence, or nanosecond precision")
	}
	got.admissions[0].normalizedRequest[0] = 0
	*got.admissions[0].comparisonContext = append(*got.admissions[0].comparisonContext, 1)
	if s.admissions[0].normalizedRequest[0] != 255 || len(*s.admissions[0].comparisonContext) != 0 {
		t.Fatal("restored state shares mutable values with the source")
	}
}

func TestDTORejectsInvalidTimesWithoutPartialSnapshot(t *testing.T) {
	for _, stamp := range []string{
		"2026-01-02T03:04:05.1234567891Z",
		"2026-01-02T03:04:05,123Z",
		"2026-01-02T03:04:05+01:00",
		"2026-01-02T03:04:05-00:00",
		"2026-01-02T3:04:05Z",
		"2026-01-02T03:04Z",
		"2026-02-30T03:04:05Z",
		"2026-01-02T03:04:60Z",
		"10000-01-02T03:04:05Z",
	} {
		dto, err := toDTO(modelSnapshot(t))
		if err != nil {
			t.Fatal(err)
		}
		dto.Records[1].Job.CreatedAt = stamp
		got, err := fromDTO(dto)
		if err == nil || !strings.Contains(err.Error(), "Records[1].Job.CreatedAt") || !reflect.DeepEqual(got, snapshot{}) {
			t.Fatalf("fromDTO accepted invalid time %q or returned partial data: %v", stamp, err)
		}
		if strings.Contains(err.Error(), stamp) {
			t.Fatal("time error disclosed the input")
		}
	}
	dto, err := toDTO(modelSnapshot(t))
	if err != nil {
		t.Fatal(err)
	}
	dto.Records[0].Job.CreatedAt = "2026-01-02T03:04:05.120000000+00:00"
	got, err := fromDTO(dto)
	if err != nil || !got.records[0].Job().CreatedAt.Equal(time.Date(2026, 1, 2, 3, 4, 5, 120000000, time.UTC)) {
		t.Fatalf("canonical UTC offset and trailing fractional zeroes: %v", err)
	}

	s := modelSnapshot(t)
	job := s.records[1].Job()
	job.CreatedAt = time.Date(9999, 12, 31, 23, 59, 0, 0, time.FixedZone("west", -60*60))
	s.records[1] = domain.NewJobRecord(job, s.records[1].Attempts(), s.records[1].Events())
	if got, err := toDTO(s); err == nil || !strings.Contains(err.Error(), "Records[1].Job.CreatedAt") || !reflect.DeepEqual(got, snapshotDTO{}) {
		t.Fatalf("out-of-range UTC conversion produced partial data: %v", err)
	}
}

func TestDTORejectsMalformedBase64WithoutPartialSnapshot(t *testing.T) {
	for _, value := range []string{"/wA", "/wA==", "/wB=", "/wA=\r\n", "/wA= ", "_wA="} {
		dto, err := toDTO(modelSnapshot(t))
		if err != nil {
			t.Fatal(err)
		}
		dto.Admissions[1].NormalizedRequest = value
		got, err := fromDTO(dto)
		if err == nil || !strings.Contains(err.Error(), "Admissions[1].NormalizedRequest") || !reflect.DeepEqual(got, snapshot{}) {
			t.Fatalf("fromDTO accepted malformed Base64 %q or returned partial data: %v", value, err)
		}
		if strings.Contains(err.Error(), value) {
			t.Fatal("Base64 error disclosed the input")
		}
	}
}

func TestDTORestoresNestedLifecycleEvidence(t *testing.T) {
	at := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	policy := domain.RetryPolicy{Version: "v1", MaxAttempts: 3, Delay: time.Second}
	queued, err := domain.NewInitialJobRecord(domain.InitialJobInput{
		JobID: "job", AttemptID: "attempt-1", JobAcceptedEventID: "accepted", AttemptCreatedEventID: "created-1",
		Execution:   domain.ExecutionSpec{Module: "module", ModuleVersion: "v1", Backend: "backend", Timeout: time.Minute},
		RetryPolicy: policy, At: at,
	})
	if err != nil {
		t.Fatal(err)
	}

	first, ref := modelAuthorizeAttempt(t, queued, at, "first", true)
	observedAt := at.Add(time.Second)
	report := domain.AttemptObservation{
		Target: ref,
		Transmission: &domain.TransmissionObservation{Evidence: domain.TransmissionEvidence{
			Kind: domain.TransmissionDelivered, ObservedAt: observedAt, SentAt: &at,
		}},
		Admission: &domain.AdmissionEvidence{
			Kind: domain.AdmissionAccepted, ObservedAt: observedAt, AcceptedAt: &observedAt,
		},
		RunRef: &domain.RunRefObservation{Value: "run-one"},
	}
	running, _, err := first.WithAttemptObservation(report, domain.RetryAssessment{}, observedAt, "attempt-running", "job-running")
	if err != nil {
		t.Fatal(err)
	}
	modelRoundTripRecord(t, running)

	endedAt := observedAt.Add(time.Second)
	details := domain.Payload("\xff\x01")
	reason := domain.TerminationReason{Kind: domain.TerminationExecutionFailed, Code: "timeout-at-backend", Details: &details}
	terminalFact := domain.TerminationFact{
		Kind:        domain.TerminationFactTerminalObserved,
		Source:      domain.TerminationSource{Kind: domain.TerminationSourceAgent, ID: string(ref.AgentInstanceID)},
		ConfirmedAt: endedAt,
	}
	failed := &domain.AttemptTerminalReport{
		Basis: domain.TerminationBasisTerminalObservation, Reason: &reason, ObservedAt: &endedAt, AgentEndedAt: &endedAt,
		Facts: []domain.TerminationFact{
			terminalFact,
			{
				Kind: domain.TerminationFactNewAdmissionBlocked, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
				ConfirmedAt: observedAt,
			},
		},
	}
	retry := domain.RetryAssessment{
		Decision: domain.RetryAllowed, PolicyVersion: policy.Version, JobID: ref.JobID, AttemptID: ref.AttemptID,
		Generation: ref.Generation, Status: domain.AttemptFailed, Reason: reason,
	}
	waiting, _, err := running.WithAttemptObservation(domain.AttemptObservation{Target: ref, Terminal: failed}, retry, endedAt, "attempt-failed", "job-waiting")
	if err != nil {
		t.Fatal(err)
	}
	modelRoundTripRecord(t, waiting)

	due := waiting.Job().RetrySchedule.NotBefore
	next, err := waiting.WithRetry(ref.AttemptID, ref.Generation, "attempt-2", retry, due, "created-2", "queued-2")
	if err != nil {
		t.Fatal(err)
	}
	modelRoundTripRecord(t, next)
	attempts := next.Attempts()
	attempts[1].Bindings = []domain.AttemptBinding{}
	modelRoundTripRecord(t, domain.NewJobRecord(next.Job(), attempts, next.Events()))

	second, secondRef := modelAuthorizeAttempt(t, next, due, "second", false)
	cancelled, _, err := second.WithCancelRequest(due.Add(time.Second), "cancel")
	if err != nil {
		t.Fatal(err)
	}
	result := domain.Payload("")
	terminalFact.Source.ID = string(secondRef.AgentInstanceID)
	terminalFact.ConfirmedAt = due.Add(2 * time.Second)
	completed, _, err := cancelled.WithAttemptObservation(domain.AttemptObservation{
		Target: secondRef,
		Terminal: &domain.AttemptTerminalReport{
			Basis: domain.TerminationBasisTerminalObservation, Result: &result,
			Facts: []domain.TerminationFact{terminalFact},
		},
	}, domain.RetryAssessment{}, terminalFact.ConfirmedAt, "attempt-completed", "job-cancelled")
	if err != nil {
		t.Fatal(err)
	}
	modelRoundTripRecord(t, completed)

	// Record validation accepts non-sorted storage history. The codec must not
	// move the current attempt to the end or sort by Event.RecordedAt.
	attempts = completed.Attempts()
	attempts[0], attempts[1] = attempts[1], attempts[0]
	events := completed.Events()
	events[0], events[1] = events[1], events[0]
	modelRoundTripRecord(t, domain.NewJobRecord(completed.Job(), attempts, events))
}

func modelAuthorizeAttempt(t *testing.T, record domain.JobRecord, at time.Time, label string, reselect bool) (domain.JobRecord, domain.AttemptBindingRef) {
	t.Helper()
	attempt, ok := record.CurrentAttempt()
	if !ok {
		t.Fatal("missing fixture attempt")
	}
	ref := domain.AttemptBindingRef{
		AttemptRef:      domain.AttemptRef{JobID: attempt.JobID, AttemptID: attempt.ID, Generation: attempt.Generation},
		BindingRevision: 1, AgentInstanceID: "agent-a",
	}
	started, err := record.WithAttemptIntent(ref.AttemptRef, ref.AgentInstanceID, at, domain.EventID(label+"-intent"))
	if err != nil {
		t.Fatal(err)
	}
	if reselect {
		proof := domain.AttemptReselectionProof{Target: ref, Fact: domain.TerminationFact{
			Kind: domain.TerminationFactNeverDispatched, Source: domain.TerminationSource{Kind: domain.TerminationSourceManager},
			ConfirmedAt: at,
		}}
		started, err = started.WithAttemptReselection(ref, "agent-b", proof, at, domain.EventID(label+"-reselect"))
		if err != nil {
			t.Fatal(err)
		}
		ref.AgentInstanceID = "agent-b"
		ref.BindingRevision = 2
	}
	authorized, _, err := started.WithAttemptDispatchAuthorization(ref, at, domain.EventID(label+"-authorize"))
	if err != nil {
		t.Fatal(err)
	}
	return authorized, ref
}

func modelRoundTripRecord(t *testing.T, source domain.JobRecord) {
	t.Helper()
	s := newSnapshot(modelStoreID)
	s.records = append(s.records, source)
	s.admissions = append(s.admissions, admissionRecord{
		key: "ozam:00000000-0000-0000-0000-000000000001", jobID: source.Job().ID, requestComparisonVersion: 1,
	})
	if err := s.validate(); err != nil {
		t.Fatalf("valid round-trip fixture: %v", err)
	}
	dto, err := toDTO(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := fromDTO(dto)
	if err != nil {
		t.Fatal(err)
	}
	if err := got.validate(); err != nil {
		t.Fatalf("restored record is invalid: %v", err)
	}
	if !reflect.DeepEqual(got.records[0], source) {
		t.Fatalf("restored %v changed nested state or history", source.Job().Status)
	}
	// Event attempt references in the DTO are detached both ways.
	for _, event := range dto.Records[0].Events {
		if event.AttemptID != nil {
			*event.AttemptID = "mutated"
			break
		}
	}
	if !reflect.DeepEqual(got.records[0], source) {
		t.Fatal("restored record shares a mutable reference with the DTO")
	}
	wire, err := encodeSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	restored, err := decodeSnapshot(wire)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(restored.records[0], source) {
		t.Fatalf("JSON round trip changed the %v record's nested state or history", source.Job().Status)
	}
}
