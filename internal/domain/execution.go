package domain

import "time"

// Payload holds an immutable, opaque value defined by a module contract.
type Payload string

// ExecutionSpec holds the execution inputs shared by all attempts of a job.
type ExecutionSpec struct {
	Module        string
	ModuleVersion string
	Backend       string
	Params        Payload
	Timeout       time.Duration // Starts when the Agent reserves a slot and accepts the attempt.
}

// RetryPolicy captures the Manager's policy for a job at admission.
type RetryPolicy struct {
	MaxAttempts int64 // Includes the initial attempt.
	Delay       time.Duration
	Version     string // Identifies the failure classification and retry semantics.
}
