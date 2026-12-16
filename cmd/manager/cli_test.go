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
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCLIExitCodes(t *testing.T) {
	const childEnv = "ORCHESTRATOR_MANAGER_CLI_TEST_CHILD"
	if os.Getenv(childEnv) == "1" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		return
	}

	for _, tt := range []struct {
		name           string
		args           []string
		env            []string
		wantCode       int
		wantDiagnostic string
		wantUsage      bool
		wantJSON       bool
		occupiedPort   bool
	}{
		{name: "help", args: []string{"-h"}, wantUsage: true},
		{
			name: "help before environment validation", args: []string{"-h"}, wantUsage: true,
			env: []string{"ORCHESTRATOR_MANAGER_TOKEN="},
		},
		{
			name: "missing agent token", args: []string{"-auth=bearer", "-log-format=json", "-listen=malformed"},
			env:      []string{"ORCHESTRATOR_MANAGER_TOKEN=secret-marker-manager"},
			wantCode: 1, wantJSON: true, wantDiagnostic: "ORCHESTRATOR_AGENT_TOKEN",
		},
		{
			name: "invalid agent timeout", args: []string{"-auth=bearer", "-log-format=json", "-listen=malformed"},
			env: []string{
				"ORCHESTRATOR_MANAGER_TOKEN=secret-marker-manager",
				"ORCHESTRATOR_AGENT_TOKEN=secret-marker-agent",
				"ORCHESTRATOR_AGENT_TIMEOUT=secret-marker-timeout",
			},
			wantCode: 1, wantJSON: true, wantDiagnostic: "ORCHESTRATOR_AGENT_TIMEOUT",
		},
		{
			name: "reject insecure endpoint", args: []string{"-auth=bearer", "-log-format=json", "-listen=127.0.0.1:0"},
			env: []string{
				"ORCHESTRATOR_MANAGER_TOKEN=secret-marker-manager",
				"ORCHESTRATOR_AGENT_TOKEN=secret-marker-agent",
				"ORCHESTRATOR_AGENT_URL=http://secret-marker-agent.example",
			},
			wantCode: 1, wantJSON: true, wantDiagnostic: "ORCHESTRATOR_AGENT_URL",
		},
		{
			name: "unknown flag", args: []string{"-unknown"}, wantCode: 2, wantUsage: true,
			wantDiagnostic: "invalid command-line arguments",
		},
		{
			name: "invalid log option", args: []string{"-log-level=invalid", "-log-format=json"}, wantCode: 1,
			wantDiagnostic: "invalid -log-level",
		},
		{
			name: "invalid address", args: []string{"-listen=malformed", "-log-format=json"}, wantCode: 1,
			wantJSON: true, wantDiagnostic: "invalid listen address",
		},
		{
			name: "token without method", env: []string{"ORCHESTRATOR_MANAGER_TOKEN=secret-marker"}, args: []string{"-log-format=json"},
			wantCode: 1, wantDiagnostic: "explicit bearer", wantJSON: true,
		},
		{
			name: "missing token file", args: []string{"-log-format=json", "-auth=bearer", "-agent-token-file=/missing/secret-marker"},
			wantCode: 1, wantDiagnostic: "ORCHESTRATOR_AGENT_TOKEN_FILE", wantJSON: true,
		},
		{
			name: "raw token flag", args: []string{"-manager-token=secret-marker"},
			wantCode: 2, wantDiagnostic: "invalid command-line arguments", wantUsage: true,
		},
		{
			name: "duplicate auth", args: []string{"-auth=none", "-auth=secret-marker"},
			wantCode: 2, wantDiagnostic: "invalid command-line arguments", wantUsage: true,
		},
		{
			name: "remote without mode", args: []string{"-agent-url=http://agent:8091", "-log-format=json"},
			wantCode: 1, wantDiagnostic: "ORCHESTRATOR_AGENT_URL", wantJSON: true,
		},
		{
			name: "swallowed credential flag", args: []string{"-log-format=json", "-listen=-manager-token=secret-marker"},
			wantCode: 1, wantJSON: true, wantDiagnostic: "invalid listen address",
		},
		{
			name: "missing listen value before token", args: []string{"-listen", "-manager-token=secret-marker"},
			wantCode: 2, wantUsage: true, wantDiagnostic: "invalid command-line arguments",
		},
		{name: "occupied port", wantCode: 1, wantJSON: true, occupiedPort: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			args, diagnostic := tt.args, tt.wantDiagnostic
			if tt.occupiedPort {
				listener, err := net.Listen("tcp", "127.0.0.1:0")
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				address := listener.Addr().String()
				args = []string{"-listen", address, "-log-format=json"}
				diagnostic = "listen on " + address
			}

			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], append([]string{"-test.run=^TestCLIExitCodes$", "--"}, args...)...)
			env := slices.DeleteFunc(os.Environ(), func(s string) bool { return strings.HasPrefix(s, "ORCHESTRATOR_") })
			child.Env = append(append(env, childEnv+"=1"), tt.env...)
			var stderr bytes.Buffer
			child.Stderr = &stderr

			err := child.Run()
			if strings.Contains(stderr.String(), "secret-marker") {
				t.Fatal("environment value leaked in Manager output")
			}
			if ctx.Err() != nil {
				t.Fatalf("Manager subprocess exceeded its deadline: %v\n%s", ctx.Err(), &stderr)
			}
			var code int
			if err != nil {
				var exitErr *exec.ExitError
				if !errors.As(err, &exitErr) {
					t.Fatalf("run Manager subprocess: %v", err)
				}
				code = exitErr.ExitCode()
			}
			if code != tt.wantCode {
				t.Fatalf("Manager exit code = %d, want %d\n%s", code, tt.wantCode, &stderr)
			}

			if tt.wantJSON {
				var record struct {
					Level     string `json:"level"`
					Component string `json:"component"`
					Event     string `json:"event"`
					Error     string `json:"error"`
				}
				if err := json.Unmarshal(stderr.Bytes(), &record); err != nil {
					t.Fatalf("want exactly one JSON error record: %v\n%s", err, &stderr)
				}
				if record.Level != "ERROR" || record.Component != "manager" ||
					record.Event != "application.failed" || !strings.Contains(record.Error, diagnostic) {
					t.Errorf("unexpected final error log: %+v", record)
				}
				return
			}

			output := stderr.String()
			if tt.wantUsage {
				if strings.Count(output, "Usage of ") != 1 || !strings.Contains(output, "-listen string") {
					t.Errorf("stderr = %q, want a single usage message", output)
				}
				if diagnostic != "" && strings.Count(output, diagnostic) != 1 {
					t.Errorf("stderr = %q, want a single %q diagnostic", output, diagnostic)
				}
				return
			}
			line := strings.TrimSpace(output)
			if !strings.HasPrefix(line, diagnostic) || strings.Contains(line, "\n") {
				t.Errorf("stderr = %q, want a single plain diagnostic starting with %q", output, diagnostic)
			}
		})
	}
}
