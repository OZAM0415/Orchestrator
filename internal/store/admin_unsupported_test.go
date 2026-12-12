//go:build !linux || android

package store

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalAdminUnsupportedLeavesPathAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "local.sock")
	var handle Store
	if err := handle.ServeLocalAdmin(context.Background(), LocalAdminOptions{SocketPath: path}); !errors.Is(err, errors.ErrUnsupported) {
		t.Fatalf("expected unsupported local authorization, got %v", err)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unsupported local management touched the socket pathname: %v", err)
	}
	if !fileLockingSupported {
		if err := Create(path); !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("expected unsupported store creation, got %v", err)
		}
		if opened, err := Open(path); opened != nil || !errors.Is(err, errors.ErrUnsupported) {
			t.Fatalf("expected unsupported store open, got %v, %v", opened, err)
		}
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("unsupported store access touched the pathname: %v", err)
		}
	}
}
