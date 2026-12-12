//go:build linux && !android

package store

import (
	"context"
	"net"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

type approvalSyncGate struct {
	entered chan struct{}
	release func()
}

func openPausedApprovalStore(t *testing.T) (*Store, approvalSyncGate) {
	t.Helper()
	entered, proceed := make(chan struct{}), make(chan struct{})
	release := sync.OnceFunc(func() { close(proceed) })
	var pause atomic.Bool
	s := openInactiveStoreTest(t, fileOps{sync: func(file *os.File) error {
		if filepath.Base(file.Name()) == snapshotName && pause.Swap(false) {
			close(entered)
			<-proceed
		}
		return file.Sync()
	}})
	t.Cleanup(release)
	pause.Store(true)
	return s, approvalSyncGate{entered: entered, release: release}
}

func (gate approvalSyncGate) wait(t *testing.T) {
	t.Helper()
	select {
	case <-gate.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("activation did not reach file Sync")
	}
}

func startApprovalRaceServer(t *testing.T, s *Store) *localAdminServer {
	t.Helper()
	server, err := s.startLocalAdmin(context.Background(), LocalAdminOptions{
		SocketPath: adminTestPath(t), OperatorUID: uint32(os.Geteuid()),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		server.closeListener()
		if err := server.removeSocket(); err != nil {
			t.Error(err)
		}
		server.releaseSlot()
	})
	return server
}

// Accept explicitly so the test can examine the server descriptor while its
// actual management handler is blocked inside file Sync.
func connectApprovalRace(t *testing.T, server *localAdminServer) (adminTestClient, *net.UnixConn, <-chan struct{}) {
	t.Helper()
	client := connectAdminTest(t, server.path)
	peer, err := server.listener.AcceptUnix()
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		server.serveConnection(peer)
		close(done)
	}()
	t.Cleanup(func() {
		_ = peer.Close()
		waitApprovalHandler(t, done)
	})
	return client, peer, done
}

func waitApprovalHandler(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("management connection did not exit")
	}
}

func submitApprovalWithoutReading(t *testing.T, client adminTestClient, challenge ApprovalChallenge) {
	t.Helper()
	if err := client.out.Encode(adminRequest{Operation: "submit", Submission: &ApprovalSubmission{
		Challenge: challenge, Review: OperatorReview{Record: "test verified previous shutdown", History: HistoryReviewed},
	}}); err != nil {
		t.Fatal(err)
	}
}

func peekApprovalPeer(t *testing.T, peer *net.UnixConn) int {
	t.Helper()
	raw, err := peer.SyscallConn()
	if err != nil {
		t.Fatal(err)
	}
	var size int
	var readErr error
	if err := raw.Control(func(fd uintptr) {
		var data [1]byte
		size, _, readErr = syscall.Recvfrom(int(fd), data[:], syscall.MSG_PEEK|syscall.MSG_DONTWAIT)
	}); err != nil {
		t.Fatal(err)
	}
	if readErr != nil {
		t.Fatalf("inspect pending peer data: %v", readErr)
	}
	return size
}

func TestLocalAdminApprovalSocketCloseBeforeSubmit(t *testing.T) {
	s := openInactiveStoreTest(t, fileOps{})
	server := startApprovalRaceServer(t, s)
	first, _, done := connectApprovalRace(t, server)
	old := first.begin(t)
	if err := first.conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitApprovalHandler(t, done)
	second, _, _ := connectApprovalRace(t, server)
	current := second.begin(t)
	if got := submitAdminTest(t, second, old); got.Error == nil || got.Error.Kind != string(kindApprovalInvalid) {
		t.Fatalf("closed connection's nonce = %+v", got)
	}
	if s.Diagnose().Phase != "INACTIVE" {
		t.Fatal("closing a connection activated the store")
	}
	if got := submitAdminTest(t, second, current); got.Error != nil {
		t.Fatalf("live control approval = %+v", got)
	}
}

func TestLocalAdminApprovalSocketCloseDuringFileSync(t *testing.T) {
	s, gate := openPausedApprovalStore(t)
	defer gate.release()
	server := startApprovalRaceServer(t, s)
	client, peer, done := connectApprovalRace(t, server)
	submitApprovalWithoutReading(t, client, client.begin(t))
	gate.wait(t)
	if err := client.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if size := peekApprovalPeer(t, peer); size != 0 {
		t.Fatalf("server descriptor should already expose EOF, peeked %d bytes", size)
	}
	gate.release()
	waitApprovalHandler(t, done)
	if phase := s.Diagnose().Phase; phase != "INACTIVE" {
		t.Fatalf("activation consumed approval with kernel EOF already available before verification returned: %s", phase)
	}
}

func TestLocalAdminApprovalWriteShutdownWithQueuedInput(t *testing.T) {
	s, gate := openPausedApprovalStore(t)
	defer gate.release()
	server := startApprovalRaceServer(t, s)
	client, peer, done := connectApprovalRace(t, server)
	submitApprovalWithoutReading(t, client, client.begin(t))
	gate.wait(t)
	if err := client.out.Encode(adminRequest{Operation: "diagnose"}); err != nil {
		t.Fatal(err)
	}
	if err := client.conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if size := peekApprovalPeer(t, peer); size == 0 {
		t.Fatal("expected unread data ahead of EOF")
	}
	gate.release()
	if got := client.read(t); got.Error == nil || got.Error.Kind != string(kindApprovalInvalid) {
		t.Fatalf("queued input masked the peer write shutdown: %+v", got)
	}
	if got := client.read(t); got.Diagnostic == nil || got.Diagnostic.Phase != "INACTIVE" {
		t.Fatalf("queued diagnostic was lost or approval was consumed: %+v", got)
	}
	waitApprovalHandler(t, done)
}

func TestLocalAdminApprovalServerCancellationDuringFileSync(t *testing.T) {
	s, gate := openPausedApprovalStore(t)
	defer gate.release()
	server := startApprovalRaceServer(t, s)
	client, _, done := connectApprovalRace(t, server)
	submitApprovalWithoutReading(t, client, client.begin(t))
	gate.wait(t)
	server.cancel()
	gate.release()
	waitApprovalHandler(t, done)
	if phase := s.Diagnose().Phase; phase != "INACTIVE" {
		t.Fatalf("server cancellation before approval consumption left phase %s", phase)
	}
}

func TestLocalAdminApprovalResponseLossPreservesReady(t *testing.T) {
	s, gate := openPausedApprovalStore(t)
	defer gate.release()
	server := startApprovalRaceServer(t, s)
	client, _, done := connectApprovalRace(t, server)
	old := client.begin(t)
	submitApprovalWithoutReading(t, client, old)
	gate.wait(t)
	gate.release()
	// List waits for the approval's store lock and proves consumption without
	// the client ever reading its response, even if it reached the kernel queue.
	if _, _, err := s.List(); err != nil {
		t.Fatalf("live control approval was not consumed: %v", err)
	}
	if err := client.conn.Close(); err != nil {
		t.Fatal(err)
	}
	waitApprovalHandler(t, done)
	second, _, _ := connectApprovalRace(t, server)
	if got := submitAdminTest(t, second, old); got.Error == nil || got.Error.Kind != string(kindApprovalInvalid) {
		t.Fatalf("response loss made the consumed nonce reusable: %+v", got)
	}
	if _, _, err := s.List(); err != nil {
		t.Fatalf("response loss revoked approved access: %v", err)
	}
}

func TestLocalAdminApprovalSameUIDConnectionDuringFileSync(t *testing.T) {
	s, gate := openPausedApprovalStore(t)
	defer gate.release()
	server := startApprovalRaceServer(t, s)
	first, _, _ := connectApprovalRace(t, server)
	old := first.begin(t)
	submitApprovalWithoutReading(t, first, old)
	gate.wait(t)
	second, secondPeer, _ := connectApprovalRace(t, server)
	if uid, err := localAdminPeerUID(secondPeer); err != nil || uid != uint32(os.Geteuid()) {
		t.Fatalf("competing peer UID = %d, %v", uid, err)
	}
	if err := second.out.Encode(adminRequest{Operation: "begin", Purpose: ApprovalActivate}); err != nil {
		t.Fatal(err)
	}
	gate.release()
	if got := first.read(t); got.Error != nil {
		t.Fatalf("existing approval holding the store lock should finish first: %+v", got)
	}
	if got := second.read(t); got.Error == nil || got.Error.Kind != string(kindApprovalInvalid) || got.Challenge != nil {
		t.Fatalf("a later server-side replacement should not re-approve READY: %+v", got)
	}
	if got := submitAdminTest(t, second, old); got.Error == nil || got.Error.Kind != string(kindApprovalInvalid) {
		t.Fatalf("a same-UID peer reused a consumed nonce: %+v", got)
	}
	if _, _, err := s.List(); err != nil {
		t.Fatalf("later connection revoked a consumed approval: %v", err)
	}
}
