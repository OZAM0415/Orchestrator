//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"errors"
	"os"
	"syscall"
)

const fileLockingSupported = true

func isOutOfSpace(err error) bool {
	cause, ok := err.(syscall.Errno)
	return ok && cause == syscall.ENOSPC
}

func openStoreFile(path string, flags int, mode os.FileMode) (*os.File, error) {
	// Nonblocking open prevents a FIFO from stalling validation if the entry changes.
	return os.OpenFile(path, flags|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, mode)
}

func lockStoreFile(file *os.File) error {
	for {
		err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		switch {
		case errors.Is(err, syscall.EINTR):
			continue
		case errors.Is(err, syscall.EWOULDBLOCK), errors.Is(err, syscall.EAGAIN):
			return failure(kindLocked, "acquire state.lock", err)
		case err != nil:
			return failure(kindIO, "acquire state.lock", err)
		default:
			return nil
		}
	}
}
