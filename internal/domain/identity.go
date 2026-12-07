// Package domain defines the core identifiers and states for Orchestrator.
package domain

// JobID identifies a Job.
type JobID string

// AttemptID identifies an Attempt.
type AttemptID string

// EventID identifies an Event.
type EventID string

// AgentInstanceID identifies a running Agent instance.
type AgentInstanceID string

// IsValid reports whether the identifier is nonempty.
func (id JobID) IsValid() bool {
	return id != ""
}

// IsValid reports whether the identifier is nonempty.
func (id AttemptID) IsValid() bool {
	return id != ""
}

// IsValid reports whether the identifier is nonempty.
func (id EventID) IsValid() bool {
	return id != ""
}

// IsValid reports whether the identifier is nonempty.
func (id AgentInstanceID) IsValid() bool {
	return id != ""
}

// Generation identifies an Attempt's position in its Job's sequence of attempts.
type Generation int64

// InitialGeneration is the first Attempt's generation within a Job.
const InitialGeneration Generation = 1

// IsValid reports whether g is in the positive int64 range.
func (g Generation) IsValid() bool {
	return g >= InitialGeneration
}
