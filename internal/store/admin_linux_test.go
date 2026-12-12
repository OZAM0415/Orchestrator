//go:build linux && !android

package store

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

func adminTestPath(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "orch54-admin-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "store.sock")
}

func startAdminTestServer(t *testing.T, s *Store, options LocalAdminOptions) (context.CancelFunc, <-chan error) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	server, err := s.startLocalAdmin(ctx, options)
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- server.serve()
		close(done)
	}()
	t.Cleanup(func() {
		cancel()
		waitAdminTestServer(t, done)
	})
	return cancel, done
}

func waitAdminTestServer(t *testing.T, done <-chan error) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("local management server did not stop")
	}
}

type adminTestClient struct {
	conn *net.UnixConn
	in   *bufio.Reader
	out  *json.Encoder
}

func connectAdminTest(t *testing.T, path string) adminTestClient {
	t.Helper()
	conn, err := net.DialUnix("unix", nil, &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.SetDeadline(time.Now().Add(3 * time.Second)); err != nil {
		conn.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return adminTestClient{conn, bufio.NewReader(conn), json.NewEncoder(conn)}
}

func (c adminTestClient) read(t *testing.T) adminResponse {
	t.Helper()
	line, err := c.in.ReadBytes('\n')
	if err != nil {
		t.Fatal(err)
	}
	var result adminResponse
	if err := json.Unmarshal(line, &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func (c adminTestClient) send(t *testing.T, request adminRequest) adminResponse {
	t.Helper()
	if err := c.out.Encode(request); err != nil {
		t.Fatal(err)
	}
	return c.read(t)
}

func (c adminTestClient) begin(t *testing.T) ApprovalChallenge {
	t.Helper()
	got := c.send(t, adminRequest{Operation: "begin", Purpose: ApprovalActivate})
	if got.Error != nil || got.Challenge == nil {
		t.Fatalf("begin returned %+v", got)
	}
	return *got.Challenge
}

func submitAdminTest(t *testing.T, c adminTestClient, challenge ApprovalChallenge) adminResponse {
	t.Helper()
	return c.send(t, adminRequest{Operation: "submit", Submission: &ApprovalSubmission{
		Challenge: challenge, Review: OperatorReview{Record: "test verified previous shutdown", History: HistoryReviewed},
	}})
}

func TestLocalAdminPeerCredentialAndConnectionApproval(t *testing.T) {
	s, err := Open(createFilesystemFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	path := adminTestPath(t)

	// Compare the real peer UID against an intentionally different policy.
	deniedOptions := LocalAdminOptions{SocketPath: path, OperatorUID: uint32(os.Geteuid()) ^ 1}
	stop, done := startAdminTestServer(t, s, deniedOptions)
	unauthorized := connectAdminTest(t, path).read(t)
	if unauthorized.Error == nil || unauthorized.Error.Kind != string(kindAdminUnauthorized) ||
		unauthorized.Diagnostic != nil || unauthorized.Challenge != nil {
		t.Fatalf("unauthorized connection received %+v", unauthorized)
	}
	stop()
	waitAdminTestServer(t, done)

	_, _ = startAdminTestServer(t, s, LocalAdminOptions{SocketPath: path, OperatorUID: uint32(os.Geteuid())})
	first := connectAdminTest(t, path)
	firstChallenge := first.begin(t)
	second := connectAdminTest(t, path)
	secondChallenge := second.begin(t)
	if firstChallenge.Nonce == secondChallenge.Nonce {
		t.Fatal("the replacement connection reused a nonce")
	}
	if got := submitAdminTest(t, second, firstChallenge); got.Error == nil {
		t.Fatalf("another connection's challenge was accepted: %+v", got)
	}
	if got := submitAdminTest(t, first, firstChallenge); got.Error == nil {
		t.Fatalf("the replaced connection completed a challenge: %+v", got)
	}
	if got := submitAdminTest(t, second, secondChallenge); got.Error != nil {
		t.Fatalf("the current connection could not complete activation: %+v", got)
	}
	if _, _, err := s.List(); err != nil {
		t.Fatalf("valid local approval did not enable authoritative access: %v", err)
	}
	if got := submitAdminTest(t, second, secondChallenge); got.Error == nil {
		t.Fatalf("the consumed challenge was accepted: %+v", got)
	}
	if err := second.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.List(); err != nil {
		t.Fatalf("disconnect revoked an already consumed approval: %v", err)
	}
}

func TestLocalAdminPreservesExistingAndReplacedSocketPaths(t *testing.T) {
	s, err := Open(createFilesystemFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	path := adminTestPath(t)
	o := LocalAdminOptions{SocketPath: path, OperatorUID: uint32(os.Geteuid())}
	t.Run("regular file", func(t *testing.T) {
		if err := os.WriteFile(path, []byte("retain"), 0600); err != nil {
			t.Fatal(err)
		}
		_, err := s.startLocalAdmin(context.Background(), o)
		requireFilesystemError(t, err, string(kindAlreadyExists), nil)
		contents := readFilesystemFixture(t, path)
		if string(contents) != "retain" {
			t.Fatal("starting management replaced the existing regular file")
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("symbolic link", func(t *testing.T) {
		const target = "retain"
		if err := os.Symlink(target, path); err != nil {
			t.Fatal(err)
		}
		_, err := s.startLocalAdmin(context.Background(), o)
		requireFilesystemError(t, err, string(kindAlreadyExists), nil)
		if got, err := os.Readlink(path); err != nil || got != target {
			t.Fatalf("starting management replaced the symlink: %q, %v", got, err)
		}
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("another socket", func(t *testing.T) {
		other, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
		if err != nil {
			t.Fatal(err)
		}
		defer other.Close()
		before, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		_, err = s.startLocalAdmin(context.Background(), o)
		requireFilesystemError(t, err, string(kindAlreadyExists), nil)
		after, err := os.Lstat(path)
		if err != nil || !os.SameFile(before, after) {
			t.Fatalf("starting management removed a separate listener: %v", err)
		}
	})

	if _, err := s.startLocalAdmin(context.Background(), LocalAdminOptions{SocketPath: filepath.Join(s.path, "admin.sock")}); err == nil {
		t.Fatal("management socket was permitted inside the state directory")
	}
	stop, done := startAdminTestServer(t, s, o)
	alternate := LocalAdminOptions{SocketPath: adminTestPath(t), OperatorUID: o.OperatorUID}
	if _, err := s.startLocalAdmin(context.Background(), alternate); err == nil {
		t.Fatal("a second server ran for the same store")
	}
	if err := os.Rename(path, path+".original"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("replacement"), 0600); err != nil {
		t.Fatal(err)
	}
	stop()
	waitAdminTestServer(t, done)
	if got := readFilesystemFixture(t, path); string(got) != "replacement" {
		t.Fatal("management stopped without preserving a replacement at its old path")
	}
}

func TestLocalAdminRejectsMalformedRequestsAndCloseEndsManagement(t *testing.T) {
	s, err := Open(createFilesystemFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	path := adminTestPath(t)
	_, done := startAdminTestServer(t, s, LocalAdminOptions{SocketPath: path, OperatorUID: uint32(os.Geteuid())})

	for _, bad := range []string{
		`{"operation":"diagnose","uid":9000}`,
		`{"operation":"diagnose","operation":"begin"}`,
		`{"operation":"begin","purpose":true}`,
		`{"operation":"diagnose"} {"operation":"diagnose"}`,
		strings.Repeat("X", localAdminMaxFrame+1),
	} {
		c := connectAdminTest(t, path)
		if _, err := c.conn.Write([]byte(bad + "\n")); err != nil {
			t.Fatal(err)
		}
		got := c.read(t)
		if got.Error == nil || got.Error.Kind != string(kindAdminProtocol) || got.Challenge != nil {
			t.Fatalf("malformed input received %+v", got)
		}
		_ = c.conn.Close()
	}

	client := connectAdminTest(t, path)
	_ = client.begin(t)
	closeDone := make(chan error, 1)
	go func() { closeDone <- s.Close() }()
	select {
	case err := <-closeDone:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("Store.Close waited for a stalled management client")
	}
	waitAdminTestServer(t, done)
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("server did not remove its own socket: %v", err)
	}
}

func TestLocalAdminDisconnectAndShutdownInvalidateOnlyPendingApproval(t *testing.T) {
	s, err := Open(createFilesystemFixture(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	options := LocalAdminOptions{SocketPath: adminTestPath(t), OperatorUID: uint32(os.Geteuid())}
	stop, done := startAdminTestServer(t, s, options)
	client := connectAdminTest(t, options.SocketPath)
	_ = client.begin(t)
	if err := client.conn.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	if _, err := client.in.ReadByte(); !errors.Is(err, io.EOF) {
		t.Fatalf("management peer did not close after EOF: %v", err)
	}
	s.mu.Lock()
	pending := s.challenge
	s.mu.Unlock()
	if pending != nil {
		t.Fatal("disconnect left its pending approval valid")
	}

	client = connectAdminTest(t, options.SocketPath)
	stale := client.begin(t)
	stop()
	waitAdminTestServer(t, done)
	s.mu.Lock()
	pending = s.challenge
	s.mu.Unlock()
	if pending != nil {
		t.Fatal("server shutdown left a pending approval valid")
	}

	stop, done = startAdminTestServer(t, s, options)
	client = connectAdminTest(t, options.SocketPath)
	if got := submitAdminTest(t, client, stale); got.Error == nil {
		t.Fatalf("new server accepted a prior pending approval: %+v", got)
	}
	if got := submitAdminTest(t, client, client.begin(t)); got.Error != nil {
		t.Fatalf("valid approval failed: %+v", got)
	}
	stop()
	waitAdminTestServer(t, done)
	if _, _, err := s.List(); err != nil {
		t.Fatalf("server shutdown revoked a consumed approval: %v", err)
	}
}

func TestLocalAdminRecoversWithoutActivating(t *testing.T) {
	s := openCommitFixture(t, commitTestSnapshot(t, 0), fileOps{})
	pending := interruptCommitForRecovery(t, s, true, syscall.EINTR)
	path := adminTestPath(t)
	startAdminTestServer(t, s, LocalAdminOptions{SocketPath: path, OperatorUID: uint32(os.Geteuid())})
	client := connectAdminTest(t, path)
	start := client.send(t, adminRequest{Operation: "begin", Purpose: ApprovalRecover})
	if start.Error != nil || start.Challenge == nil || start.Challenge.Target != snapshotTarget(pending.candidate) {
		t.Fatalf("recovery challenge = %+v", start)
	}
	done := submitAdminTest(t, client, *start.Challenge)
	if done.Error != nil || done.Resolution == nil || done.Resolution.Outcome != ResolutionConfirmed ||
		done.Resolution.Receipt == nil || done.Resolution.Receipt.ResultRevision != 1 {
		t.Fatalf("recovery result = %+v", done)
	}
	if _, _, err := s.List(); !hasCommitErrorKind(err, kindStoreNotReady) {
		t.Fatalf("recovery gave authoritative access = %v", err)
	}
	if got := submitAdminTest(t, client, client.begin(t)); got.Error != nil {
		t.Fatalf("fresh approval after local recovery = %+v", got)
	}
	if version, _, err := s.List(); err != nil || version.Revision != 1 {
		t.Fatalf("new authoritative version = %+v, %v", version, err)
	}
}
