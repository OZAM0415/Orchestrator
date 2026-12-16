// Package agentapi defines the Manager–Agent HTTP contract.
package agentapi

import (
	"bytes"
	"encoding/json"
	"errors"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

// Status is an Agent's point-in-time capacity observation.
type Status struct {
	AgentInstanceID domain.AgentInstanceID `json:"agent_instance_id"`
	ExecutorReady   bool                   `json:"executor_ready"`
	SlotsTotal      int                    `json:"slots_total"`
	SlotsAvailable  int                    `json:"slots_available"`
	Accepting       bool                   `json:"accepting"`
	Reason          StatusReason           `json:"reason"`
}

// StatusReason explains whether the Agent can accept a new attempt.
type StatusReason string

const (
	ReasonReady    StatusReason = "READY"
	ReasonNotReady StatusReason = "NOT_READY"
	ReasonBusy     StatusReason = "BUSY"
)

// Agent IDs are opaque on the wire, independent of how an Agent issues them.
var instanceIDPattern = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

// NewStatus derives the single-slot Agent's admission status.
func NewStatus(id domain.AgentInstanceID, ready bool, available int) (Status, error) {
	if !instanceIDPattern.MatchString(string(id)) {
		return Status{}, errors.New("invalid agent instance ID")
	}
	if available < 0 || available > 1 {
		return Status{}, errors.New("invalid available slot count")
	}

	reason := ReasonReady
	switch {
	case !ready:
		reason = ReasonNotReady
	case available == 0:
		reason = ReasonBusy
	}
	return Status{
		AgentInstanceID: id, ExecutorReady: ready,
		SlotsTotal: 1, SlotsAvailable: available,
		Accepting: reason == ReasonReady, Reason: reason,
	}, nil
}

// Validate checks the reported capacity and admission decision together.
func (s Status) Validate() error {
	expected, err := NewStatus(s.AgentInstanceID, s.ExecutorReady, s.SlotsAvailable)
	if err != nil {
		return err
	}
	if s != expected {
		return errors.New("inconsistent agent status")
	}
	return nil
}

// JSON errors can contain upstream values. Keep the cause for errors.As.
type statusJSONError struct{ cause error }

func (e *statusJSONError) Error() string { return "invalid agent status JSON" }
func (e *statusJSONError) Unwrap() error { return e.cause }

// DecodeStatus accepts extension fields but requires an unambiguous status.
func DecodeStatus(data []byte) (Status, error) {
	var s Status
	if !utf8.Valid(data) {
		return Status{}, errors.New("invalid UTF-8 in agent status")
	}
	if err := json.Unmarshal(data, &s); err != nil {
		return Status{}, &statusJSONError{cause: err}
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	root, err := dec.Token()
	required := []string{"agent_instance_id", "executor_ready", "slots_total", "slots_available", "accepting", "reason"}
	if err != nil || root != json.Delim('{') || !validFields(dec, root, required) {
		return Status{}, errors.New("invalid agent status fields")
	}
	if err := s.Validate(); err != nil {
		return Status{}, err
	}
	return s, nil
}

// Unmarshal already checked syntax and types, but accepts duplicate keys,
// case aliases and nulls. Only the root object has required fields.
func validFields(dec *json.Decoder, token json.Token, required []string) bool {
	delim, nested := token.(json.Delim)
	if !nested {
		return true
	}
	seen := make(map[string]bool)
	for dec.More() {
		var key string
		if delim == '{' {
			name, err := dec.Token()
			var ok bool
			key, ok = name.(string)
			if err != nil || !ok || seen[key] {
				return false
			}
			seen[key] = true
		}
		value, err := dec.Token()
		if err != nil {
			return false
		}
		for _, field := range required {
			if strings.EqualFold(key, field) && (field != key || value == nil) {
				return false
			}
		}
		if !validFields(dec, value, nil) {
			return false
		}
	}
	for _, field := range required {
		if !seen[field] {
			return false
		}
	}
	_, err := dec.Token()
	return err == nil
}
