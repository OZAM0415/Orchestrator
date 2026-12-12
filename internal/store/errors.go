package store

import "errors"

type errorKind string

const (
	kindAlreadyExists           errorKind = "already_exists"
	kindNotFound                errorKind = "not_found"
	kindLocked                  errorKind = "locked"
	kindUnsupportedPlatform     errorKind = "unsupported_platform"
	kindInvalidFile             errorKind = "invalid_file"
	kindInvalidFormat           errorKind = "invalid_format"
	kindChecksumMismatch        errorKind = "checksum_mismatch"
	kindUnsupportedSchema       errorKind = "unsupported_schema"
	kindInvalidSnapshot         errorKind = "invalid_snapshot"
	kindIO                      errorKind = "io"
	kindInitializationUncertain errorKind = "initialization_uncertain"
	kindInitializationCleanup   errorKind = "initialization_cleanup"
	kindInvalidCommand          errorKind = "invalid_command"
	kindStoreMismatch           errorKind = "store_mismatch"
	kindBaseConflict            errorKind = "base_conflict"
	kindTokenConflict           errorKind = "token_conflict"
	kindStoreBlocked            errorKind = "store_blocked"
	kindStoreClosed             errorKind = "store_closed"
	kindStoreNotReady           errorKind = "store_not_ready"
	kindApprovalInvalid         errorKind = "approval_invalid"
	kindRecoveryRequired        errorKind = "recovery_required"
	kindRevisionExhausted       errorKind = "revision_exhausted"
)

type storeError struct {
	kind      errorKind
	operation string
	cause     error
}

// Error reports only trusted context. Causes can contain persisted input.
func (e *storeError) Error() string {
	return "store " + e.operation + ": " + string(e.kind)
}

func (e *storeError) Kind() string  { return string(e.kind) }
func (e *storeError) Unwrap() error { return e.cause }

func failure(kind errorKind, operation string, cause error) error {
	return &storeError{kind: kind, operation: operation, cause: cause}
}

func withFailureKind(kind errorKind, err error) error {
	var detail *storeError
	if errors.As(err, &detail) {
		return failure(kind, detail.operation, err)
	}
	return failure(kind, "initialize snapshot", err)
}

func addCleanupError(result, cleanup error) error {
	if cleanup == nil {
		return result
	}
	if result == nil {
		return cleanup
	}
	var primary *storeError
	if errors.As(result, &primary) {
		return failure(primary.kind, primary.operation, errors.Join(result, cleanup))
	}
	return failure(kindIO, "release resources", errors.Join(result, cleanup))
}
