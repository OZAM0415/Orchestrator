package store

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
)

const (
	storeDirMode   = 0o700
	storeFileMode  = 0o600
	permissionBits = os.ModePerm | os.ModeSetuid | os.ModeSetgid | os.ModeSticky
	snapshotName   = "state.json"
	lockName       = "state.lock"
)

// fileOps is a call-scoped test boundary around publication and cleanup.
type fileOps struct {
	rename     func(string, string) error
	sync       func(*os.File) error
	close      func(*os.File) error
	write      func(*os.File, []byte) (int, error)
	createTemp func(string, string) (*os.File, error)
}

func (ops fileOps) withDefaults() fileOps {
	if ops.rename == nil {
		ops.rename = os.Rename
	}
	if ops.sync == nil {
		ops.sync = (*os.File).Sync
	}
	if ops.close == nil {
		ops.close = (*os.File).Close
	}
	if ops.write == nil {
		ops.write = (*os.File).Write
	}
	if ops.createTemp == nil {
		ops.createTemp = os.CreateTemp
	}
	return ops
}

func fileFailure(operation string, err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return failure(kindNotFound, operation, err)
	}
	if errors.Is(err, fs.ErrExist) {
		return failure(kindAlreadyExists, operation, err)
	}
	return failure(kindIO, operation, err)
}

func checkStoreDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fileFailure("inspect store directory", err)
	}
	if !info.IsDir() || info.Mode()&permissionBits != storeDirMode {
		return failure(kindInvalidFile, "check store directory type and permissions", nil)
	}
	return nil
}

func setNewDirectoryMode(path string) error {
	info, err := os.Lstat(path)
	if err != nil {
		return fileFailure("inspect new store directory", err)
	}
	if info.IsDir() && info.Mode()&permissionBits != storeDirMode {
		if err := os.Chmod(path, storeDirMode); err != nil {
			return fileFailure("set new store directory permissions", err)
		}
	}
	return checkStoreDirectory(path)
}

func setNewFileMode(file *os.File, operation string) error {
	info, err := file.Stat()
	if err != nil {
		return fileFailure(operation, err)
	}
	if !info.Mode().IsRegular() {
		return failure(kindInvalidFile, operation, nil)
	}
	if info.Mode()&permissionBits == storeFileMode {
		return nil
	}
	if err := file.Chmod(storeFileMode); err != nil {
		return fileFailure(operation, err)
	}
	info, err = file.Stat()
	if err != nil {
		return fileFailure(operation, err)
	}
	if info.Mode()&permissionBits != storeFileMode {
		return failure(kindInvalidFile, operation, nil)
	}
	return nil
}

func regularFileMetadata(path string, operation string) (os.FileInfo, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return nil, fileFailure(operation, err)
	}
	if !info.Mode().IsRegular() {
		return nil, failure(kindInvalidFile, operation, nil)
	}
	return info, nil
}

func openExistingRegular(path string, operation string, ops fileOps) (*os.File, os.FileInfo, error) {
	before, err := regularFileMetadata(path, operation)
	if err != nil {
		return nil, nil, err
	}
	file, err := openStoreFile(path, os.O_RDWR, 0)
	if err != nil {
		return nil, nil, fileFailure(operation, err)
	}
	info, err := file.Stat()
	switch {
	case err != nil:
		err = fileFailure(operation, err)
	case !info.Mode().IsRegular() || info.Mode()&permissionBits != storeFileMode || !os.SameFile(before, info):
		err = failure(kindInvalidFile, operation, nil)
	default:
		return file, info, nil
	}
	return nil, nil, addCleanupError(err, closeFile(file, operation, ops))
}

// openSnapshotImage validates from the open descriptor. The caller owns that
// same descriptor for synchronization and closing after a successful read.
func openSnapshotImage(path string, lockInfo os.FileInfo, ops fileOps) (*os.File, snapshotImage, error) {
	file, info, err := openExistingRegular(path, "open state.json", ops)
	if err != nil {
		return nil, snapshotImage{}, err
	}
	var image snapshotImage
	if os.SameFile(lockInfo, info) {
		err = failure(kindInvalidFile, "state.json must be separate from state.lock", nil)
	} else {
		var data []byte
		data, err = io.ReadAll(file)
		if err != nil {
			err = failure(kindIO, "read state.json", err)
		} else {
			image, err = decodeSnapshotImage(data)
		}
	}
	if err != nil {
		return nil, snapshotImage{}, addCleanupError(err, closeFile(file, "close state.json", ops))
	}
	return file, image, nil
}

// syncSnapshotFile consumes file and distinguishes Sync from Close failures.
func syncSnapshotFile(file *os.File, operation string, ops fileOps) (synced bool, result error) {
	defer func() {
		result = addCleanupError(result, closeFile(file, "close state.json", ops))
	}()
	if err := ops.sync(file); err != nil {
		return false, failure(kindIO, operation, err)
	}
	return true, nil
}

func closeFile(file *os.File, operation string, ops fileOps) error {
	if err := ops.close(file); err != nil {
		return failure(kindIO, operation, err)
	}
	return nil
}

func syncDirectory(path, operation string, ops fileOps) (synced bool, result error) {
	file, err := os.Open(path)
	if err != nil {
		return false, fileFailure(operation, err)
	}
	defer func() {
		result = addCleanupError(result, closeFile(file, "close directory after "+operation, ops))
	}()
	if err := ops.sync(file); err != nil {
		return false, failure(kindIO, operation, err)
	}
	return true, nil
}

type publication uint8

const (
	unpublished publication = iota
	uncertainPublication
	published
)

type publicationPhase uint8

const (
	publicationTempCreate publicationPhase = iota
	publicationTempPermissions
	publicationTempWrite
	publicationTempSync
	publicationTempClose
	publicationRename
	publicationDirectorySync
	publicationDirectoryClose
	publicationRecoveryFileSync
	publicationRecoveryFileClose
)

func (p publicationPhase) String() string {
	switch p {
	case publicationTempCreate:
		return "temporary file creation"
	case publicationTempPermissions:
		return "temporary file permissions"
	case publicationTempWrite:
		return "temporary file write"
	case publicationTempSync:
		return "temporary file sync"
	case publicationTempClose:
		return "temporary file close"
	case publicationRename:
		return "snapshot rename"
	case publicationDirectorySync:
		return "directory sync"
	case publicationDirectoryClose:
		return "directory close"
	case publicationRecoveryFileSync:
		return "recovery file sync"
	case publicationRecoveryFileClose:
		return "recovery file close"
	default:
		return "unknown publication step"
	}
}

func publishSnapshot(dir string, data []byte, ops fileOps) (publication, publicationPhase, error) {
	name, phase, err := writeTemporarySnapshot(dir, data, ops)
	if err != nil {
		return unpublished, phase, err
	}
	// The caller holds the fixed lock across publication.
	if err := ops.rename(name, filepath.Join(dir, snapshotName)); err != nil {
		return uncertainPublication, publicationRename, failure(kindIO, "rename temporary snapshot", err)
	}
	synced, err := syncDirectory(dir, "sync store directory after rename", ops)
	if !synced {
		return uncertainPublication, publicationDirectorySync, err
	}
	return published, publicationDirectoryClose, err
}

func writeTemporarySnapshot(dir string, data []byte, ops fileOps) (name string, phase publicationPhase, result error) {
	file, err := ops.createTemp(dir, "state-*.tmp")
	if err != nil {
		return "", publicationTempCreate, fileFailure("create temporary snapshot", err)
	}
	defer func() {
		result = addCleanupError(result, closeFile(file, "close temporary snapshot", ops))
	}()
	if err := setNewFileMode(file, "set temporary snapshot permissions"); err != nil {
		return "", publicationTempPermissions, err
	}
	n, err := ops.write(file, data)
	if err == nil && n != len(data) {
		err = io.ErrShortWrite
	}
	if err != nil {
		return "", publicationTempWrite, failure(kindIO, "write temporary snapshot", err)
	}
	if err := ops.sync(file); err != nil {
		return "", publicationTempSync, failure(kindIO, "sync temporary snapshot", err)
	}
	return file.Name(), publicationTempClose, nil
}
