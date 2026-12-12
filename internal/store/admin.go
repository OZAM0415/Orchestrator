package store

const (
	kindAdminProtocol     errorKind = "invalid_admin_request"
	kindAdminUnauthorized errorKind = "admin_unauthorized"
	kindAdminRunning      errorKind = "admin_already_running"
)

// LocalAdminOptions scopes access to a pathname socket in a private runtime
// directory and the configured operating account's kernel UID.
type LocalAdminOptions struct {
	SocketPath  string
	OperatorUID uint32
}
