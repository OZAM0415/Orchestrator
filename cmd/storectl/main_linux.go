//go:build linux && !android

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/store"
)

const (
	maxResponseFrame = 16 * 1024
	clientTimeLimit  = 5 * time.Minute
)

type request struct {
	Operation  string                    `json:"operation"`
	Purpose    store.ApprovalPurpose     `json:"purpose,omitempty"`
	Submission *store.ApprovalSubmission `json:"submission,omitempty"`
}

type response struct {
	Diagnostic *store.StoreDiagnostic   `json:"diagnostic,omitempty"`
	Challenge  *store.ApprovalChallenge `json:"challenge,omitempty"`
	Resolution *store.CommitResolution  `json:"resolution,omitempty"`
	Error      *remoteError             `json:"error,omitempty"`
}

type remoteError struct {
	Kind    string `json:"kind"`
	Message string `json:"message"`
}

func (e *remoteError) Error() string { return e.Message }

type client struct {
	input  *bufio.Reader
	output *json.Encoder
}

func run(ctx context.Context, options invocation, output io.Writer) (result error) {
	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()

	if options.action == "serve" {
		handle, err := store.Open(options.statePath)
		if err != nil {
			return err
		}
		defer func() { result = errors.Join(result, handle.Close()) }()
		return handle.ServeLocalAdmin(ctx, store.LocalAdminOptions{
			SocketPath: options.socketPath, OperatorUID: options.peerUID,
		})
	}

	ctx, cancel := context.WithTimeout(ctx, clientTimeLimit)
	defer cancel()
	conn, err := connect(ctx, options.socketPath, options.peerUID)
	if err != nil {
		return err
	}
	defer conn.Close()
	stopConn := context.AfterFunc(ctx, func() { _ = conn.Close() })
	defer stopConn()
	remote := client{input: bufio.NewReaderSize(conn, maxResponseFrame), output: json.NewEncoder(conn)}
	if options.action == "diagnose" {
		diagnostic, err := remote.diagnose()
		if err != nil {
			return err
		}
		return json.NewEncoder(output).Encode(diagnostic)
	}

	// Never use stdin for approval, even when supplied by a foreground client.
	tty, err := os.OpenFile("/dev/tty", os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("open the controlling terminal for explicit approval: %w", err)
	}
	defer tty.Close()
	stopTTY := context.AfterFunc(ctx, func() { _ = tty.Close() })
	defer stopTTY()
	purpose := store.ApprovalActivate
	if options.action == "recover" {
		purpose = store.ApprovalRecover
	}
	return remote.confirm(tty, output, purpose)
}

func (c client) confirm(tty *os.File, output io.Writer, purpose store.ApprovalPurpose) error {
	diagnostic, err := c.diagnose()
	if err != nil {
		return err
	}
	started, err := c.exchange(request{Operation: "begin", Purpose: purpose})
	if err != nil {
		return err
	}
	if started.Challenge == nil || started.Challenge.Purpose != purpose {
		return errors.New("local management server did not provide the requested challenge")
	}
	review, err := readOperatorReview(tty, tty, *started.Challenge, diagnostic.RequiresDeviceReview)
	if err != nil {
		return err
	}
	approved, err := c.exchange(request{Operation: "submit", Submission: &store.ApprovalSubmission{
		Challenge: *started.Challenge, Review: review,
	}})
	if purpose == store.ApprovalRecover && approved.Resolution != nil &&
		(err == nil || approved.Resolution.Outcome != "") {
		return errors.Join(err, json.NewEncoder(output).Encode(approved.Resolution))
	}
	if err != nil {
		return err
	}
	if purpose == store.ApprovalRecover {
		return errors.New("local management server did not return the recovery result")
	}
	_, err = fmt.Fprintln(output, "Store activation approved.")
	return err
}

func (c client) diagnose() (store.StoreDiagnostic, error) {
	got, err := c.exchange(request{Operation: "diagnose"})
	if err != nil {
		return store.StoreDiagnostic{}, err
	}
	if got.Diagnostic == nil {
		return store.StoreDiagnostic{}, errors.New("local management server did not return store diagnostics")
	}
	return *got.Diagnostic, nil
}

func (c client) exchange(message request) (response, error) {
	if err := c.output.Encode(message); err != nil {
		return response{}, fmt.Errorf("send local management request: %w", err)
	}
	line, err := c.input.ReadSlice('\n')
	if err != nil {
		return response{}, fmt.Errorf("read local management response: %w", err)
	}
	var result response
	if err := json.Unmarshal(line, &result); err != nil {
		return response{}, errors.New("invalid local management response")
	}
	if result.Error != nil {
		return result, result.Error
	}
	return result, nil
}

func connect(ctx context.Context, path string, uid uint32) (*net.UnixConn, error) {
	if err := checkManagementPath(path, uid); err != nil {
		return nil, err
	}
	conn, err := (&net.Dialer{}).DialContext(ctx, "unix", path)
	if err != nil {
		return nil, fmt.Errorf("connect to local management: %w", err)
	}
	unix, ok := conn.(*net.UnixConn)
	if !ok {
		_ = conn.Close()
		return nil, errors.New("local management did not use a Unix socket")
	}
	peer, err := endpointUID(unix)
	if err != nil || peer != uid {
		_ = unix.Close()
		return nil, errors.New("local management server UID could not be confirmed")
	}
	deadline, _ := ctx.Deadline()
	if err := unix.SetDeadline(deadline); err != nil {
		_ = unix.Close()
		return nil, fmt.Errorf("set local management deadline: %w", err)
	}
	return unix, nil
}

func checkManagementPath(path string, uid uint32) error {
	for _, item := range []struct {
		path string
		mode os.FileMode
	}{
		{filepath.Dir(path), os.ModeDir | 0700},
		{path, os.ModeSocket | 0600},
	} {
		info, err := os.Lstat(item.path)
		if err != nil {
			return fmt.Errorf("inspect local management path: %w", err)
		}
		stat, ok := info.Sys().(*syscall.Stat_t)
		if !ok || info.Mode() != item.mode || stat.Uid != uid {
			return errors.New("local management path ownership, permissions, or type did not match")
		}
	}
	return nil
}

func endpointUID(conn *net.UnixConn) (uint32, error) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, err
	}
	var cred *syscall.Ucred
	var credentialErr error
	if err := raw.Control(func(fd uintptr) {
		cred, credentialErr = syscall.GetsockoptUcred(int(fd), syscall.SOL_SOCKET, syscall.SO_PEERCRED)
	}); err != nil {
		return 0, err
	}
	if credentialErr != nil {
		return 0, credentialErr
	}
	if cred == nil {
		return 0, errors.New("server did not supply peer credentials")
	}
	return cred.Uid, nil
}

func readOperatorReview(input io.Reader, output io.Writer, challenge store.ApprovalChallenge, needsDeviceReview bool) (store.OperatorReview, error) {
	fmt.Fprintf(output, "Purpose: %s\nStoreID: %s\nRevision: %d\nSnapshot SHA-256: %s\nComplete file SHA-256: %s\n",
		challenge.Purpose, challenge.Target.StoreID, challenge.Target.Revision, challenge.Target.Checksum, challenge.Target.WireSHA256)
	fmt.Fprintln(output, "Review the shutdown and storage fault history in an independent operating record.")

	reader := terminalPrompts{input: bufio.NewReaderSize(input, 1024), output: output}
	history, err := reader.read("History (reviewed, device_fault, integrity_fault): ")
	if err != nil {
		return store.OperatorReview{}, err
	}
	review := store.OperatorReview{History: store.ShutdownHistory(history)}
	switch review.History {
	case store.HistoryReviewed, store.HistoryDeviceFault, store.HistoryIntegrityFault:
	default:
		return store.OperatorReview{}, errors.New("an explicit recognized shutdown history is required")
	}
	review.Record, err = reader.read("Independent operating record reference: ")
	if err != nil || review.Record == "" {
		return store.OperatorReview{}, errors.New("an independent operating record reference is required")
	}
	review.Checkpoint, err = reader.checkpoint()
	if err != nil {
		return store.OperatorReview{}, err
	}

	word := "APPROVE"
	if challenge.Purpose == store.ApprovalRecover {
		word = "RECOVER"
		if needsDeviceReview || review.History == store.HistoryDeviceFault {
			if review.History != store.HistoryDeviceFault {
				return store.OperatorReview{}, errors.New("device failure recovery requires independent device review")
			}
			review.VerifiedImage, err = reader.verifiedImage()
			if err != nil {
				return store.OperatorReview{}, err
			}
		}
	}
	confirmation, err := reader.read("Type " + word + " to submit this review: ")
	if err != nil || confirmation != word {
		return store.OperatorReview{}, errors.New("explicit confirmation was not entered")
	}
	return review, nil
}

type terminalPrompts struct {
	input  *bufio.Reader
	output io.Writer
}

func (p terminalPrompts) read(label string) (string, error) {
	if _, err := fmt.Fprint(p.output, label); err != nil {
		return "", err
	}
	line, err := p.input.ReadSlice('\n')
	if err != nil {
		return "", fmt.Errorf("read an explicit terminal response: %w", err)
	}
	return strings.TrimSpace(string(line)), nil
}

func (p terminalPrompts) revision(label string) (uint64, error) {
	value, err := p.read(label)
	if err != nil {
		return 0, err
	}
	revision, err := strconv.ParseUint(value, 10, 64)
	if err != nil {
		return 0, errors.New("enter a valid recorded revision")
	}
	return revision, nil
}

func (p terminalPrompts) checkpoint() (*store.OperationalCheckpoint, error) {
	id, err := p.read("Independently recorded StoreID (blank if no checkpoint): ")
	if err != nil || id == "" {
		return nil, err
	}
	revision, err := p.revision("Independently recorded minimum revision: ")
	if err != nil {
		return nil, err
	}
	checksum, err := p.read("Independently recorded snapshot checksum at that revision (optional): ")
	if err != nil {
		return nil, err
	}
	return &store.OperationalCheckpoint{StoreID: id, MinimumRevision: revision, Checksum: checksum}, nil
}

func (p terminalPrompts) verifiedImage() (*store.SnapshotTarget, error) {
	id, err := p.read("StoreID confirmed by the independent device review: ")
	if err != nil {
		return nil, err
	}
	revision, err := p.revision("Revision confirmed by the independent device review: ")
	if err != nil {
		return nil, err
	}
	checksum, err := p.read("Snapshot checksum confirmed by the independent device review: ")
	if err != nil {
		return nil, err
	}
	wire, err := p.read("Complete file SHA-256 confirmed by the independent device review: ")
	if err != nil {
		return nil, err
	}
	return &store.SnapshotTarget{StoreID: id, Revision: revision, Checksum: checksum, WireSHA256: wire}, nil
}
