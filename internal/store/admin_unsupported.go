//go:build !linux || android

package store

import (
	"context"
	"errors"
)

// ServeLocalAdmin is unavailable without the Linux peer-credential adapter.
func (s *Store) ServeLocalAdmin(context.Context, LocalAdminOptions) error {
	return failure(kindUnsupportedPlatform, "serve local management", errors.ErrUnsupported)
}
