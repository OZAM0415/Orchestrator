//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCreateAndOpenInactiveStore(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Stat(path); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("store directory mode: %v, error: %v", info, err)
	}
	for _, name := range []string{"state.lock", "state.json"} {
		info, err := os.Stat(filepath.Join(path, name))
		if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: expected regular 0600 file, got %v (error: %v)", name, info, err)
		}
	}
	handle, err := Open(path)
	if err != nil {
		t.Fatalf("Create must release ownership before Open: %v", err)
	}
	defer handle.Close()
	if handle.snapshot == nil || handle.lock == nil {
		t.Fatal("Open returned no validated snapshot or ownership")
	}
	requireEmptyInitialFile(t, path)
	if state := handle.Diagnose(); state.Phase != "INACTIVE" {
		t.Fatalf("Open unexpectedly activated the store: %+v", state)
	}
	typ := reflect.TypeFor[*Store]()
	methods := make([]string, typ.NumMethod())
	for i := range methods {
		methods[i] = typ.Method(i).Name
	}
	want := []string{
		"Admit", "AttemptDispatchAuthorization", "AttemptIntent", "AttemptObservation",
		"AttemptReselection", "CancelCompletion", "CancelRequest", "Close", "Diagnose",
		"Get", "List", "LookupAdmission", "ResolveCommit", "Retry", "ServeLocalAdmin",
	}
	if !reflect.DeepEqual(methods, want) {
		t.Fatalf("public Store methods = %v, want %v", methods, want)
	}
}

func TestCreateRejectsExistingPath(t *testing.T) {
	t.Run("empty directory", func(t *testing.T) {
		path := t.TempDir()
		requireFilesystemError(t, Create(path), "already_exists", os.ErrExist)
		entries, err := os.ReadDir(path)
		if err != nil || len(entries) != 0 {
			t.Fatalf("Create modified an existing directory: %v, %v", entries, err)
		}
	})
	t.Run("regular file", func(t *testing.T) {
		path := filepath.Join(t.TempDir(), "state")
		writeFilesystemFixture(t, path, []byte("existing user data"))
		requireFilesystemError(t, Create(path), "already_exists", os.ErrExist)
		if got := readFilesystemFixture(t, path); string(got) != "existing user data" {
			t.Fatalf("Create replaced existing data: %q", got)
		}
	})
}

func TestCreateClassifiesFailuresAndPreservesArtifacts(t *testing.T) {
	injected := errors.New("injected file failure")
	tests := []struct {
		name      string
		configure func(path string) fileOps
		kind      string
		cause     error
		lock      bool
		temporary bool
		published bool
	}{
		{
			name: "parent sync", kind: "io", cause: injected,
			configure: func(path string) fileOps {
				return fileOps{sync: func(file *os.File) error {
					if file.Name() == filepath.Dir(path) {
						return injected
					}
					return file.Sync()
				}}
			},
		},
		{
			name: "create temporary", kind: "io", cause: injected, lock: true,
			configure: func(string) fileOps {
				return fileOps{createTemp: func(string, string) (*os.File, error) { return nil, injected }}
			},
		},
		{
			name: "write temporary", kind: "io", cause: injected, lock: true, temporary: true,
			configure: func(string) fileOps {
				return fileOps{write: func(*os.File, []byte) (int, error) { return 0, injected }}
			},
		},
		{
			name: "short write", kind: "io", cause: io.ErrShortWrite, lock: true, temporary: true,
			configure: func(string) fileOps {
				return fileOps{write: func(file *os.File, data []byte) (int, error) {
					return file.Write(data[:len(data)/2])
				}}
			},
		},
		{
			name: "file sync", kind: "io", cause: injected, lock: true, temporary: true,
			configure: func(path string) fileOps {
				return fileOps{sync: func(file *os.File) error {
					if filepath.Dir(file.Name()) == path {
						return injected
					}
					return file.Sync()
				}}
			},
		},
		{
			name: "file close before rename", kind: "io", cause: injected, lock: true, temporary: true,
			configure: func(path string) fileOps {
				return fileOps{close: func(file *os.File) error {
					err := file.Close()
					if filepath.Dir(file.Name()) == path && filepath.Base(file.Name()) != "state.lock" {
						return errors.Join(err, injected)
					}
					return err
				}}
			},
		},
		{
			name: "rename returns an error without publishing", kind: "initialization_uncertain", cause: injected,
			lock: true, temporary: true,
			configure: func(string) fileOps {
				return fileOps{rename: func(string, string) error { return injected }}
			},
		},
		{
			name: "rename returns an error after publishing", kind: "initialization_uncertain", cause: injected,
			lock: true, published: true,
			configure: func(string) fileOps {
				return fileOps{rename: func(source, target string) error {
					if err := os.Rename(source, target); err != nil {
						return err
					}
					return injected
				}}
			},
		},
		{
			name: "store directory sync", kind: "initialization_uncertain", cause: injected,
			lock: true, published: true,
			configure: func(path string) fileOps {
				return fileOps{sync: func(file *os.File) error {
					if file.Name() == path {
						return injected
					}
					return file.Sync()
				}}
			},
		},
		{
			name: "lock close after durable initialization", kind: "initialization_cleanup", cause: injected,
			lock: true, published: true,
			configure: func(string) fileOps {
				return fileOps{close: func(file *os.File) error {
					err := file.Close()
					if filepath.Base(file.Name()) == "state.lock" {
						return errors.Join(err, injected)
					}
					return err
				}}
			},
		},
		{
			name: "directory close after durable initialization", kind: "initialization_cleanup", cause: injected,
			lock: true, published: true,
			configure: func(path string) fileOps {
				return fileOps{close: func(file *os.File) error {
					err := file.Close()
					if file.Name() == path {
						return errors.Join(err, injected)
					}
					return err
				}}
			},
		},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "state")
			requireFilesystemError(t, create(path, test.configure(path)), test.kind, test.cause)
			entries, err := os.ReadDir(path)
			if err != nil {
				t.Fatalf("initialization removed the directory: %v", err)
			}
			var gotLock, gotTemporary, gotSnapshot bool
			for _, entry := range entries {
				switch entry.Name() {
				case "state.lock":
					gotLock = true
				case "state.json":
					gotSnapshot = true
				default:
					gotTemporary = true
				}
			}
			if gotLock != test.lock || gotTemporary != test.temporary || gotSnapshot != test.published {
				t.Fatalf("unexpected files after failed initialization: %v", entries)
			}
			requireFilesystemError(t, Create(path), "already_exists", os.ErrExist)
			if test.published {
				requireEmptyInitialFile(t, path)
				handle, err := Open(path)
				if err != nil {
					t.Fatalf("failed initialization retained ownership: %v", err)
				}
				if err := handle.Close(); err != nil {
					t.Fatal(err)
				}
			}
		})
	}
}

func TestOpenDoesNotPublishOrphanedTemporaryFile(t *testing.T) {
	path := createFilesystemFixture(t)
	state := filepath.Join(path, "state.json")
	orphan := filepath.Join(path, "orphan.tmp")
	want := readFilesystemFixture(t, state)
	if err := os.Rename(state, orphan); err != nil {
		t.Fatal(err)
	}
	handle, err := Open(path)
	if handle != nil {
		handle.Close()
		t.Fatal("Open returned a handle without the canonical file")
	}
	requireFilesystemError(t, err, "not_found", os.ErrNotExist)
	if _, err := os.Lstat(state); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Open published or recreated state.json: %v", err)
	}
	if got := readFilesystemFixture(t, orphan); !reflect.DeepEqual(got, want) {
		t.Fatal("Open modified the orphaned file")
	}
}

func TestOpenDoesNotCreateMissingLockFile(t *testing.T) {
	path := createFilesystemFixture(t)
	state := filepath.Join(path, "state.json")
	lock := filepath.Join(path, "state.lock")
	want := readFilesystemFixture(t, state)
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	handle, err := Open(path)
	if handle != nil {
		handle.Close()
		t.Fatal("Open returned a handle without the lock file")
	}
	requireFilesystemError(t, err, "not_found", os.ErrNotExist)
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("Open recreated state.lock: %v", err)
	}
	if got := readFilesystemFixture(t, state); !reflect.DeepEqual(got, want) {
		t.Fatal("Open modified state.json when state.lock was missing")
	}
}

func TestOpenRejectsSharedSnapshotAndLockInode(t *testing.T) {
	path := createFilesystemFixture(t)
	state := filepath.Join(path, "state.json")
	lock := filepath.Join(path, "state.lock")
	savedLock := filepath.Join(path, "saved.lock")
	originalSnapshot := readFilesystemFixture(t, state)
	if err := os.Rename(lock, savedLock); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(state, lock); err != nil {
		t.Fatal(err)
	}
	shared, err := os.Stat(state)
	if err != nil {
		t.Fatal(err)
	}
	handle, err := Open(path)
	if handle != nil {
		handle.Close()
		t.Fatal("Open accepted the replaceable snapshot inode as the permanent lock")
	}
	requireFilesystemError(t, err, "invalid_file", nil)
	for _, path := range []string{state, lock} {
		info, err := os.Stat(path)
		if err != nil || !os.SameFile(shared, info) {
			t.Fatalf("Open changed the shared inode: %v, error: %v", info, err)
		}
		if got := readFilesystemFixture(t, path); !reflect.DeepEqual(got, originalSnapshot) {
			t.Fatal("Open modified the snapshot data")
		}
	}
	if err := os.Remove(lock); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(savedLock, lock); err != nil {
		t.Fatal(err)
	}
	requireCanReopen(t, path)
}

func TestFailedOpenPreservesFilesAndReleasesLock(t *testing.T) {
	path := createFilesystemFixture(t)
	state := filepath.Join(path, "state.json")
	valid := readFilesystemFixture(t, state)
	t.Run("malformed snapshot", func(t *testing.T) {
		corrupt := []byte(`{"snapshot":`)
		writeFilesystemFixture(t, state, corrupt)
		handle, err := Open(path)
		if handle != nil {
			handle.Close()
			t.Fatal("Open returned a handle for a corrupt snapshot")
		}
		requireFilesystemError(t, err, "invalid_format", nil)
		if got := readFilesystemFixture(t, state); !reflect.DeepEqual(got, corrupt) {
			t.Fatal("Open modified the corrupt snapshot")
		}
		writeFilesystemFixture(t, state, valid)
		requireCanReopen(t, path)
	})
	for name, target := range map[string]string{"data sync failure": state, "directory sync failure": path} {
		t.Run(name, func(t *testing.T) {
			injected := errors.New("open sync failure")
			handle, err := open(path, fileOps{sync: func(file *os.File) error {
				if file.Name() == target {
					return injected
				}
				return file.Sync()
			}})
			if handle != nil {
				handle.Close()
				t.Fatal("Open returned a handle before synchronization")
			}
			requireFilesystemError(t, err, "io", injected)
			if got := readFilesystemFixture(t, state); !reflect.DeepEqual(got, valid) {
				t.Fatal("Open modified the snapshot on a sync error")
			}
			requireCanReopen(t, path)
		})
	}
}

func TestOpenDoesNotRepairExistingPermissions(t *testing.T) {
	path := createFilesystemFixture(t)
	for _, name := range []string{"state.lock", "state.json"} {
		t.Run(name, func(t *testing.T) {
			file := filepath.Join(path, name)
			original := readFilesystemFixture(t, file)
			if err := os.Chmod(file, 0o644); err != nil {
				t.Fatal(err)
			}
			handle, err := Open(path)
			if handle != nil {
				handle.Close()
				t.Fatal("Open accepted a publicly readable store file")
			}
			requireFilesystemError(t, err, "invalid_file", nil)
			info, err := os.Stat(file)
			if err != nil || info.Mode().Perm() != 0o644 {
				t.Fatalf("Open modified existing file permissions: %v, error: %v", info, err)
			}
			if got := readFilesystemFixture(t, file); !reflect.DeepEqual(got, original) {
				t.Fatal("Open modified the file")
			}
			if err := os.Chmod(file, 0o600); err != nil {
				t.Fatal(err)
			}
			requireCanReopen(t, path)
		})
	}
}

func TestFailedOpenRedactsPrimaryAndCleanupErrors(t *testing.T) {
	path := createFilesystemFixture(t)
	state := filepath.Join(path, "state.json")
	lock := filepath.Join(path, "state.lock")
	originalSnapshot := readFilesystemFixture(t, state)
	originalLock, err := os.Stat(lock)
	if err != nil {
		t.Fatal(err)
	}
	primary := errors.New("private primary error data")
	cleanup := errors.New("private cleanup error data")
	handle, err := open(path, fileOps{
		sync: func(file *os.File) error {
			if file.Name() == state {
				return primary
			}
			return file.Sync()
		},
		close: func(file *os.File) error {
			err := file.Close()
			if file.Name() == lock {
				return errors.Join(err, cleanup)
			}
			return err
		},
	})
	if handle != nil {
		handle.Close()
		t.Fatal("Open returned a handle after sync and cleanup errors")
	}
	requireFilesystemError(t, err, "io", primary)
	if !errors.Is(err, cleanup) {
		t.Fatalf("the cleanup cause was lost: %v", err)
	}
	if strings.Contains(err.Error(), primary.Error()) || strings.Contains(err.Error(), cleanup.Error()) {
		t.Fatalf("the surface error exposes an underlying input: %s", err)
	}
	if got := readFilesystemFixture(t, state); !reflect.DeepEqual(got, originalSnapshot) {
		t.Fatal("Open modified the snapshot")
	}
	lockInfo, err := os.Stat(lock)
	if err != nil || !os.SameFile(originalLock, lockInfo) {
		t.Fatalf("Open replaced the fixed lock file: %v", err)
	}
	requireCanReopen(t, path)
}

func TestOpenDoesNotTakeLockDuringCreateBeforePublication(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state")
	started := make(chan struct{})
	release := make(chan struct{})
	done := make(chan struct{})
	finished := make(chan error, 1)
	go func() {
		defer close(done)
		finished <- create(path, fileOps{createTemp: func(dir, pattern string) (*os.File, error) {
			close(started)
			<-release
			return os.CreateTemp(dir, pattern)
		}})
	}()
	var releaseOnce sync.Once
	unblock := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(func() {
		unblock()
		select {
		case <-done:
		case <-time.After(5 * time.Second):
			t.Error("Create did not exit")
		}
	})
	select {
	case <-started:
	case err := <-finished:
		t.Fatalf("Create finished before opening its temporary file: %v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("Create did not reach the publication boundary")
	}
	type openResult struct {
		opened bool
		err    error
	}
	opened := make(chan openResult, 1)
	go func() {
		handle, err := Open(path)
		if handle != nil {
			handle.Close()
		}
		opened <- openResult{opened: handle != nil, err: err}
	}()
	select {
	case result := <-opened:
		if result.opened {
			t.Fatal("Open observed an unpublished store")
		}
		requireFilesystemError(t, result.err, "not_found", os.ErrNotExist)
	case <-time.After(5 * time.Second):
		t.Fatal("Open blocked before publication")
	}
	unblock()
	select {
	case err := <-finished:
		if err != nil {
			t.Fatalf("competing Open prevented Create: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Create did not finish after the publication boundary")
	}
	requireCanReopen(t, path)
}

func createFilesystemFixture(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "state")
	if err := Create(path); err != nil {
		t.Fatal(err)
	}
	return path
}

func readFilesystemFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func writeFilesystemFixture(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.WriteFile(path, data, 0o600); err != nil {
		t.Fatal(err)
	}
}

func requireFilesystemError(t *testing.T, err error, kind string, cause error) {
	t.Helper()
	var categorized interface{ Kind() string }
	if !errors.As(err, &categorized) {
		t.Fatalf("expected %s error, got %v", kind, err)
	}
	if got := categorized.Kind(); got != kind {
		t.Fatalf("error kind = %s, want %s: %v", got, kind, err)
	}
	if cause != nil && !errors.Is(err, cause) {
		t.Fatalf("error did not preserve %v: %v", cause, err)
	}
}

func requireCanReopen(t *testing.T, path string) {
	t.Helper()
	handle, err := Open(path)
	if err != nil {
		t.Fatalf("could not reopen storage: %v", err)
	}
	if err := handle.Close(); err != nil {
		t.Fatal(err)
	}
}

func requireEmptyInitialFile(t *testing.T, path string) {
	t.Helper()
	var payload struct {
		Snapshot struct {
			SchemaVersion uint32
			StoreID       string
			StoreRevision uint64
			Records       []json.RawMessage
			Admissions    []json.RawMessage
			RecentCommits []json.RawMessage
		}
	}
	if err := json.Unmarshal(readFilesystemFixture(t, filepath.Join(path, "state.json")), &payload); err != nil {
		t.Fatal(err)
	}
	created := payload.Snapshot
	storeID, err := hex.DecodeString(created.StoreID)
	if err != nil || len(storeID) != 16 || hex.EncodeToString(storeID) != created.StoreID || reflect.DeepEqual(storeID, make([]byte, 16)) {
		t.Fatalf("initial StoreID is not a nonzero 128-bit lowercase hex value: %q", created.StoreID)
	}
	if created.SchemaVersion != 1 || created.StoreRevision != 0 {
		t.Fatalf("initial schema/revision = %d/%d, want 1/0", created.SchemaVersion, created.StoreRevision)
	}
	for _, array := range []struct {
		name   string
		values []json.RawMessage
	}{{"Records", created.Records}, {"Admissions", created.Admissions}, {"RecentCommits", created.RecentCommits}} {
		if array.values == nil || len(array.values) != 0 {
			t.Errorf("initial %s must be an empty array, got %v", array.name, array.values)
		}
	}
}
