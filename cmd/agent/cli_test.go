package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"net"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

const agentCLIChildEnv = "ORCHESTRATOR_AGENT_CLI_TEST_CHILD"

func TestCLIExitCodes(t *testing.T) {
	if os.Getenv(agentCLIChildEnv) == "1" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		return
	}

	t.Run("help", func(t *testing.T) {
		stderr := runAgentCLI(t, 0, "-h")
		if !strings.HasPrefix(stderr, "Usage of ") || strings.Count(stderr, "Usage of ") != 1 {
			t.Errorf("expected one usage message, got %q", stderr)
		}
	})

	for _, tt := range []struct {
		name       string
		flag       string
		diagnostic string
	}{
		{name: "unknown flag", flag: "-unknown", diagnostic: "flag provided but not defined: -unknown"},
		{name: "missing flag value", flag: "-listen", diagnostic: "flag needs an argument: -listen"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stderr := runAgentCLI(t, 2, tt.flag)
			if strings.Count(stderr, tt.diagnostic) != 1 || strings.Count(stderr, "Usage of ") != 1 {
				t.Errorf("expected one diagnostic and usage message, got %q", stderr)
			}
		})
	}

	t.Run("invalid logging option", func(t *testing.T) {
		stderr := strings.TrimSpace(runAgentCLI(t, 1, "-log-level", "invalid", "-log-format", "json"))
		if !strings.HasPrefix(stderr, "invalid -log-level") || strings.Contains(stderr, "\n") {
			t.Errorf("expected one plain logging diagnostic, got %q", stderr)
		}
	})

	t.Run("invalid listen address", func(t *testing.T) {
		stderr := runAgentCLI(t, 1, "-log-format", "json", "-listen", "localhost")
		checkAgentCLIError(t, stderr, `invalid listen address "localhost"`)
	})

	t.Run("occupied listen address", func(t *testing.T) {
		listener, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = listener.Close() })
		address := listener.Addr().String()
		stderr := runAgentCLI(t, 1, "-log-format", "json", "-listen", address)
		checkAgentCLIError(t, stderr, "listen on "+address)
	})
}

func agentCLICommand(ctx context.Context, args ...string) *exec.Cmd {
	childArgs := append([]string{"-test.run=^TestCLIExitCodes$", "--"}, args...)
	child := exec.CommandContext(ctx, os.Args[0], childArgs...)
	child.Env = append(os.Environ(), agentCLIChildEnv+"=1")
	return child
}

func runAgentCLI(t *testing.T, wantCode int, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()

	child := agentCLICommand(ctx, args...)
	var stderr bytes.Buffer
	child.Stderr = &stderr
	err := child.Run()
	if ctx.Err() != nil {
		t.Fatalf("Agent %q exceeded the test timeout: %v\n%s", args, ctx.Err(), &stderr)
	}
	if err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) {
			t.Fatalf("run Agent %q: %v\n%s", args, err, &stderr)
		}
	}
	if got := child.ProcessState.ExitCode(); got != wantCode {
		t.Fatalf("Agent %q exited with %d, want %d\n%s", args, got, wantCode, &stderr)
	}
	return stderr.String()
}

func checkAgentCLIError(t *testing.T, stderr, cause string) {
	t.Helper()
	var record struct {
		Level     string `json:"level"`
		Component string `json:"component"`
		Event     string `json:"event"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal([]byte(stderr), &record); err != nil {
		t.Fatalf("expected one JSON error record, got %q: %v", stderr, err)
	}
	if record.Level != "ERROR" || record.Component != "agent" || record.Event != "application.failed" ||
		!strings.Contains(record.Error, cause) {
		t.Errorf("got %+v, want Agent application.failed error containing %q", record, cause)
	}
}
