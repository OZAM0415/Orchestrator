//go:build linux && !android

package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"
)

const (
	localAdminMaxFrame     = 16 * 1024
	localAdminMaxClients   = 8
	localAdminSessionLimit = 5 * time.Minute
)

type adminRequest struct {
	Operation  string              `json:"operation"`
	Purpose    ApprovalPurpose     `json:"purpose,omitempty"`
	Submission *ApprovalSubmission `json:"submission,omitempty"`
}

type adminResponse struct {
	Challenge  *ApprovalChallenge  `json:"challenge,omitempty"`
	Diagnostic *StoreDiagnostic    `json:"diagnostic,omitempty"`
	Resolution *CommitResolution   `json:"resolution,omitempty"`
	Error      *adminResponseError `json:"error,omitempty"`
}

type adminResponseError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

type localAdminServer struct {
	store    *Store
	ctx      context.Context
	cancel   context.CancelFunc
	listener *net.UnixListener
	path     string
	socket   os.FileInfo
	uid      uint32
}

// ServeLocalAdmin serves a restricted local management protocol while this
// Store owns the state lock. It stops when ctx is canceled or the Store closes.
func (s *Store) ServeLocalAdmin(ctx context.Context, options LocalAdminOptions) error {
	server, err := s.startLocalAdmin(ctx, options)
	if err != nil {
		if ctx != nil && ctx.Err() != nil && errors.Is(err, ctx.Err()) {
			return nil
		}
		return err
	}
	return server.serve()
}

func (s *Store) startLocalAdmin(ctx context.Context, options LocalAdminOptions) (*localAdminServer, error) {
	if s == nil {
		return nil, failure(kindStoreClosed, "start local management", nil)
	}
	if ctx == nil {
		return nil, failure(kindInvalidCommand, "start local management without context", nil)
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	s.mu.Lock()
	if err := s.checkOwnershipLocked(); err != nil {
		s.mu.Unlock()
		return nil, err
	}
	if s.adminCancel != nil {
		s.mu.Unlock()
		return nil, failure(kindAdminRunning, "start local management", nil)
	}
	serverCtx, cancel := context.WithCancel(ctx)
	s.adminCancel = cancel
	stateDir := s.path
	s.mu.Unlock()

	server := &localAdminServer{store: s, ctx: serverCtx, cancel: cancel, uid: options.OperatorUID}
	if err := server.listen(options.SocketPath, stateDir); err != nil {
		server.releaseSlot()
		return nil, err
	}
	return server, nil
}

func (a *localAdminServer) listen(path, stateDir string) error {
	if !filepath.IsAbs(path) {
		return failure(kindInvalidFile, "local management requires an absolute pathname", nil)
	}
	path = filepath.Clean(path)
	parent := filepath.Dir(path)
	info, err := os.Lstat(parent)
	if err != nil {
		return fileFailure("inspect local management directory", err)
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || !info.IsDir() || info.Mode()&permissionBits != storeDirMode || stat.Uid != uint32(os.Geteuid()) {
		return failure(kindInvalidFile, "local management requires a private directory owned by the process", nil)
	}
	resolvedParent, err := filepath.EvalSymlinks(parent)
	if err != nil {
		return fileFailure("resolve local management directory", err)
	}
	resolvedState, err := filepath.EvalSymlinks(stateDir)
	if err != nil {
		return fileFailure("resolve state directory for local management", err)
	}
	relative, err := filepath.Rel(resolvedState, resolvedParent)
	if err != nil {
		return fileFailure("compare local management and state directories", err)
	}
	if relative != ".." && !strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return failure(kindInvalidFile, "local management directory must be outside the state directory", nil)
	}

	// Use the verified directory's resolved spelling. Leave any existing
	// final path, including a symlink or an old listener socket, intact.
	a.path = filepath.Join(resolvedParent, filepath.Base(path))
	if _, err := os.Lstat(a.path); err == nil {
		return failure(kindAlreadyExists, "inspect local management socket pathname", os.ErrExist)
	} else if !errors.Is(err, os.ErrNotExist) {
		return fileFailure("inspect local management socket pathname", err)
	}
	if err := a.ctx.Err(); err != nil {
		return err
	}
	a.listener, err = net.ListenUnix("unix", &net.UnixAddr{Name: a.path, Net: "unix"})
	if err != nil {
		return fileFailure("listen on local management socket", err)
	}
	// net.UnixListener's default cleanup would unlink any new file at this path.
	a.listener.SetUnlinkOnClose(false)
	socket, err := os.Lstat(a.path)
	if err == nil && socket.Mode()&os.ModeSocket == 0 {
		err = failure(kindInvalidFile, "verify local management socket type", nil)
	}
	if err != nil {
		a.closeListener()
		return fileFailure("identify newly bound local management socket", err)
	}
	a.socket = socket
	if err := os.Chmod(a.path, storeFileMode); err != nil {
		a.closeListener()
		return addCleanupError(fileFailure("set local management socket permissions", err), a.removeSocket())
	}
	return nil
}

func (a *localAdminServer) serve() (result error) {
	defer a.releaseSlot()
	stopListener := context.AfterFunc(a.ctx, a.closeListener)
	defer stopListener()
	slots := make(chan struct{}, localAdminMaxClients)
	var clients sync.WaitGroup
	defer func() {
		a.cancel()
		a.closeListener()
		clients.Wait()
		result = addCleanupError(result, a.removeSocket())
	}()

	for {
		conn, err := a.listener.AcceptUnix()
		if err != nil {
			if a.ctx.Err() != nil {
				return nil
			}
			return fileFailure("accept local management connection", err)
		}
		select {
		case slots <- struct{}{}:
			clients.Add(1)
			go func() {
				defer clients.Done()
				defer func() { <-slots }()
				a.serveConnection(conn)
			}()
		default:
			_ = conn.Close()
		}
	}
}

func (a *localAdminServer) closeListener() {
	_ = a.listener.Close()
}

func (a *localAdminServer) removeSocket() error {
	now, err := os.Lstat(a.path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fileFailure("inspect local management socket during cleanup", err)
	}
	if now.Mode()&os.ModeSocket != 0 && os.SameFile(a.socket, now) {
		if err := os.Remove(a.path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return fileFailure("remove local management socket", err)
		}
	}
	return nil
}

func (a *localAdminServer) releaseSlot() {
	a.cancel()
	a.store.mu.Lock()
	a.store.adminCancel = nil
	a.store.mu.Unlock()
}

func (a *localAdminServer) serveConnection(conn *net.UnixConn) {
	defer conn.Close()
	ctx, cancel := context.WithTimeout(a.ctx, localAdminSessionLimit)
	defer cancel()
	stopConnection := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopConnection()
	deadline, _ := ctx.Deadline()
	if err := conn.SetDeadline(deadline); err != nil {
		return
	}
	out := json.NewEncoder(conn)
	uid, err := localAdminPeerUID(conn)
	if err != nil || uid != a.uid {
		_ = out.Encode(adminFailure(failure(kindAdminUnauthorized, "authorize local management peer", err)))
		return
	}
	if ctx.Err() != nil {
		return
	}

	hangupFD, err := localAdminHangupFD(conn)
	if err != nil {
		_ = out.Encode(adminFailure(failure(kindIO, "monitor local management connection", err)))
		return
	}
	defer syscall.Close(hangupFD)
	session, err := a.store.openAdminSession(ctx, func() bool {
		var events [1]syscall.EpollEvent
		n, err := syscall.EpollWait(hangupFD, events[:], 0)
		return err == nil && n == 0
	})
	if err != nil {
		_ = out.Encode(adminFailure(err))
		return
	}
	defer a.store.closeAdminSession(session)
	stopSession := context.AfterFunc(ctx, func() {
		a.store.closeAdminSession(session)
	})
	defer stopSession()

	in := bufio.NewReaderSize(conn, localAdminMaxFrame)
	for ctx.Err() == nil {
		line, err := in.ReadSlice('\n')
		if err != nil {
			if errors.Is(err, bufio.ErrBufferFull) {
				_ = out.Encode(adminFailure(invalidAdminRequest()))
			}
			return
		}
		request, err := decodeAdminRequest(line)
		if err != nil {
			_ = out.Encode(adminFailure(err))
			return
		}
		if ctx.Err() != nil {
			return
		}
		if err := out.Encode(a.handleRequest(session, request)); err != nil {
			return
		}
	}
}

// localAdminHangupFD reports peer shutdown even with unread protocol bytes.
// The store samples it without waiting before a management transition.
func localAdminHangupFD(conn *net.UnixConn) (int, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return -1, err
	}
	watch, err := syscall.EpollCreate1(syscall.EPOLL_CLOEXEC)
	if err != nil {
		return -1, err
	}
	var registration error
	err = raw.Control(func(fd uintptr) {
		event := syscall.EpollEvent{Events: syscall.EPOLLRDHUP}
		registration = syscall.EpollCtl(watch, syscall.EPOLL_CTL_ADD, int(fd), &event)
	})
	if err == nil {
		err = registration
	}
	if err != nil {
		_ = syscall.Close(watch)
		return -1, err
	}
	return watch, nil
}

func localAdminPeerUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var credential *syscall.Ucred
	var socketErr error
	if err := raw.Control(func(fd uintptr) {
		credential, socketErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if socketErr != nil {
		return 0, socketErr
	}
	if credential == nil {
		return 0, errors.New("missing local peer credentials")
	}
	return credential.Uid, nil
}

func (a *localAdminServer) handleRequest(session *adminSession, request adminRequest) adminResponse {
	switch request.Operation {
	case "diagnose":
		diagnostic := a.store.Diagnose()
		return adminResponse{Diagnostic: &diagnostic}
	case "begin":
		challenge, err := a.store.beginApproval(session, request.Purpose)
		if err != nil {
			return adminFailure(err)
		}
		return adminResponse{Challenge: &challenge}
	case "submit":
		resolution, err := a.store.submitApproval(session, *request.Submission)
		response := adminFailure(err)
		if request.Submission.Challenge.Purpose == ApprovalRecover {
			response.Resolution = &resolution
		}
		return response
	default:
		return adminFailure(invalidAdminRequest())
	}
}

func decodeAdminRequest(line []byte) (adminRequest, error) {
	// Reuse the store's lexical checks for malformed Unicode and duplicate
	// names. The management envelope has an independent contract.
	line = bytes.TrimSpace(line)
	if err := validateJSONLexically(line); err != nil || len(line) == 0 || line[0] != '{' {
		return adminRequest{}, invalidAdminRequest()
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(line, &fields); err != nil {
		return adminRequest{}, invalidAdminRequest()
	}
	for key := range fields {
		switch key {
		case "operation", "purpose", "submission":
		default:
			return adminRequest{}, invalidAdminRequest()
		}
	}
	var request adminRequest
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil {
		return adminRequest{}, invalidAdminRequest()
	}
	switch request.Operation {
	case "diagnose":
		if request.Purpose == "" && request.Submission == nil {
			return request, nil
		}
	case "begin":
		if (request.Purpose == ApprovalActivate || request.Purpose == ApprovalRecover) && request.Submission == nil {
			return request, nil
		}
	case "submit":
		if request.Purpose == "" && request.Submission != nil {
			return request, nil
		}
	}
	return adminRequest{}, invalidAdminRequest()
}

func invalidAdminRequest() error {
	return failure(kindAdminProtocol, "decode local management request", nil)
}

func adminFailure(err error) adminResponse {
	if err == nil {
		return adminResponse{}
	}
	var classified *storeError
	if errors.As(err, &classified) {
		return adminResponse{Error: &adminResponseError{Kind: classified.Kind(), Message: classified.Error()}}
	}
	return adminResponse{Error: &adminResponseError{Kind: string(kindIO), Message: "local management request failed"}}
}
