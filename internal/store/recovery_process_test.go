//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"syscall"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/domain"
)

const (
	crashBeforeRename = "before-rename"
	crashAfterRename  = "after-rename"
	crashAfterSync    = "after-directory-sync"
	crashBeforeReply  = "before-reply"
)

type commitCrashCheckpoint struct {
	Stage     string
	Challenge ApprovalChallenge
}

func TestStoreCommitCrashRecovery(t *testing.T) {
	encoded, err := encodeSnapshot(commitTestSnapshot(t, 0))
	if err != nil {
		t.Fatal(err)
	}
	base := append([]byte(" \n"), encoded...)
	base = append(base, '\n')
	input, token := recoveryCrashCommand(t)
	controlPath := recoveryCrashStorePath(t, base)
	control, err := Open(controlPath)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = control.Close() })
	readyStoreTest(t, control)
	committed, err := control.CancelRequest(token, input)
	if err != nil || committed.Outcome != CommandCommitted || committed.Receipt == nil ||
		committed.Receipt.ResultRevision != 1 || committed.Receipt.JobID != input.JobID {
		t.Fatalf("independent commit = %+v, %v", committed, err)
	}
	if err := control.Close(); err != nil {
		t.Fatal(err)
	}
	candidate := readFilesystemFixture(t, filepath.Join(controlPath, snapshotName))
	wantReceipt := committed.Receipt

	for _, stage := range []string{crashBeforeRename, crashAfterRename, crashAfterSync, crashBeforeReply} {
		t.Run(stage, func(t *testing.T) {
			path := recoveryCrashStorePath(t, base)
			lockPath := filepath.Join(path, lockName)
			lockBefore, err := os.Stat(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			consumed := killStoreCommitAt(t, path, stage)
			wantWire := candidate
			wantOutcome := ResolutionConfirmed
			if stage == crashBeforeRename {
				wantWire = base
				wantOutcome = ResolutionNotApplied
			}
			mainPath := filepath.Join(path, snapshotName)
			if got := readFilesystemFixture(t, mainPath); !bytes.Equal(got, wantWire) {
				t.Fatal("on-disk bytes after SIGKILL do not match the expected complete image")
			}
			orphans, err := filepath.Glob(filepath.Join(path, "state-*.tmp"))
			if err != nil {
				t.Fatal(err)
			}
			if stage == crashBeforeRename {
				if len(orphans) != 1 || !bytes.Equal(readFilesystemFixture(t, orphans[0]), candidate) {
					t.Fatal("the synced but unpublished file was not preserved")
				}
			} else if len(orphans) != 0 {
				t.Fatalf("a successful rename should consume its temporary path: %v", orphans)
			}

			reopened, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = reopened.Close() })
			lockAfter, err := os.Stat(lockPath)
			if err != nil || !os.SameFile(lockBefore, lockAfter) {
				t.Fatalf("the original lock file was not reacquired: %v", err)
			}
			version, record, err := reopened.Get(input.JobID)
			requireFilesystemError(t, err, "store_not_ready", nil)
			if version != (StoreVersion{}) || !reflect.DeepEqual(record, domain.JobRecord{}) {
				t.Fatal("restart exposed authoritative state before approval")
			}
			unavailable, err := reopened.ResolveCommit(token)
			requireFilesystemError(t, err, "store_not_ready", nil)
			if unavailable.Outcome != ResolutionUncertain || unavailable.Receipt != nil {
				t.Fatalf("restart exposed commit authority before approval: %+v", unavailable)
			}
			unapproved, err := reopened.CancelRequest(token, input)
			requireFilesystemError(t, err, "store_not_ready", nil)
			if unapproved != (CommandResult{}) {
				t.Fatalf("restart exposed a change result before approval: %+v", unapproved)
			}

			session, err := reopened.openAdminSession(context.Background(), nil)
			if err != nil {
				t.Fatal(err)
			}
			fresh, err := reopened.beginApproval(session, ApprovalActivate)
			if err != nil {
				t.Fatal(err)
			}
			// At the pre-rename boundary the old challenge still names the exact
			// same disk state. A new process must nevertheless reject it.
			if stage == crashBeforeRename && fresh.Target != consumed.Target {
				t.Fatal("pre-rename stale approval test needs identical targets")
			}
			stale := ApprovalSubmission{
				Challenge: consumed, Review: OperatorReview{Record: "verified child termination", History: HistoryReviewed},
			}
			_, err = reopened.submitApproval(session, stale)
			requireFilesystemError(t, err, "approval_invalid", nil)
			_, _, err = reopened.Get(input.JobID)
			requireFilesystemError(t, err, "store_not_ready", nil)
			reopened.closeAdminSession(session)
			readyStoreTest(t, reopened)
			if got := readFilesystemFixture(t, mainPath); !bytes.Equal(got, wantWire) {
				t.Fatal("reopening or approving promoted a temporary file or changed the wire image")
			}
			resolved, err := reopened.ResolveCommit(token)
			if err != nil || resolved.Outcome != wantOutcome ||
				(wantOutcome == ResolutionConfirmed && !reflect.DeepEqual(resolved.Receipt, wantReceipt)) ||
				(wantOutcome == ResolutionNotApplied && resolved.Receipt != nil) {
				t.Fatalf("resolution after fresh approval = %+v, %v; want %v", resolved, err, wantOutcome)
			}

			got, err := reopened.CancelRequest(token, input)
			if stage == crashBeforeRename {
				if err != nil || got.Outcome != CommandCommitted || !reflect.DeepEqual(got.Receipt, wantReceipt) {
					t.Fatalf("submitting the uncommitted original command = %+v, %v", got, err)
				}
				got, err = reopened.CancelRequest(token, input)
			}
			if err != nil || got.Outcome != CommandReplayed || !reflect.DeepEqual(got.Receipt, wantReceipt) {
				t.Fatalf("replaying the original command = %+v, %v", got, err)
			}
			version, record, err = reopened.Get(input.JobID)
			if err != nil || version != (StoreVersion{StoreID: token.StoreID, Revision: 1}) || record.Job().Status != domain.JobCancelling ||
				!bytes.Equal(readFilesystemFixture(t, mainPath), candidate) {
				t.Fatalf("recovery did not preserve exactly one committed change: %+v, %v", version, err)
			}
			if len(orphans) == 1 && !bytes.Equal(readFilesystemFixture(t, orphans[0]), candidate) {
				t.Fatal("the abandoned temporary file changed after the next commit")
			}
		})
	}
}

func recoveryCrashCommand(t *testing.T) (CancelRequestInput, CommitToken) {
	t.Helper()
	input := CancelRequestInput{JobID: "job-42", At: commitTestTime, EventIDs: []domain.EventID{"crash-cancel-42"}}
	token, err := PrepareCommitToken(StoreVersion{StoreID: commitTestStoreID}, "crash-commit", input)
	if err != nil {
		t.Fatal(err)
	}
	return input, token
}

func recoveryCrashStorePath(t *testing.T, base []byte) string {
	t.Helper()
	path := createFilesystemFixture(t)
	writeFilesystemFixture(t, filepath.Join(path, snapshotName), base)
	return path
}

func killStoreCommitAt(t *testing.T, path, stage string) ApprovalChallenge {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), storeProcessTestLimit)
	defer cancel()
	cmd := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStoreCommitCrashHelper$")
	cmd.Env = append(os.Environ(), "ORCHESTRATOR_STORE_CRASH_STAGE="+stage, "ORCHESTRATOR_STORE_CRASH_PATH="+path)
	cmd.Stderr = os.Stderr
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer input.Close()
	output, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cancel()
			_ = cmd.Wait()
		}
	}()

	checkpointLine := make(chan string, 1)
	go func() {
		line, _ := bufio.NewReader(output).ReadString('\n')
		checkpointLine <- line
	}()
	var checkpoint commitCrashCheckpoint
	select {
	case line := <-checkpointLine:
		if err := json.Unmarshal([]byte(line), &checkpoint); err != nil || checkpoint.Stage != stage || checkpoint.Challenge.Nonce == "" {
			t.Fatalf("child did not reach %s: %q (%v)", stage, line, err)
		}
	case <-ctx.Done():
		t.Fatalf("waiting for the child to reach %s: %v", stage, ctx.Err())
	}
	if other, err := Open(path); other != nil || !hasCommitErrorKind(err, kindLocked) {
		if other != nil {
			_ = other.Close()
		}
		t.Fatalf("the child did not hold the lock at %s: %v", stage, err)
	}
	if err := ctx.Err(); err != nil {
		t.Fatalf("child timed out before deliberate SIGKILL: %v", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	var exit *exec.ExitError
	if err := cmd.Wait(); !errors.As(err, &exit) {
		t.Fatalf("expected the child to exit from SIGKILL: %v", err)
	}
	if status, ok := exit.ProcessState.Sys().(syscall.WaitStatus); !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
		t.Fatalf("child was not stopped by SIGKILL: %v", exit)
	}
	return checkpoint.Challenge
}

func TestStoreCommitCrashHelper(t *testing.T) {
	stage := os.Getenv("ORCHESTRATOR_STORE_CRASH_STAGE")
	if stage == "" {
		return
	}
	path := os.Getenv("ORCHESTRATOR_STORE_CRASH_PATH")
	var handle *Store
	var challenge ApprovalChallenge
	armed := false
	pause := func(revision uint64) error {
		if handle.snapshot.revision != revision {
			return fmt.Errorf("unexpected in-memory revision %d at %s", handle.snapshot.revision, stage)
		}
		if err := json.NewEncoder(os.Stdout).Encode(commitCrashCheckpoint{Stage: stage, Challenge: challenge}); err != nil {
			return err
		}
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			return err
		}
		return errors.New("crash helper resumed without SIGKILL")
	}
	var err error
	handle, err = open(path, fileOps{
		rename: func(old, new string) error {
			if armed && stage == crashBeforeRename {
				return pause(0)
			}
			if err := os.Rename(old, new); err != nil {
				return err
			}
			if armed && stage == crashAfterRename {
				return pause(0)
			}
			return nil
		},
		sync: func(f *os.File) error {
			if err := f.Sync(); err != nil {
				return err
			}
			if armed && stage == crashAfterSync && f.Name() == path {
				return pause(0)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	challenge = readyStoreTest(t, handle)
	armed = true
	input, token := recoveryCrashCommand(t)
	result, err := handle.CancelRequest(token, input)
	if stage != crashBeforeReply {
		t.Fatalf("the command returned without pausing at %s: %+v, %v", stage, result, err)
	}
	if err != nil || result.Outcome != CommandCommitted || result.Receipt == nil || result.Receipt.ResultRevision != 1 {
		t.Fatalf("the command did not commit before attempting to reply: %+v, %v", result, err)
	}
	t.Fatal(pause(1))
}
