// Package store initializes and opens durable State Store snapshots.
package store

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
)

// Store holds exclusive ownership of a verified, inactive snapshot.
// A Store must not be copied after first use.
type Store struct {
	mu   sync.Mutex
	lock *os.File
	path string
	ops  fileOps

	snapshotImage
	phase   storePhase
	blocked error
	fault   storeFault
	pending *pendingWrite

	epoch       *approvalEpoch
	session     *adminSession
	challenge   *issuedApproval
	adminCancel context.CancelFunc
}

// Create initializes a new store in a directory that must not exist.
// It releases ownership after initialization and does not activate the store.
func Create(path string) error {
	return create(path, fileOps{})
}

func create(path string, ops fileOps) (result error) {
	path, err := storePath(path)
	if err != nil {
		return err
	}
	ops = ops.withDefaults()
	if err := os.Mkdir(path, storeDirMode); err != nil {
		return fileFailure("create store directory", err)
	}
	if err := setNewDirectoryMode(path); err != nil {
		return err
	}
	if _, err := syncDirectory(filepath.Dir(path), "sync parent of store directory", ops); err != nil {
		return err
	}

	lock, err := openStoreFile(filepath.Join(path, lockName), os.O_RDWR|os.O_CREATE|os.O_EXCL, storeFileMode)
	if err != nil {
		return fileFailure("create state.lock", err)
	}
	state := unpublished
	defer func() {
		cleanup := closeFile(lock, "close state.lock after initialization", ops)
		if cleanup != nil && state == published {
			cleanup = withFailureKind(kindInitializationCleanup, cleanup)
		}
		result = addCleanupError(result, cleanup)
	}()
	if err := setNewFileMode(lock, "set state.lock permissions"); err != nil {
		return err
	}
	if err := lockStoreFile(lock); err != nil {
		return err
	}
	if _, err := os.Lstat(filepath.Join(path, snapshotName)); !errors.Is(err, fs.ErrNotExist) {
		if err == nil {
			err = fs.ErrExist
		}
		return fileFailure("check initial snapshot path is absent", err)
	}

	id, err := newStoreID()
	if err != nil {
		return failure(kindIO, "generate store ID", err)
	}
	data, err := encodeSnapshot(newSnapshot(id))
	if err != nil {
		return err
	}

	state, _, err = publishSnapshot(path, data, ops)
	if err == nil {
		return nil
	}
	switch state {
	case uncertainPublication:
		return withFailureKind(kindInitializationUncertain, err)
	case published:
		return withFailureKind(kindInitializationCleanup, err)
	default:
		return err
	}
}

func newStoreID() (string, error) {
	for {
		var raw [16]byte
		if _, err := io.ReadFull(rand.Reader, raw[:]); err != nil {
			return "", err
		}
		if raw != ([16]byte{}) {
			return hex.EncodeToString(raw[:]), nil
		}
	}
}

// Open verifies an existing snapshot and holds its exclusive lock until Close.
// The returned Store is inactive until it receives a local operational approval.
func Open(path string) (*Store, error) {
	return open(path, fileOps{})
}

func open(path string, ops fileOps) (store *Store, result error) {
	path, err := storePath(path)
	if err != nil {
		return nil, err
	}
	ops = ops.withDefaults()
	if err := checkStoreDirectory(path); err != nil {
		return nil, err
	}

	// Do not claim the lock before a concurrent initializer has published a file.
	name := filepath.Join(path, snapshotName)
	if _, err := regularFileMetadata(name, "inspect state.json before locking"); err != nil {
		return nil, err
	}
	lock, lockInfo, err := openExistingRegular(filepath.Join(path, lockName), "open state.lock", ops)
	if err != nil {
		return nil, err
	}
	defer func() {
		if store == nil {
			result = addCleanupError(result, closeFile(lock, "close state.lock after failed open", ops))
		}
	}()
	if err := lockStoreFile(lock); err != nil {
		return nil, err
	}
	loaded, err := readSnapshotFile(name, lockInfo, ops)
	if err != nil {
		return nil, err
	}
	if _, err := syncDirectory(path, "sync store directory during open", ops); err != nil {
		return nil, err
	}
	store = &Store{lock: lock, path: path, ops: ops, snapshotImage: loaded}
	store.invalidateApprovalLocked()
	return store, nil
}

func readSnapshotFile(path string, lockInfo os.FileInfo, ops fileOps) (snapshotImage, error) {
	file, loaded, err := openSnapshotImage(path, lockInfo, ops)
	if err != nil {
		return snapshotImage{}, err
	}
	if _, err := syncSnapshotFile(file, "sync state.json during open", ops); err != nil {
		return snapshotImage{}, err
	}
	return loaded, nil
}

func storePath(path string) (string, error) {
	if !fileLockingSupported {
		return "", failure(kindUnsupportedPlatform, "access store", errors.ErrUnsupported)
	}
	if path == "" {
		return "", failure(kindInvalidFile, "check store path", nil)
	}
	absolute, err := filepath.Abs(path)
	if err != nil {
		return "", fileFailure("resolve absolute store path", err)
	}
	return absolute, nil
}

// Close releases this handle's ownership and leaves the fixed lock file in place.
// Repeated calls are harmless.
func (s *Store) Close() error {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.lock == nil {
		return nil
	}
	lock := s.lock
	s.phase = phaseClosed
	s.challenge = nil
	s.epoch = nil
	s.session = nil
	if cancel := s.adminCancel; cancel != nil {
		cancel()
	}
	s.lock = nil
	s.snapshotImage = snapshotImage{}
	s.pending = nil
	s.blocked = nil
	s.fault = storeFault{}
	if err := lock.Close(); err != nil {
		return failure(kindIO, "close state.lock", err)
	}
	return nil
}
