//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"
)

const storeProcessTestLimit = 10 * time.Second

func TestSameProcessCannotOpenStoreTwice(t *testing.T) {
	path := createFilesystemFixture(t)
	lockPath := filepath.Join(path, "state.lock")
	original, err := os.Stat(lockPath)
	if err != nil {
		t.Fatal(err)
	}
	first, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := Open(path)
	if second != nil {
		second.Close()
		t.Fatal("second Open acquired an owned store")
	}
	requireFilesystemError(t, err, "locked", syscall.EWOULDBLOCK)
	if err := first.Close(); err != nil {
		t.Fatal(err)
	}
	requireCanReopen(t, path)
	current, err := os.Stat(lockPath)
	if err != nil || !os.SameFile(original, current) {
		t.Fatalf("Close removed or replaced the fixed lock file: %v, error: %v", current, err)
	}
}

func TestProcessLockExcludesAnotherOwnerAndAllowsReacquisition(t *testing.T) {
	for _, ending := range []string{"normal", "killed"} {
		t.Run(ending, func(t *testing.T) {
			path := createFilesystemFixture(t)
			child := startStoreProcess(t, path, "hold")
			second, err := Open(path)
			if second != nil {
				second.Close()
				t.Fatal("Open acquired a lock held by a different process")
			}
			requireFilesystemError(t, err, "locked", syscall.EWOULDBLOCK)
			if ending == "killed" {
				if err := child.cmd.Process.Kill(); err != nil {
					t.Fatal(err)
				}
				var exit *exec.ExitError
				if err := child.wait(); !errors.As(err, &exit) {
					t.Fatalf("expected the lock holder to be killed, got %v", err)
				}
				status, ok := exit.ProcessState.Sys().(syscall.WaitStatus)
				if !ok || !status.Signaled() || status.Signal() != syscall.SIGKILL {
					t.Fatalf("lock holder was not stopped by SIGKILL: %v", exit)
				}
			} else {
				if err := child.input.Close(); err != nil {
					t.Fatal(err)
				}
				if err := child.wait(); err != nil {
					t.Fatalf("lock holder failed during normal exit: %v", err)
				}
			}
			requireCanReopen(t, path)
		})
	}
}

func TestLockDescriptorIsNotInheritedAcrossExec(t *testing.T) {
	path := createFilesystemFixture(t)
	handle, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()

	child := startStoreProcess(t, path, "wait")
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
	// The child remains alive while a new handle acquires the lock.
	requireCanReopen(t, path)
	if err := child.input.Close(); err != nil {
		t.Fatal(err)
	}
	if err := child.wait(); err != nil {
		t.Fatalf("waiting child failed: %v", err)
	}
}

func TestCloseIsConcurrentAndIdempotent(t *testing.T) {
	path := createFilesystemFixture(t)
	handle, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer handle.Close()
	const n = 10
	start := make(chan struct{})
	results := make(chan error, n)
	for range n {
		go func() {
			<-start
			results <- handle.Close()
		}()
	}
	close(start)
	for range n {
		if err := <-results; err != nil {
			t.Errorf("Close returned an error: %v", err)
		}
	}
	if handle.lock != nil || handle.snapshot != nil {
		t.Fatal("Close retained the lock or in-memory snapshot")
	}
	var zero Store
	if err := zero.Close(); err != nil {
		t.Fatalf("Close on a zero Store failed: %v", err)
	}
	requireCanReopen(t, path)
}

func TestOpenRejectsIrregularStoreFilesWithoutTouchingThem(t *testing.T) {
	for _, name := range []string{"state.json", "state.lock"} {
		for _, kind := range []string{"directory", "symlink", "fifo"} {
			t.Run(name+"/"+kind, func(t *testing.T) {
				path := createFilesystemFixture(t)
				entry := filepath.Join(path, name)
				target := filepath.Join(path, "preserved")
				if err := os.Rename(entry, target); err != nil {
					t.Fatal(err)
				}
				original := readFilesystemFixture(t, target)
				switch kind {
				case "directory":
					if err := os.Mkdir(entry, 0o700); err != nil {
						t.Fatal(err)
					}
				case "symlink":
					if err := os.Symlink(target, entry); err != nil {
						t.Fatal(err)
					}
				case "fifo":
					if err := syscall.Mkfifo(entry, 0o600); err != nil {
						t.Fatal(err)
					}
				}
				before, err := os.Lstat(entry)
				if err != nil {
					t.Fatal(err)
				}
				// A subprocess with a deadline catches accidentally blocking on the FIFO.
				probe := runStoreProcess(t, path, "probe")
				if !strings.Contains(probe, "STORE_ERROR=invalid_file") {
					t.Fatalf("Open result: %q", probe)
				}
				after, err := os.Lstat(entry)
				if err != nil || !os.SameFile(before, after) || before.Mode() != after.Mode() {
					t.Fatalf("Open modified the invalid %s: %v, error: %v", kind, after, err)
				}
				if got := readFilesystemFixture(t, target); string(got) != string(original) {
					t.Fatal("Open modified the original file")
				}
			})
		}
	}
}

func TestCreateEnforcesModesUnderRestrictiveUmask(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	output := runStoreProcess(t, path, "create-with-umask")
	if !strings.Contains(output, "STORE_CREATED") {
		t.Fatalf("Create result: %q", output)
	}
	for name, expected := range map[string]os.FileMode{"": 0o700, "state.json": 0o600, "state.lock": 0o600} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil || info.Mode().Perm() != expected {
			t.Fatalf("%q: expected mode %03o, got %v (error: %v)", name, expected, info, err)
		}
	}
	requireCanReopen(t, path)
}

func TestStoreProcessHelper(t *testing.T) {
	action := os.Getenv("ORCHESTRATOR_STORE_TEST_CHILD")
	if action == "" {
		return
	}
	path := os.Getenv("ORCHESTRATOR_STORE_TEST_PATH")
	switch action {
	case "hold", "wait":
		if action == "hold" {
			handle, err := Open(path)
			if err != nil {
				t.Fatal(err)
			}
			defer func() {
				if err := handle.Close(); err != nil {
					t.Error(err)
				}
			}()
		}
		fmt.Println("STORE_READY")
		if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
			t.Fatal(err)
		}
	case "probe":
		handle, err := Open(path)
		if err != nil {
			var categorized interface{ Kind() string }
			if !errors.As(err, &categorized) {
				t.Fatalf("Open returned an uncategorized failure: %v", err)
			}
			fmt.Printf("STORE_ERROR=%s\n", categorized.Kind())
			return
		}
		fmt.Println("STORE_OPENED")
		if err := handle.Close(); err != nil {
			t.Fatal(err)
		}
	case "create-with-umask":
		previous := syscall.Umask(0o777)
		defer syscall.Umask(previous)
		if err := Create(path); err != nil {
			t.Fatal(err)
		}
		fmt.Println("STORE_CREATED")
	default:
		t.Fatalf("unknown helper operation %q", action)
	}
}

type storeProcess struct {
	cmd      *exec.Cmd
	input    io.WriteCloser
	waitOnce sync.Once
	waitErr  error
}

func (process *storeProcess) wait() error {
	process.waitOnce.Do(func() { process.waitErr = process.cmd.Wait() })
	return process.waitErr
}

func storeProcessCommand(ctx context.Context, path, action string) *exec.Cmd {
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestStoreProcessHelper$")
	command.Env = append(os.Environ(), "ORCHESTRATOR_STORE_TEST_CHILD="+action, "ORCHESTRATOR_STORE_TEST_PATH="+path)
	return command
}

func runStoreProcess(t *testing.T, path, action string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), storeProcessTestLimit)
	defer cancel()
	command := storeProcessCommand(ctx, path, action)
	output, err := command.CombinedOutput()
	if err != nil {
		t.Fatalf("store subprocess %s failed: %v, context: %v, output: %s", action, err, ctx.Err(), output)
	}
	return string(output)
}

func startStoreProcess(t *testing.T, path, action string) *storeProcess {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), storeProcessTestLimit)
	t.Cleanup(cancel)
	command := storeProcessCommand(ctx, path, action)
	command.Stderr = os.Stderr
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		input.Close()
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		input.Close()
		output.Close()
		t.Fatal(err)
	}
	process := &storeProcess{cmd: command, input: input}
	t.Cleanup(func() {
		input.Close()
		cancel()
		process.wait()
	})
	ready := make(chan string, 1)
	go func() {
		line, err := bufio.NewReader(output).ReadString('\n')
		if err != nil {
			ready <- err.Error()
			return
		}
		ready <- strings.TrimSpace(line)
	}()
	select {
	case line := <-ready:
		if line != "STORE_READY" {
			t.Fatalf("child did not acquire its requested state: %q", line)
		}
	case <-ctx.Done():
		t.Fatalf("child did not report readiness: %v", ctx.Err())
	}
	return process
}
