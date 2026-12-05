//go:build unix

package main

import (
	"bufio"
	"context"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestAgentGracefulShutdown(t *testing.T) {
	const childEnv = "ORCHESTRATOR_AGENT_SHUTDOWN_TEST_CHILD"
	if os.Getenv(childEnv) == "1" {
		cfg, err := parseConfig(os.Args[0], []string{"-listen", "127.0.0.1:0"}, os.Stderr)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.validate(); err != nil {
			t.Fatal(err)
		}
		if err := run(cfg); err != nil {
			t.Fatal(err)
		}
		return
	}

	for _, sig := range []os.Signal{os.Interrupt, syscall.SIGTERM} {
		t.Run(sig.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()
			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgentGracefulShutdown$")
			child.Env = append(os.Environ(), childEnv+"=1")
			stderr, err := child.StderrPipe()
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			defer func() {
				if child.ProcessState == nil {
					_ = child.Process.Kill()
					_ = child.Wait()
				}
			}()

			logs := bufio.NewReader(stderr)
			ready, err := logs.ReadString('\n')
			if err != nil || !strings.Contains(ready, "Agent listening on 127.0.0.1:") {
				t.Fatalf("waiting for Agent startup: got %q, error %v", ready, err)
			}
			if err := child.Process.Signal(sig); err != nil {
				t.Fatal(err)
			}

			output, err := io.ReadAll(logs)
			if err != nil {
				t.Fatal(err)
			}
			if err := child.Wait(); err != nil {
				t.Fatalf("Agent exited with %v after %s\n%s", err, sig, output)
			}
			for _, message := range []string{"Agent shutdown started (timeout 10s)", "Agent shutdown complete"} {
				if !strings.Contains(string(output), message) {
					t.Errorf("missing shutdown log %q\n%s", message, output)
				}
			}
		})
	}
}
