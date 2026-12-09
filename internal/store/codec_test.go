package store

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const codecStoreID = "00000000000000000000000000000001"

const goldenSnapshotBody = `{"SchemaVersion":1,"StoreID":"00000000000000000000000000000001","StoreRevision":0,"Records":[],"Admissions":[],"RecentCommits":[]}`

const goldenSnapshotFile = `{"snapshot":{"SchemaVersion":1,"StoreID":"00000000000000000000000000000001","StoreRevision":0,"Records":[],"Admissions":[],"RecentCommits":[]},"sha256":"a6fe60f6ed3e5608ddc877dc328ecac91f13d4c8f8f9683682d859e30638954d"}`

const codecRecordJSON = `{"Job":{"ID":"job-a","Status":"QUEUED","Execution":{"Module":"module","ModuleVersion":"v1","Backend":"test","Params":"","TimeoutNS":9007199254740993},"RetryPolicy":{"MaxAttempts":1,"DelayNS":0,"Version":"v1"},"CurrentAttemptID":"attempt-a","RetrySchedule":null,"CancelRequestedAt":null,"FinalizedAt":null,"CreatedAt":"2026-01-02T03:04:05.123456789Z","UpdatedAt":"2026-01-02T03:04:05Z"},"Attempts":[{"ID":"attempt-a","JobID":"job-a","Generation":1,"Status":"CREATED","Bindings":null,"Termination":null,"CreatedAt":"2026-01-02T03:04:05Z","UpdatedAt":"2026-01-02T03:04:05Z"}],"Events":[{"ID":"new-a","JobID":"job-a","AttemptID":"attempt-a","Kind":"ATTEMPT_CREATED","JobStatus":"QUEUED","AttemptStatus":"CREATED","BindingRevision":0,"RecordedAt":"2026-01-02T03:04:05Z"},{"ID":"accepted-a","JobID":"job-a","AttemptID":null,"Kind":"JOB_ACCEPTED","JobStatus":"QUEUED","AttemptStatus":"","BindingRevision":0,"RecordedAt":"2026-01-02T03:04:04Z"}]}`

const codecAdmissionJSON = `{"Key":"ozam:00000000-0000-0000-0000-000000000001","JobID":"job-a","RequestComparisonVersion":1,"NormalizedRequest":"","ComparisonContext":null}`

func TestSnapshotGoldenFile(t *testing.T) {
	want := newSnapshot(codecStoreID)
	data, err := encodeSnapshot(want)
	if err != nil || string(data) != goldenSnapshotFile {
		t.Fatalf("encoded snapshot = %s, %v", data, err)
	}
	if len(goldenSnapshotBody) != 130 {
		t.Fatal("golden snapshot body must be 130 bytes")
	}
	got, err := decodeSnapshot([]byte(goldenSnapshotFile))
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("decoded the fixed golden file with error %v; snapshot matches: %t", err, reflect.DeepEqual(got, want))
	}
}

func TestSnapshotChecksumUsesRawBodyBytes(t *testing.T) {
	// Outer whitespace and key order are outside the checksum, while all inner whitespace is covered.
	outerOnly := " \n" + `{  "sha256" : "a6fe60f6ed3e5608ddc877dc328ecac91f13d4c8f8f9683682d859e30638954d", "snapshot" : ` +
		" \n" + goldenSnapshotBody + " \n  } \t\n"
	if _, err := decodeSnapshot([]byte(outerOnly)); err != nil {
		t.Fatalf("outer whitespace and order: %v", err)
	}
	inner := strings.Replace(goldenSnapshotBody, `"Records":[]`, `"Records": []`, 1)
	staleHash := strings.Replace(goldenSnapshotFile, goldenSnapshotBody, inner, 1)
	checkCodecError(t, staleHash, "checksum_mismatch", "")
	if _, err := decodeSnapshot(codecFile(inner)); err != nil {
		t.Fatalf("inner whitespace with its correct checksum: %v", err)
	}

	unsupported := strings.Replace(goldenSnapshotBody, `"SchemaVersion":1`, `"SchemaVersion":2`, 1)
	checkCodecError(t, strings.Replace(goldenSnapshotFile, goldenSnapshotBody, unsupported, 1), "checksum_mismatch", "")
	checkCodecError(t, string(codecFile(unsupported)), "unsupported_schema", "")
	checkCodecError(t, string(codecFile(`{"SchemaVersion":2,"FutureShape":null}`)), "unsupported_schema", "")
	checkCodecError(t, strings.Replace(goldenSnapshotFile, "a6fe60", "A6FE60", 1), "invalid_format", "")
	escapedKey := strings.Replace(goldenSnapshotBody, `"StoreRevision"`, `"\u0053toreRevision"`, 1)
	if _, err := decodeSnapshot(codecFile(escapedKey)); err != nil {
		t.Fatalf("escaped key spelling with its correct checksum: %v", err)
	}
}

func TestSnapshotRejectsStrictJSONViolations(t *testing.T) {
	body := codecBody(codecRecordJSON, codecAdmissionJSON)
	if _, err := decodeSnapshot(codecFile(body)); err != nil {
		t.Fatalf("valid control: %v", err)
	}

	const secret = "sensitive-payload-marker"
	tests := []struct {
		name        string
		old         string
		replacement string
	}{
		{"invalid UTF-8", `"Module":"module"`, "\"Module\":\"module\xff\""},
		{"high surrogate", `"Module":"module"`, `"Module":"\uD800"`},
		{"low surrogate", `"Module":"module"`, `"Module":"\uDC00"`},
		{"reversed surrogate", `"Module":"module"`, `"Module":"\uDC00\uD800"`},
		{"unpaired after pair", `"Module":"module"`, `"Module":"\uD800\uDC00\uD800"`},
		{"malformed escape", `"Module":"module"`, `"Module":"\q"`},
		{"escaped duplicate", `"ID":"job-a"`, `"ID":"job-a","\u0049D":"again"`},
		{"nested duplicate", `"Module":"module"`, `"Module":"module","Module":"again"`},
		{"nested wrong case", `"Module":"module"`, `"module":"module"`},
		{"root wrong case", `"Records":[`, `"records":[`},
		{"unknown sensitive key", `"Module":"module"`, `"Module":"module","` + secret + `":"private"`},
		{"missing nullable field", `"CancelRequestedAt":null,`, ""},
		{"null structure", `"Execution":{"Module":"module","ModuleVersion":"v1","Backend":"test","Params":"","TimeoutNS":9007199254740993}`, `"Execution":null`},
		{"null Job field", `"Job":{"ID":"job-a"`, `"Job":{"ID":null`},
		{"null nonnullable array", `"RecentCommits":[]`, `"RecentCommits":null`},
		{"null record element", `"Records":[{`, `"Records":[null,{`},
		{"null attempt element", `"Attempts":[{`, `"Attempts":[null,{`},
		{"non-object event element", `"Events":[{`, `"Events":[42,{`},
		{"Base64 array", `"Params":""`, `"Params":[]`},
		{"Base64 number", `"Params":""`, `"Params":5`},
		{"Base64 null", `"Params":""`, `"Params":null`},
		{"quoted integer", `"Generation":1`, `"Generation":"1"`},
		{"fraction", `"Generation":1`, `"Generation":1.0`},
		{"exponent", `"Generation":1`, `"Generation":1e0`},
		{"signed overflow", `"Generation":1`, `"Generation":9223372036854775808`},
		{"unsigned overflow", `"StoreRevision":0`, `"StoreRevision":18446744073709551616`},
		{"unsigned negative zero", `"StoreRevision":0`, `"StoreRevision":-0`},
		{"uint32 overflow", `"RequestComparisonVersion":1`, `"RequestComparisonVersion":4294967296`},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			input := strings.Replace(body, tc.old, tc.replacement, 1)
			if input == body {
				t.Fatal("fixture mutation did not apply")
			}
			checkCodecError(t, string(codecFile(input)), "invalid_format", secret)
		})
	}
	for name, raw := range map[string]string{
		"trailing value":            goldenSnapshotFile + ` null`,
		"outer duplicate":           strings.Replace(goldenSnapshotFile, `{"snapshot":`, `{"\u0073ha256":"`+secret+`","snapshot":`, 1),
		"outer unknown":             strings.Replace(goldenSnapshotFile, `{"snapshot":`, `{"`+secret+`":0,"snapshot":`, 1),
		"array instead of snapshot": string(codecFile("[]")),
		"null instead of snapshot":  string(codecFile("null")),
		"unsupported v1 layout":     string(codecFile(`{"SchemaVersion":"1"}`)),
	} {
		t.Run(name, func(t *testing.T) { checkCodecError(t, raw, "invalid_format", secret) })
	}
}

func TestSnapshotTextPreservesReplacementRuneAndValidEscapes(t *testing.T) {
	body := codecBody(codecRecordJSON, codecAdmissionJSON)
	for _, test := range []struct {
		jsonText string
		want     string
	}{
		{`"�"`, "�"},
		{`"\uD83D\uDE00"`, "😀"},
		{`"\\uD800"`, `\uD800`},
		{`"escaped \" quote"`, `escaped " quote`},
	} {
		t.Run(test.jsonText, func(t *testing.T) {
			input := strings.Replace(body, `"Module":"module"`, `"Module":`+test.jsonText, 1)
			got, err := decodeSnapshot(codecFile(input))
			if err != nil {
				t.Fatal(err)
			}
			if got.records[0].Job().Execution.Module != test.want {
				t.Fatalf("module = %q, want %q", got.records[0].Job().Execution.Module, test.want)
			}
		})
	}
}

func TestSnapshotCodecOptionalBytesHistoryAndExactTime(t *testing.T) {
	record := strings.Replace(codecRecordJSON, `"Bindings":null`, `"Bindings":[]`, 1)
	record = strings.Replace(record, `"Params":""`, `"Params":"/wA="`, 1)
	record = strings.Replace(record, "05.123456789Z", "05.123456789+00:00", 1)
	admission := strings.Replace(codecAdmissionJSON, `"ComparisonContext":null`, `"ComparisonContext":""`, 1)
	s, err := decodeSnapshot(codecFile(codecBody(record, admission)))
	if err != nil {
		t.Fatal(err)
	}

	wantTime := time.Date(2026, 1, 2, 3, 4, 5, 123456789, time.UTC)
	gotJob := s.records[0].Job()
	if !gotJob.CreatedAt.Equal(wantTime) ||
		gotJob.Execution.Params != domain.Payload(string([]byte{255, 0})) ||
		gotJob.Execution.Timeout != time.Duration(9007199254740993) {
		t.Fatal("domain job values changed on decode")
	}
	if got := s.records[0].Attempts()[0].Bindings; got == nil || len(got) != 0 {
		t.Fatal("empty binding history did not survive")
	}
	if context := s.admissions[0].comparisonContext; context == nil || len(*context) != 0 {
		t.Fatal("empty comparison context did not survive")
	}
	if s.records[0].Events()[0].ID != "new-a" || s.records[0].Events()[1].ID != "accepted-a" {
		t.Fatal("event order changed")
	}
	encoded, err := encodeSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	for _, expected := range []string{`"Params":"/wA="`, `"NormalizedRequest":""`, `"ComparisonContext":""`, `"Bindings":[]`, `"CreatedAt":"2026-01-02T03:04:05.123456789Z"`} {
		if !strings.Contains(string(encoded), expected) {
			t.Errorf("encoded snapshot missing %s", expected)
		}
	}
	roundTrip, err := decodeSnapshot(encoded)
	if err != nil || !reflect.DeepEqual(roundTrip, s) {
		t.Fatalf("second round trip changed the restored snapshot: %v", err)
	}
}

func TestSnapshotCodecRejectsInvalidStringsBeforeWrite(t *testing.T) {
	s, err := decodeSnapshot(codecFile(codecBody(codecRecordJSON, codecAdmissionJSON)))
	if err != nil {
		t.Fatal(err)
	}
	old := s.records[0]
	job := old.Job()
	job.Execution.Module = "secret-must-not-leak\xff"
	s.records[0] = domain.NewJobRecord(job, old.Attempts(), old.Events())
	data, err := encodeSnapshot(s)
	if len(data) != 0 || err == nil || strings.Contains(err.Error(), "secret-must-not-leak") {
		t.Fatalf("invalid encoding returned %d bytes or unsafe error: %v", len(data), err)
	}
}

func TestSnapshotWriterSortsTopLevelCopies(t *testing.T) {
	recordB := strings.NewReplacer("job-a", "job-b", "attempt-a", "attempt-b", "new-a", "new-b", "accepted-a", "accepted-b").Replace(codecRecordJSON)
	admissionB := strings.NewReplacer("job-a", "job-b", "000000000001", "000000000002").Replace(codecAdmissionJSON)
	s, err := decodeSnapshot(codecFile(codecBody(recordB+","+codecRecordJSON, admissionB+","+codecAdmissionJSON)))
	if err != nil {
		t.Fatal(err)
	}
	if s.records[0].Job().ID != "job-b" || s.admissions[0].jobID != "job-b" {
		t.Fatal("decoder changed non-sorted top-level order")
	}
	wire, err := encodeSnapshot(s)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeSnapshot(wire)
	if err != nil {
		t.Fatal(err)
	}
	if got.records[0].Job().ID != "job-a" || got.admissions[0].jobID != "job-a" {
		t.Fatal("writer did not sort top-level arrays")
	}
	if s.records[0].Job().ID != "job-b" || s.admissions[0].jobID != "job-b" {
		t.Fatal("writer changed the source snapshot")
	}
	wantEventIDs := []domain.EventID{"new-a", "accepted-a"}
	for index, event := range got.records[0].Events() {
		if event.ID != wantEventIDs[index] {
			t.Fatal("writer reordered the original event history")
		}
	}
}

func TestSnapshotDecodeDoesNotBorrowInputBytes(t *testing.T) {
	body := strings.Replace(codecBody(codecRecordJSON, codecAdmissionJSON), `"NormalizedRequest":""`, `"NormalizedRequest":"/wA="`, 1)
	raw := codecFile(body)
	s, err := decodeSnapshot(raw)
	if err != nil {
		t.Fatal(err)
	}
	clear(raw)
	if !slices.Equal(s.admissions[0].normalizedRequest, []byte{255, 0}) {
		t.Fatal("decoded snapshot borrowed caller input")
	}
}

func TestSnapshotCodecErrorsDoNotExposeBlobs(t *testing.T) {
	const secret = "secret-private-data"
	body := codecBody(codecRecordJSON, codecAdmissionJSON)
	for _, tc := range []struct {
		field       string
		old         string
		replacement string
		secret      string
		category    string
	}{
		{"NormalizedRequest", `"NormalizedRequest":""`, `"NormalizedRequest":"` + secret + `"`, secret, "invalid_format"},
		{"Params", `"Params":""`, `"Params":"` + secret + `"`, secret, "invalid_format"},
		{"Result", `"Termination":null`, `"Termination":{"DecidedAt":"2026-01-02T03:04:05Z","ObservedAt":null,"AgentEndedAt":null,"Result":"` + secret + `","Reason":null,"Evidence":null}`, secret, "invalid_format"},
		{"Generation", `"Generation":1`, `"Generation":9999999999999999999999999999999999`, "9999999999999999999999999999999999", "invalid_format"},
		{"Status", `"Status":"QUEUED"`, `"Status":"` + secret + `"`, secret, "invalid_snapshot"},
	} {
		t.Run(tc.field, func(t *testing.T) {
			input := strings.Replace(body, tc.old, tc.replacement, 1)
			if input == body {
				t.Fatal("fixture mutation did not apply")
			}
			checkCodecError(t, string(codecFile(input)), tc.category, tc.secret)
			_, err := decodeSnapshot(codecFile(input))
			if errors.Unwrap(err) == nil {
				t.Fatal("store error discarded its cause")
			}
		})
	}
}

func checkCodecError(t *testing.T, raw, category, secret string) {
	t.Helper()
	s, err := decodeSnapshot([]byte(raw))
	var categorized interface{ Kind() string }
	if !errors.As(err, &categorized) || categorized.Kind() != category {
		t.Fatalf("error = %v, want category %s", err, category)
	}
	if !reflect.DeepEqual(s, snapshot{}) {
		t.Fatal("decoder exposed a partial snapshot")
	}
	if secret != "" && strings.Contains(err.Error(), secret) {
		t.Fatal("decoder exposed raw input in its error")
	}
}

func codecBody(records, admissions string) string {
	body := strings.Replace(goldenSnapshotBody, `"Records":[]`, `"Records":[`+records+`]`, 1)
	return strings.Replace(body, `"Admissions":[]`, `"Admissions":[`+admissions+`]`, 1)
}

func codecFile(body string) []byte {
	return fmt.Appendf(nil, `{"snapshot":%s,"sha256":"%x"}`, body, sha256.Sum256([]byte(body)))
}
