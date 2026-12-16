package agent

import (
	"regexp"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/agentapi"
)

type testSource struct {
	availability Availability
	reads        atomic.Int32
}

func (s *testSource) Snapshot() Availability {
	s.reads.Add(1)
	return s.availability
}

func newTestProvider(t *testing.T, source AvailabilitySource) *StatusProvider {
	t.Helper()
	p, err := NewStatusProvider(source)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDisconnectedAgentStatusAndInstanceLifetime(t *testing.T) {
	p := newTestProvider(t, nil)
	first, err := p.Status()
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`^agent-[0-9a-f]{32}$`).MatchString(string(first.AgentInstanceID)) {
		t.Fatalf("unexpected instance ID %q", first.AgentInstanceID)
	}
	want := agentapi.Status{AgentInstanceID: first.AgentInstanceID, SlotsTotal: 1, SlotsAvailable: 1, Reason: "NOT_READY"}
	if first != want {
		t.Fatalf("disconnected status = %+v, want %+v", first, want)
	}
	if next, err := p.Status(); err != nil || next != first {
		t.Fatalf("second status = %+v, %v, want unchanged status", next, err)
	}
	restarted, err := newTestProvider(t, nil).Status()
	if err != nil || restarted.AgentInstanceID == "" || restarted.AgentInstanceID == first.AgentInstanceID {
		t.Fatalf("expected a fresh instance ID after restart, got %+v, %v", restarted, err)
	}
}

func TestStatusTracksAvailability(t *testing.T) {
	source := &testSource{}
	p := newTestProvider(t, source)
	for _, tt := range []struct {
		ready     bool
		available int
		accepting bool
		reason    agentapi.StatusReason
	}{
		{true, 1, true, "READY"},
		{true, 0, false, "BUSY"},
		{false, 0, false, "NOT_READY"},
		{false, 1, false, "NOT_READY"},
	} {
		source.availability = Availability{ExecutorReady: tt.ready, SlotsAvailable: tt.available}
		got, err := p.Status()
		if err != nil || got.ExecutorReady != tt.ready || got.SlotsTotal != 1 || got.SlotsAvailable != tt.available ||
			got.Accepting != tt.accepting || got.Reason != tt.reason {
			t.Errorf("status for %+v = %+v, %v", tt, got, err)
		}
	}
}

func TestConcurrentStatusReadsSampleOnceWithoutReserving(t *testing.T) {
	source := &testSource{availability: Availability{ExecutorReady: true, SlotsAvailable: 1}}
	p := newTestProvider(t, source)
	first, err := p.Status()
	if err != nil {
		t.Fatal(err)
	}
	const readers = 64
	var wg sync.WaitGroup
	for range readers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, err := p.Status()
			if err != nil || got != first || !got.Accepting || got.SlotsAvailable != 1 {
				t.Errorf("concurrent status = %+v, %v, want one available slot", got, err)
			}
		}()
	}
	wg.Wait()
	if reads := source.reads.Load(); reads != readers+1 {
		t.Errorf("got %d snapshots for %d status reads", reads, readers+1)
	}
}
