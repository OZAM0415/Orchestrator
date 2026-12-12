// Command storectl serves and uses local-only State Store management.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
)

type invocation struct {
	action     string
	statePath  string
	socketPath string
	peerUID    uint32
}

func main() {
	options, err := parseInvocation(os.Args[1:], os.Stderr)
	switch {
	case errors.Is(err, flag.ErrHelp):
		return
	case err != nil:
		fmt.Fprintln(os.Stderr, err)
		os.Exit(2)
	}
	if err := run(context.Background(), options, os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func parseInvocation(args []string, stderr io.Writer) (invocation, error) {
	usage := func() { fmt.Fprintln(stderr, "Usage: storectl {serve|diagnose|approve|recover} [options]") }
	if len(args) == 0 {
		usage()
		return invocation{}, errors.New("a local management command is required")
	}
	options := invocation{action: args[0]}
	if options.action == "--help" || options.action == "-h" {
		usage()
		return invocation{}, flag.ErrHelp
	}
	flags := flag.NewFlagSet("storectl "+options.action, flag.ContinueOnError)
	flags.SetOutput(stderr)
	flags.StringVar(&options.socketPath, "socket", "", "absolute local management socket pathname")
	defaultUID := uint(max(os.Geteuid(), 0))
	var uid *uint
	switch options.action {
	case "serve":
		flags.StringVar(&options.statePath, "store", "", "existing State Store directory")
		uid = flags.Uint("operator-uid", defaultUID, "authorized local operator's UID")
	case "diagnose", "approve", "recover":
		uid = flags.Uint("server-uid", defaultUID, "expected State Store server UID")
	default:
		usage()
		return invocation{}, errors.New("unrecognized local management command")
	}
	if err := flags.Parse(args[1:]); err != nil {
		return invocation{}, err
	}
	if flags.NArg() != 0 || !filepath.IsAbs(options.socketPath) || *uid > math.MaxUint32 {
		return invocation{}, errors.New("an absolute socket pathname and a valid UID are required")
	}
	if options.action == "serve" && options.statePath == "" {
		return invocation{}, errors.New("serve requires an existing State Store path")
	}
	options.peerUID = uint32(*uid)
	return options, nil
}
