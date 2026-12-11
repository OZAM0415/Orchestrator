package store

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func fingerprintTestToken() commitToken {
	return commitToken{
		storeID: "00000000000000000000000000000001", baseRevision: 7,
		commitID: "cmd-1", fingerprintVersion: 1,
	}
}

func fingerprintTestTime(second int) time.Time {
	return time.Date(2026, time.January, 2, 3, 4, second, 0, time.UTC)
}

func fingerprintTestPointer[T any](value T) *T { return &value }

func TestCommandFingerprintDocumentedVectors(t *testing.T) {
	tests := []struct {
		name string
		ids  []domain.EventID
		size int
		want string
	}{
		{"one ID", []domain.EventID{"evt-1"}, 182, "430f934958278c6e3d596369d77654f85f3cd395e50ed4fde364ab657e41b56f"},
		{"nil IDs", nil, 161, "be6ee86ea8f394e841a71f9a5c7f03bafa5b03ce65106ef18d1616b151f63032"},
		{"empty IDs", []domain.EventID{}, 169, "13312470ea398fbfde7687dff932efb57982e9b7b7b8355bf62b6df55b07dbe3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := cancelRequestCommand{jobID: "job-1", at: fingerprintTestTime(5), eventIDs: tt.ids}
			checkFingerprintVector(t, cmd, tt.size, tt.want)
		})
	}
}

func checkFingerprintVector(t *testing.T, cmd fingerprintCommand, size int, want string) {
	t.Helper()
	wire, err := encodeFingerprintCommand(fingerprintTestToken(), cmd)
	if err != nil || len(wire) != size {
		t.Fatalf("encoded fingerprint length = %d, error = %v; want %d", len(wire), err, size)
	}
	got, err := commandFingerprint(fingerprintTestToken(), cmd)
	if err != nil || got != want {
		t.Fatalf("fingerprint = %q, error = %v; want %q", got, err, want)
	}
}

func fingerprintTestFact(kind domain.TerminationFactKind, source domain.TerminationSourceKind, sourceID string, sec int) domain.TerminationFact {
	return domain.TerminationFact{
		Kind: kind, Source: domain.TerminationSource{Kind: source, ID: sourceID},
		ConfirmedAt: fingerprintTestTime(sec),
	}
}

func fingerprintTestTarget() domain.AttemptBindingRef {
	return domain.AttemptBindingRef{
		AttemptRef:      domain.AttemptRef{JobID: "job-1", AttemptID: "attempt-2", Generation: 2},
		BindingRevision: 9, AgentInstanceID: "agent-3",
	}
}

func fingerprintTestOtherTarget() domain.AttemptBindingRef {
	return domain.AttemptBindingRef{
		AttemptRef:      domain.AttemptRef{JobID: "job-4", AttemptID: "attempt-5", Generation: 6},
		BindingRevision: 7, AgentInstanceID: "agent-8",
	}
}

func fingerprintTestRetry() domain.RetryAssessment {
	return domain.RetryAssessment{
		Decision: domain.RetryDenied, PolicyVersion: "policy-7",
		JobID: "retry-job", AttemptID: "retry-attempt", Generation: 3, Status: domain.AttemptFailed,
		Reason: domain.TerminationReason{
			Kind: domain.TerminationExecutionFailed, Code: "retry-code",
			Details: fingerprintTestPointer(domain.Payload("\x00\xfe")),
		},
	}
}

func fingerprintTestAdmit() admitCommand {
	return admitCommand{
		key: "ozam:00000000-0000-0000-0000-000000000001", requestComparisonVersion: 1,
		normalizedRequest: []byte{0xff, 0}, comparisonContext: fingerprintTestPointer([]byte{}),
		initialJob: domain.InitialJobInput{
			JobID: "job-1", AttemptID: "attempt-2",
			JobAcceptedEventID: "accepted-evt", AttemptCreatedEventID: "created-evt",
			Execution: domain.ExecutionSpec{
				Module: "mod", ModuleVersion: "ver", Backend: "backend",
				Params: "\x80\x00", Timeout: 7*time.Second + 9*time.Nanosecond,
			},
			RetryPolicy: domain.RetryPolicy{MaxAttempts: 3, Delay: 13 * time.Nanosecond, Version: "policy-2"},
			At:          fingerprintTestTime(3),
		},
	}
}

func fingerprintTestObservation() attemptObservationCommand {
	ptrTime := func(sec int) *time.Time { return fingerprintTestPointer(fingerprintTestTime(sec)) }
	return attemptObservationCommand{
		observation: domain.AttemptObservation{
			Target: fingerprintTestTarget(),
			Transmission: &domain.TransmissionObservation{
				Evidence: domain.TransmissionEvidence{
					Kind: domain.TransmissionDelivered, ObservedAt: fingerprintTestTime(7), SentAt: ptrTime(6),
				},
				Relation: domain.TransmissionSameRequest,
				ComparedWith: &domain.TransmissionEvidence{
					Kind: domain.TransmissionAttempted, ObservedAt: fingerprintTestTime(6), SentAt: ptrTime(5),
				},
			},
			Admission: &domain.AdmissionEvidence{
				Kind: domain.AdmissionAccepted, ObservedAt: fingerprintTestTime(8), AcceptedAt: ptrTime(7),
			},
			RunRef: &domain.RunRefObservation{Value: "run-2", Replaces: fingerprintTestPointer(domain.RunRef("run-1"))},
			Terminal: &domain.AttemptTerminalReport{
				Basis:      domain.TerminationBasisTerminalObservation,
				ObservedAt: ptrTime(10), AgentEndedAt: ptrTime(9),
				Result: fingerprintTestPointer(domain.Payload("\x00\xff")),
				Reason: &domain.TerminationReason{
					Kind: domain.TerminationExecutionFailed, Code: "terminal-code",
					Details: fingerprintTestPointer(domain.Payload("\x01\xfe")),
				},
				Facts: []domain.TerminationFact{
					fingerprintTestFact(domain.TerminationFactTerminalObserved, domain.TerminationSourceAgent, "agent-3", 10),
					fingerprintTestFact(domain.TerminationFactNewAdmissionBlocked, domain.TerminationSourceManager, "manager-1", 11),
				},
				Equivalence: &domain.TerminalValueEquivalence{
					Target: fingerprintTestOtherTarget(), Status: domain.AttemptFailed,
					ReasonKind: domain.TerminationExecutionFailed, ReasonCode: "equivalence-code",
					Confirmed: "\x02\xfd", Reported: "\x03\xfc",
				},
			},
			Recovery: &domain.AttemptRecoveryEvidence{
				Facts: []domain.TerminationFact{
					fingerprintTestFact(domain.TerminationFactAgentRetired, domain.TerminationSourceOperator, "operator-1", 12),
				},
				TerminalUnavailable: true, AgentEndedAt: ptrTime(12),
			},
		},
		retry: fingerprintTestRetry(), at: fingerprintTestTime(15), eventIDs: []domain.EventID{"evt-1", "evt-\xff"},
	}
}

func TestCommandFingerprintAllCommands(t *testing.T) {
	bound := fingerprintTestTarget()
	events := []domain.EventID{"evt-1", "evt-\xff"}
	proof := domain.AttemptReselectionProof{
		Target: fingerprintTestOtherTarget(),
		Fact:   fingerprintTestFact(domain.TerminationFactNeverDispatched, domain.TerminationSourceManager, "manager-2", 14),
	}
	// These lengths and digests are fixed fixtures generated separately from the
	// design table using Python struct.pack and hashlib.sha256. All optional
	// fields are present in the observation fixture so an omitted field changes
	// the digest even when the complete input would not satisfy a domain guard.
	tests := []struct {
		name string
		cmd  fingerprintCommand
		size int
		want string
	}{
		{"admit", fingerprintTestAdmit(), 366, "8d48618d4abb238e00e5ebfdfa7edd0c52188bfca5dc31fda13fc0b88fdacd3a"},
		{"intent", attemptIntentCommand{ref: bound.AttemptRef, target: "agent-3", at: fingerprintTestTime(4), eventIDs: events}, 235,
			"24cf3104c84791e85210691a24e6a5ca836a483ca538128c783356257ba048e2"},
		{"reselection", attemptReselectionCommand{ref: bound, newTarget: "new-agent", proof: proof, at: fingerprintTestTime(5), eventIDs: events}, 410,
			"02da3cb465aefbf3c7626c3cf7e7dd3daa26dcc331dfb464342ed535c848d604"},
		{"dispatch authorization", attemptDispatchAuthorizationCommand{ref: bound, at: fingerprintTestTime(6), eventIDs: events}, 259,
			"f792b592e04f49669aa4574fcb5a66768edf99d5762ba6219680d54124a90d6f"},
		{"observation", fingerprintTestObservation(), 1232, "2a52a97d268bbffa616376dc7d1355205c84019bc755395ff07d039ec0ef2ebf"},
		{"cancel request", cancelRequestCommand{jobID: "job-1", at: fingerprintTestTime(5), eventIDs: events}, 195,
			"9ead41fda8946de926f742ba62e851fedcc309e1d2d4c948d2a6fd060555681b"},
		{"cancel completion", cancelCompletionCommand{jobID: "job-1", at: fingerprintTestTime(16), eventIDs: events}, 198,
			"18486c41601a7109516540135f2f6e5b523961d4f0a5ad94daa53a5c4b62e12b"},
		{"retry", retryCommand{
			jobID: "job-1", expectedAttemptID: "attempt-2", expectedGeneration: 2, newAttemptID: "new-attempt",
			retry: fingerprintTestRetry(), at: fingerprintTestTime(17), eventIDs: events,
		}, 360, "46c101b4b990cc9572b284469fd8534ce95b072978cb0919b00a64244bc4c40d"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { checkFingerprintVector(t, tt.cmd, tt.size, tt.want) })
	}
}

func TestCommandFingerprintIncludesChangedNestedInputs(t *testing.T) {
	const original = "2a52a97d268bbffa616376dc7d1355205c84019bc755395ff07d039ec0ef2ebf"
	checkFingerprintVector(t, fingerprintTestObservation(), 1232, original)
	tests := []struct {
		name   string
		change func(*attemptObservationCommand)
	}{
		{"comparison time", func(cmd *attemptObservationCommand) {
			*cmd.observation.Transmission.ComparedWith.SentAt = fingerprintTestTime(1)
		}},
		{"transmission relation", func(cmd *attemptObservationCommand) {
			cmd.observation.Transmission.Relation = domain.TransmissionDifferentRequest
		}},
		{"nested admission time absent", func(cmd *attemptObservationCommand) {
			cmd.observation.Admission.AcceptedAt = nil
		}},
		{"replaced run reference", func(cmd *attemptObservationCommand) {
			*cmd.observation.RunRef.Replaces = "another-run"
		}},
		{"terminal observed time", func(cmd *attemptObservationCommand) {
			*cmd.observation.Terminal.ObservedAt = fingerprintTestTime(1)
		}},
		{"terminal end time", func(cmd *attemptObservationCommand) {
			*cmd.observation.Terminal.AgentEndedAt = fingerprintTestTime(1)
		}},
		{"terminal payload empty", func(cmd *attemptObservationCommand) {
			*cmd.observation.Terminal.Result = ""
		}},
		{"terminal details absent", func(cmd *attemptObservationCommand) {
			cmd.observation.Terminal.Reason.Details = nil
		}},
		{"fact order", func(cmd *attemptObservationCommand) {
			facts := cmd.observation.Terminal.Facts
			facts[0], facts[1] = facts[1], facts[0]
		}},
		{"terminal equivalence", func(cmd *attemptObservationCommand) {
			cmd.observation.Terminal.Equivalence.Confirmed = "\xff\x42"
		}},
		{"recovery source ID", func(cmd *attemptObservationCommand) {
			cmd.observation.Recovery.Facts[0].Source.ID = "another-operator"
		}},
		{"recovery bool", func(cmd *attemptObservationCommand) {
			cmd.observation.Recovery.TerminalUnavailable = false
		}},
		{"recovery end time", func(cmd *attemptObservationCommand) {
			*cmd.observation.Recovery.AgentEndedAt = fingerprintTestTime(1)
		}},
		{"retry details", func(cmd *attemptObservationCommand) {
			*cmd.retry.Reason.Details = "another-detail"
		}},
		{"unused event ID", func(cmd *attemptObservationCommand) {
			cmd.eventIDs[1] = "evt-\xfe"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cmd := fingerprintTestObservation()
			tt.change(&cmd)
			got, err := commandFingerprint(fingerprintTestToken(), cmd)
			if err != nil || got == original {
				t.Fatalf("changed input fingerprint = %q, error = %v", got, err)
			}
		})
	}
}

func TestCommandFingerprintValueBoundaries(t *testing.T) {
	token := fingerprintTestToken()
	cancel := cancelRequestCommand{jobID: "job-1", at: fingerprintTestTime(5), eventIDs: []domain.EventID{"evt-1"}}
	checkFingerprintVector(t, cancel, 182, "430f934958278c6e3d596369d77654f85f3cd395e50ed4fde364ab657e41b56f")

	sameInstant := cancel
	sameInstant.at = cancel.at.In(time.FixedZone("offset", 9*60*60))
	assertFingerprintRelation(t, token, cancel, token, sameInstant, true)

	otherToken := token
	otherToken.baseRevision++
	assertFingerprintRelation(t, token, cancel, otherToken, cancel, false)
	otherToken = token
	otherToken.storeID = "00000000000000000000000000000002"
	assertFingerprintRelation(t, token, cancel, otherToken, cancel, false)
	otherToken = token
	otherToken.commitID = "cmd-2"
	assertFingerprintRelation(t, token, cancel, otherToken, cancel, false)
	assertFingerprintRelation(t, token, cancel, token, cancelCompletionCommand(cancel), false)

	admit := fingerprintTestAdmit()
	admit.normalizedRequest = nil
	diff := admit
	diff.normalizedRequest = []byte{}
	assertFingerprintRelation(t, token, admit, token, diff, true)
	diff.comparisonContext = nil
	assertFingerprintRelation(t, token, admit, token, diff, false)

	obs := fingerprintTestObservation()
	obs.observation.Terminal.Facts = nil
	diffObs := fingerprintTestObservation()
	diffObs.observation.Terminal.Facts = []domain.TerminationFact{}
	assertFingerprintRelation(t, token, obs, token, diffObs, false)

	badTime := time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
	cancel.at = badTime
	obs.observation.Recovery.Facts[0].ConfirmedAt = badTime
	for _, cmd := range []fingerprintCommand{cancel, obs} {
		if digest, err := commandFingerprint(token, cmd); err == nil || digest != "" {
			t.Fatalf("%T with unencodable time returned digest %q, error %v", cmd, digest, err)
		}
	}
}

func TestCommandFingerprintIntegerLimitsAndRawStrings(t *testing.T) {
	token := fingerprintTestToken()
	token.baseRevision = math.MaxUint64
	token.commitID = "cmd-\xff"
	cmd := attemptIntentCommand{
		ref:    domain.AttemptRef{JobID: "job-\xff", AttemptID: "attempt-\x00", Generation: math.MinInt64},
		target: "agent",
	}
	// Independently encoded: unsigned max, signed min, raw non-UTF-8
	// identifiers, the zero time and the nil EventIDs marker.
	const want = "f4f1fdbf35f62da689fbe77c44a2f24bd435a73653db128b85f260db585db160"
	got, err := commandFingerprint(token, cmd)
	if err != nil || got != want {
		t.Fatalf("fingerprint = %q, error = %v; want %q", got, err, want)
	}
}

func assertFingerprintRelation(t *testing.T, token1 commitToken, cmd1 fingerprintCommand, token2 commitToken, cmd2 fingerprintCommand, equal bool) {
	t.Helper()
	first, err := commandFingerprint(token1, cmd1)
	if err != nil {
		t.Fatal(err)
	}
	second, err := commandFingerprint(token2, cmd2)
	if err != nil {
		t.Fatal(err)
	}
	if (first == second) != equal {
		t.Fatalf("fingerprint equivalence = %t, want %t (got %s and %s)", first == second, equal, first, second)
	}
}

func TestFreezeCommandDetachesMutableInputs(t *testing.T) {
	t.Run("observation", func(t *testing.T) {
		cmd := fingerprintTestObservation()
		frozen := cmd.freeze()
		cmd.eventIDs[0] = "changed"
		*cmd.observation.Transmission.Evidence.SentAt = time.Time{}
		*cmd.observation.Transmission.ComparedWith.SentAt = time.Time{}
		cmd.observation.Transmission.ComparedWith.Kind = "changed"
		cmd.observation.Transmission.Relation = 0
		*cmd.observation.Admission.AcceptedAt = time.Time{}
		cmd.observation.Admission.Kind = "changed"
		*cmd.observation.RunRef.Replaces = "changed"
		cmd.observation.RunRef.Value = "changed"
		*cmd.observation.Terminal.ObservedAt = time.Time{}
		*cmd.observation.Terminal.AgentEndedAt = time.Time{}
		*cmd.observation.Terminal.Result = "changed"
		*cmd.observation.Terminal.Reason.Details = "changed"
		cmd.observation.Terminal.Reason.Code = "changed"
		cmd.observation.Terminal.Facts[0].Source.ID = "changed"
		cmd.observation.Terminal.Equivalence.Reported = "changed"
		cmd.observation.Terminal.Basis = "changed"
		cmd.observation.Recovery.Facts[0].Source.ID = "changed"
		*cmd.observation.Recovery.AgentEndedAt = time.Time{}
		cmd.observation.Recovery.TerminalUnavailable = false
		*cmd.retry.Reason.Details = "changed"
		if !reflect.DeepEqual(frozen, fingerprintTestObservation()) {
			t.Fatal("changes to the submitted observation leaked into its frozen copy")
		}
		checkFingerprintVector(t, frozen, 1232, "2a52a97d268bbffa616376dc7d1355205c84019bc755395ff07d039ec0ef2ebf")
	})
	t.Run("admission", func(t *testing.T) {
		cmd := fingerprintTestAdmit()
		frozen := cmd.freeze()
		cmd.normalizedRequest[0] = 1
		*cmd.comparisonContext = []byte("changed")
		if !reflect.DeepEqual(frozen, fingerprintTestAdmit()) {
			t.Fatal("changes to the submitted admission leaked into its frozen copy")
		}
		cmd.comparisonContext = fingerprintTestPointer([]byte{1})
		frozen = cmd.freeze()
		(*cmd.comparisonContext)[0] = 2
		if (*frozen.comparisonContext)[0] != 1 {
			t.Fatal("the frozen command shares comparison context bytes")
		}
	})
}
