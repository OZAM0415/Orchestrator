//go:build !linux || android

package main

import (
	"context"
	"errors"
	"fmt"
	"io"
)

func run(context.Context, invocation, io.Writer) error {
	return fmt.Errorf("local State Store management requires Linux: %w", errors.ErrUnsupported)
}
