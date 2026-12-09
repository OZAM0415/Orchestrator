package domain

import (
	"fmt"
	"math"
	"time"
)

// AttemptRef identifies an attempt and its generation within a job.
type AttemptRef struct {
	JobID      JobID
	AttemptID  AttemptID
	Generation Generation
}

// AttemptBindingRef identifies a particular target binding within an attempt.
type AttemptBindingRef struct {
	AttemptRef
	BindingRevision BindingRevision
	AgentInstanceID AgentInstanceID
}

// AttemptReselectionProof binds a verified non-dispatch fact to the binding
// for which prior send authority and delayed delivery were ruled out.
type AttemptReselectionProof struct {
	Target AttemptBindingRef
	Fact   TerminationFact
}

// RedispatchAssessment describes a verified replay of the immutable request to
// the original instance. SafeToReplay requires intact execution and deduplication
// records and no known admission, execution result, or start block.
type RedispatchAssessment struct {
	Target       AttemptBindingRef
	Execution    ExecutionSpec
	SafeToReplay bool
}

// PlanAttemptIntent returns a detached candidate with the first binding.
// Authorization to send the request is recorded by a separate command.
func (r JobRecord) PlanAttemptIntent(ref AttemptRef, target AgentInstanceID, at time.Time) (Attempt, error) {
	confirmed, err := r.attemptForStart(ref)
	if err != nil {
		return Attempt{}, err
	}
	if !allowsAttemptTransition(confirmed.Status, AttemptStarting) {
		return Attempt{}, invalid("INV-06", "CurrentAttempt.Status", "initial binding requires a created attempt")
	}
	if !target.IsValid() {
		return Attempt{}, invalid("INV-01", "Target", "agent instance ID must be nonempty")
	}
	if at.IsZero() {
		return Attempt{}, invalid("INV-13", "At", "is required when planning execution intent")
	}

	candidate := confirmed.clone()
	candidate.Status = AttemptStarting
	candidate.UpdatedAt = at
	candidate.Bindings = []AttemptBinding{{Revision: 1, AgentInstanceID: target, IntentRecordedAt: at}}
	if err := candidate.Validate(); err != nil {
		return Attempt{}, fmt.Errorf("candidate attempt: %w", err)
	}
	return candidate, nil
}

// PlanAttemptReselection appends a binding without changing the attempt identity.
// The proof must have been verified for ref, including absence of prior send
// authority and delayed delivery. The original binding remains in the history.
func (r JobRecord) PlanAttemptReselection(ref AttemptBindingRef, newTarget AgentInstanceID, proof AttemptReselectionProof, at time.Time) (Attempt, error) {
	confirmed, binding, err := r.attemptBindingForStart(ref)
	if err != nil {
		return Attempt{}, err
	}
	if !newTarget.IsValid() {
		return Attempt{}, invalid("INV-01", "NewTarget", "agent instance ID must be nonempty")
	}
	if proof.Target != ref {
		return Attempt{}, invalid("INV-17", "Proof.Target", "must match the current attempt binding")
	}
	if binding.DispatchAuthorizedAt != nil || proof.Fact.Kind != TerminationFactNeverDispatched {
		return Attempt{}, invalid("INV-17", "Proof", "reselection requires confirmed non-dispatch and no prior dispatch authorization")
	}
	if err := proof.Fact.validate(binding); err != nil {
		return Attempt{}, fmt.Errorf("reselection proof: %w", err)
	}
	if binding.Revision == math.MaxUint64 {
		return Attempt{}, invalid("INV-11", "CurrentBinding.Revision", "the binding revision range is exhausted")
	}
	if at.IsZero() {
		return Attempt{}, invalid("INV-13", "At", "is required when planning binding reselection")
	}

	candidate := confirmed.clone()
	candidate.UpdatedAt = at
	candidate.Bindings = append(candidate.Bindings, AttemptBinding{
		Revision: binding.Revision + 1, AgentInstanceID: newTarget, IntentRecordedAt: at,
	})
	if err := candidate.Validate(); err != nil {
		return Attempt{}, fmt.Errorf("candidate attempt: %w", err)
	}
	return candidate, nil
}

// PlanAttemptDispatchAuthorization proposes the first authorization for ref.
// A repeated approval returns a detached snapshot and changed=false. Sending
// requires confirmation of the stored authorization and a fresh guard check.
func (r JobRecord) PlanAttemptDispatchAuthorization(ref AttemptBindingRef, at time.Time) (Attempt, bool, error) {
	confirmed, binding, err := r.attemptBindingForStart(ref)
	if err != nil {
		return Attempt{}, false, err
	}
	if binding.DispatchAuthorizedAt != nil {
		return confirmed.clone(), false, nil
	}
	if at.IsZero() {
		return Attempt{}, false, invalid("INV-13", "At", "is required when planning dispatch authorization")
	}

	candidate := confirmed.clone()
	candidate.UpdatedAt = at
	candidate.Bindings[len(candidate.Bindings)-1].DispatchAuthorizedAt = &at
	if err := candidate.Validate(); err != nil {
		return Attempt{}, false, fmt.Errorf("candidate attempt: %w", err)
	}
	return candidate, true, nil
}

// CheckAttemptRedispatch checks the domain prerequisites for another send.
// The caller is responsible for verifying the assessment and using the latest
// confirmed snapshot before sending.
func (r JobRecord) CheckAttemptRedispatch(ref AttemptBindingRef, assessment RedispatchAssessment) error {
	_, binding, err := r.attemptBindingForStart(ref)
	if err != nil {
		return err
	}
	if binding.DispatchAuthorizedAt == nil {
		return invalid("INV-17", "CurrentBinding.DispatchAuthorizedAt", "redispatch requires a recorded dispatch authorization")
	}
	if assessment.Target != ref || assessment.Execution != r.job.Execution || !assessment.SafeToReplay {
		return invalid("INV-17", "RedispatchAssessment", "must verify replay of the fixed request to the current binding")
	}
	return nil
}

func (r JobRecord) attemptForStart(ref AttemptRef) (*Attempt, error) {
	if err := r.Validate(); err != nil {
		return nil, fmt.Errorf("confirmed record: %w", err)
	}
	if r.job.ID != ref.JobID {
		return nil, invalid("INV-02", "Job.ID", "must match the requested job")
	}
	return r.startEligibleAttempt(ref.AttemptID, ref.Generation)
}

func (r JobRecord) attemptBindingForStart(ref AttemptBindingRef) (*Attempt, *AttemptBinding, error) {
	current, err := r.attemptForStart(ref.AttemptRef)
	if err != nil {
		return nil, nil, err
	}
	if current.Status != AttemptStarting {
		return nil, nil, invalid("INV-17", "CurrentAttempt.Status", "dispatch requires a starting attempt")
	}
	binding := &current.Bindings[len(current.Bindings)-1]
	if binding.Revision != ref.BindingRevision || binding.AgentInstanceID != ref.AgentInstanceID {
		return nil, nil, invalid("INV-17", "CurrentBinding", "must match the requested revision and agent instance")
	}
	return current, binding, nil
}

func allowsAttemptTransition(from, to AttemptStatus) bool {
	switch from {
	case AttemptCreated:
		return to == AttemptStarting || to == AttemptCancelled
	case AttemptStarting:
		return to == AttemptRunning || to.IsTerminal()
	case AttemptRunning:
		return to.IsTerminal()
	default:
		return false
	}
}
