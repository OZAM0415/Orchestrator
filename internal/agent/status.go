// Package agent serves the Agent's health and execution status.
package agent

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
	"github.com/OZAM0415/Orchestrator/internal/domain"
)

// Availability captures executor readiness and free slots at the same instant.
type Availability struct {
	ExecutorReady  bool
	SlotsAvailable int
}

// AvailabilitySource must support concurrent snapshots without reserving slots.
type AvailabilitySource interface {
	Snapshot() Availability
}

// StatusProvider identifies a single running Agent instance.
type StatusProvider struct {
	id     domain.AgentInstanceID
	source AvailabilitySource
}

// NewStatusProvider creates a fresh identity at startup. A nil source means
// the executor is disconnected and the single slot is unused.
func NewStatusProvider(source AvailabilitySource) (*StatusProvider, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return nil, fmt.Errorf("generate agent instance ID: %w", err)
	}
	id := domain.AgentInstanceID("agent-" + hex.EncodeToString(entropy[:]))
	return &StatusProvider{id: id, source: source}, nil
}

// Status reports current capacity without reserving a slot.
func (p *StatusProvider) Status() (agentapi.Status, error) {
	if p == nil {
		return agentapi.Status{}, errors.New("missing agent status provider")
	}
	availability := Availability{SlotsAvailable: 1}
	if p.source != nil {
		availability = p.source.Snapshot()
	}
	return agentapi.NewStatus(p.id, availability.ExecutorReady, availability.SlotsAvailable)
}
