// Package serviceconfig shares startup checks for the two HTTP commands.
package serviceconfig

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"strings"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/httpserver"
)

// Option distinguishes an explicit empty CLI argument from a missing one.
type Option struct {
	value string
	set   bool
}

func (o *Option) Bind(fs *flag.FlagSet, name, usage string) {
	fs.Func(name, usage, func(value string) error {
		if o.set {
			return errors.New("duplicate option")
		}
		o.value, o.set = value, true
		return nil
	})
}

func (o Option) Resolve(lookup func(string) (string, bool), key string) (string, bool) {
	if o.set {
		return o.value, true
	}
	return lookup(key)
}

// Parse never echoes arbitrary flags, paths, or values in diagnostics.
func Parse(fs *flag.FlagSet, args []string, output io.Writer) error {
	fs.SetOutput(io.Discard)
	err := fs.Parse(args)
	if err == nil && fs.NArg() == 0 && !missingValue(fs, args) {
		return nil
	}
	if !errors.Is(err, flag.ErrHelp) {
		err = errors.New("invalid command-line arguments")
		fmt.Fprintln(output, err)
	}
	fs.SetOutput(output)
	fs.Usage()
	return err
}

// All service flags require a value. The flag package accepts a following
// option as a value, which could hide -auth if a later flag overwrites it.
func missingValue(fs *flag.FlagSet, args []string) bool {
	for i := 0; i+1 < len(args); i++ {
		arg := args[i]
		if strings.HasPrefix(arg, "-") && fs.Lookup(strings.TrimLeft(arg, "-")) != nil &&
			strings.HasPrefix(args[i+1], "-") {
			return true
		}
	}
	return false
}

func AuthMode(option Option, lookup func(string) (string, bool)) (httpauth.Mode, bool, error) {
	value, explicit := option.Resolve(lookup, "ORCHESTRATOR_AUTH")
	if !explicit {
		return httpauth.None, false, nil
	}
	mode, err := httpauth.ParseMode(value)
	return mode, true, err
}

// Token resolves the file option before checking for a conflicting raw secret.
func Token(mode httpauth.Mode, key string, file Option, lookup func(string) (string, bool)) (string, error) {
	raw, supplied := lookup(key)
	path, fromFile := file.Resolve(lookup, key+"_FILE")
	if mode == httpauth.None {
		if supplied || fromFile {
			return "", fmt.Errorf("%s credentials require explicit bearer authentication", key)
		}
		return "", nil
	}
	if mode != httpauth.Bearer || supplied == fromFile {
		return "", fmt.Errorf("bearer requires exactly one of %s or %s_FILE", key, key)
	}
	if fromFile {
		token, err := httpauth.ReadTokenFile(path)
		if err != nil {
			return "", fmt.Errorf("load %s_FILE: %w", key, err)
		}
		return token, nil
	}
	if !httpauth.ValidBearerToken(raw) {
		return "", fmt.Errorf("%s must be a valid bearer token", key)
	}
	return raw, nil
}

// Network parser errors may contain arbitrary command-line input.
type addressError struct{ cause error }

func (e *addressError) Error() string { return "invalid listen address" }
func (e *addressError) Unwrap() error { return e.cause }

// ListenAddress validates an HTTP listener before any socket is opened.
// The returned remote flag controls the warning and the local Host guard.
func ListenAddress(address string, mode httpauth.Mode, explicit bool) (string, bool, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return "", false, &addressError{err}
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		return "", false, &addressError{err}
	}
	if local, ok := httpserver.LoopbackHost(host); ok {
		return net.JoinHostPort(local, port), false, nil
	}
	if net.ParseIP(host) == nil {
		return "", false, &addressError{&net.AddrError{Err: "listen host must be an IP address or localhost", Addr: address}}
	}
	if mode != httpauth.None || !explicit {
		return "", false, errors.New("non-loopback HTTP listener requires explicit none authentication")
	}
	return net.JoinHostPort(host, port), true, nil
}

// WarnRemote records the actual unauthenticated exposure once per direction.
func WarnRemote(logger *slog.Logger, mode httpauth.Mode, listener, agent bool) {
	if mode != httpauth.None {
		return
	}
	warn := func(direction string) {
		logger.Warn("Unauthenticated non-loopback HTTP", "event", "auth.unauthenticated_remote", "direction", direction, "mode", mode)
	}
	if listener {
		warn("inbound")
	}
	if agent {
		warn("outbound")
	}
}
