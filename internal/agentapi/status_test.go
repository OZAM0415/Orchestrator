package agentapi

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

func TestNewStatus(t *testing.T) {
	for _, tt := range []struct {
		name      string
		ready     bool
		available int
		accepting bool
		reason    StatusReason
	}{
		{"ready", true, 1, true, "READY"},
		{"busy", true, 0, false, "BUSY"},
		{"not ready", false, 1, false, "NOT_READY"},
		{"not ready before busy", false, 0, false, "NOT_READY"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			want := Status{
				AgentInstanceID: "AGENT_1.a-b", ExecutorReady: tt.ready,
				SlotsTotal: 1, SlotsAvailable: tt.available,
				Accepting: tt.accepting, Reason: tt.reason,
			}
			got, err := NewStatus(want.AgentInstanceID, tt.ready, tt.available)
			if err != nil || got != want {
				t.Fatalf("NewStatus = %+v, %v, want %+v", got, err, want)
			}
			if err := want.Validate(); err != nil {
				t.Fatalf("Validate: %v", err)
			}
			for _, reason := range []StatusReason{"READY", "BUSY", "NOT_READY", "private-value"} {
				for _, accepting := range []bool{false, true} {
					mismatch := want
					mismatch.Reason, mismatch.Accepting = reason, accepting
					if mismatch != want && mismatch.Validate() == nil {
						t.Errorf("accepted inconsistent status %+v", mismatch)
					}
				}
			}
			data, err := json.Marshal(got)
			if err != nil {
				t.Fatal(err)
			}
			decoded, err := DecodeStatus(data)
			if err != nil || decoded != want {
				t.Errorf("round trip %s = %+v, %v, want %+v", data, decoded, err, want)
			}
		})
	}
}

func TestInvalidStatusInputs(t *testing.T) {
	for _, id := range []domain.AgentInstanceID{"", " ", " agent", "agent\n", "a/b", "a:b", "에이전트", "private-value\x00"} {
		if _, err := NewStatus(id, true, 1); err == nil || strings.Contains(err.Error(), "private-value") {
			t.Errorf("NewStatus(%q) error = %v", id, err)
		}
	}
	for _, slots := range []int{-1, 2} {
		if _, err := NewStatus("agent", false, slots); err == nil {
			t.Errorf("accepted slots_available = %d", slots)
		}
	}
}

const notReadyJSON = `{"agent_instance_id":"agent-example-01","executor_ready":false,"slots_total":1,"slots_available":0,"accepting":false,"reason":"NOT_READY"}`

func TestDecodeStatusPreservesJSONCause(t *testing.T) {
	_, err := DecodeStatus([]byte("{"))
	var syntaxError *json.SyntaxError
	if !errors.As(err, &syntaxError) {
		t.Error("lost JSON syntax error")
	}
	_, err = DecodeStatus([]byte(`{"slots_total":987654321987654321987654321}`))
	var typeError *json.UnmarshalTypeError
	if !errors.As(err, &typeError) || strings.Contains(err.Error(), "987654321") {
		t.Error("expected a redacted JSON type error with its cause")
	}
}

func TestDecodeStatusAllowsExtensions(t *testing.T) {
	data := strings.TrimSuffix(notReadyJSON, "}") + `,"extra":[null,{"reason":1e999},{"reason":false}],"nested":{"accepting":true}}`
	want := Status{AgentInstanceID: "agent-example-01", SlotsTotal: 1, Reason: ReasonNotReady}
	if got, err := DecodeStatus([]byte(data + "\n")); err != nil || got != want {
		t.Fatalf("DecodeStatus = %+v, %v, want %+v", got, err, want)
	}
}

func TestDecodeStatusRequiresExactFields(t *testing.T) {
	for _, field := range strings.Split(strings.Trim(notReadyJSON, "{}"), ",") {
		key, value, _ := strings.Cut(field, ":")
		alias := strings.ToUpper(key) + ":" + value
		for name, replacement := range map[string]string{
			"missing":    `"other":true`,
			"null":       key + ":null",
			"wrong type": key + ":{}",
			"case":       alias,
			"duplicate":  field + "," + field,
			"alias":      field + "," + alias,
		} {
			t.Run(name+"/"+strings.Trim(key, `"`), func(t *testing.T) {
				assertInvalidStatus(t, strings.Replace(notReadyJSON, field, replacement, 1))
			})
		}
	}
}

func TestDecodeStatusRejectsMalformedResponses(t *testing.T) {
	withExtra := func(field string) string { return strings.TrimSuffix(notReadyJSON, "}") + "," + field + "}" }
	replace := func(old, replacement string) string { return strings.Replace(notReadyJSON, old, replacement, 1) }
	for name, data := range map[string]string{
		"empty":                     "",
		"null":                      "null",
		"array":                     "[" + notReadyJSON + "]",
		"truncated":                 strings.TrimSuffix(notReadyJSON, "}"),
		"trailing data":             notReadyJSON + "x",
		"second value":              notReadyJSON + "{}",
		"invalid UTF8 in extension": withExtra("\"extra\":\"\xff\""),
		"escaped duplicate":         withExtra(`"rea\u0073on":"NOT_READY"`),
		"extension duplicate":       withExtra(`"private-value":1,"private-value":2`),
		"nested duplicate":          withExtra(`"extra":[{"n":{"a":1,"\u0061":null}}]`),
		"invalid ID":                replace("agent-example-01", "private-value/agent"),
		"unknown reason":            replace("NOT_READY", "private-value"),
		"inconsistent reason":       replace("NOT_READY", "BUSY"),
		"inconsistent accepting":    replace(`"accepting":false`, `"accepting":true`),
		"zero total":                replace(`"slots_total":1`, `"slots_total":0`),
		"multiple slots":            replace(`"slots_total":1`, `"slots_total":2`),
		"excess available":          replace(`"slots_available":0`, `"slots_available":2`),
		"fraction":                  replace(`"slots_available":0`, `"slots_available":0.5`),
		"quoted bool":               replace("false", `"false"`),
	} {
		t.Run(name, func(t *testing.T) { assertInvalidStatus(t, data) })
	}
}

func assertInvalidStatus(t *testing.T, data string) {
	t.Helper()
	got, err := DecodeStatus([]byte(data))
	if err == nil || got != (Status{}) || strings.Contains(err.Error(), "private-value") {
		t.Errorf("DecodeStatus = %+v, %v, want zero status and safe error", got, err)
	}
}
