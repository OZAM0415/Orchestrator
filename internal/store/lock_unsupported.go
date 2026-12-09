//go:build (!linux || android) && (!darwin || ios)

package store

import (
	"errors"
	"os"
)

const fileLockingSupported = false

func openStoreFile(string, int, os.FileMode) (*os.File, error) {
	return nil, errors.ErrUnsupported
}

func lockStoreFile(*os.File) error {
	return errors.ErrUnsupported
}
