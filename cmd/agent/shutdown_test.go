//go:build unix

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestAgentGracefulShutdown(t *testing.T) {
	const childEnv = "ORCHESTRATOR_AGENT_SHUTDOWN_TEST_CHILD"
	if os.Getenv(childEnv) == "1" {
		os.Args = append([]string{os.Args[0]}, flag.Args()...)
		main()
		return
	}

	for _, tt := range []struct {
		signal os.Signal
		level  string
	}{
		{signal: os.Interrupt, level: "info"},
		{signal: syscall.SIGTERM, level: "error"},
	} {
		t.Run(tt.signal.String(), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
			defer cancel()

			listener, err := net.Listen("tcp", "127.0.0.1:0")
			if err != nil {
				t.Fatal(err)
			}
			address := listener.Addr().String()
			if err := listener.Close(); err != nil {
				t.Fatal(err)
			}

			child := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestAgentGracefulShutdown$", "--",
				"-listen", address, "-log-level", tt.level, "-log-format", "json")
			child.Env = append(os.Environ(), childEnv+"=1")
			var stderr bytes.Buffer
			child.Stderr = &stderr
			if err := child.Start(); err != nil {
				t.Fatal(err)
			}
			done := make(chan struct{})
			var waitErr error
			go func() {
				waitErr = child.Wait()
				close(done)
			}()
			defer func() {
				_ = child.Process.Kill()
				<-done
			}()

			if err := waitForAgentHealthy(ctx, address, done); err != nil {
				_ = child.Process.Kill()
				<-done
				t.Fatalf("waiting for Agent health: %v, process result %v\n%s", err, waitErr, &stderr)
			}
			if err := child.Process.Signal(tt.signal); err != nil {
				t.Fatal(err)
			}
			<-done
			if waitErr != nil {
				t.Fatalf("Agent exited with %v after %s\n%s", waitErr, tt.signal, &stderr)
			}
			if tt.level == "error" {
				if stderr.Len() != 0 {
					t.Errorf("Agent logged at level error during successful startup and shutdown\n%s", &stderr)
				}
				return
			}
			checkAgentLifecycleLogs(t, &stderr, address)
		})
	}
}

func waitForAgentHealthy(ctx context.Context, address string, done <-chan struct{}) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+address+"/healthz", nil)
	if err != nil {
		return err
	}
	client := &http.Client{Timeout: 100 * time.Millisecond}
	ticker := time.NewTicker(20 * time.Millisecond)
	defer ticker.Stop()

	for {
		resp, err := client.Do(req)
		if err == nil {
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return nil
			}
		}
		select {
		case <-done:
			return errors.New("process exited before becoming healthy")
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
		}
	}
}

func checkAgentLifecycleLogs(t *testing.T, output io.Reader, address string) {
	t.Helper()
	decoder := json.NewDecoder(output)
	for _, event := range []string{"server.started", "server.shutdown.started", "server.shutdown.completed"} {
		var record struct {
			Time      time.Time `json:"time"`
			Level     string    `json:"level"`
			Message   string    `json:"msg"`
			Component string    `json:"component"`
			Event     string    `json:"event"`
			Address   string    `json:"address"`
			TimeoutMS int64     `json:"timeout_ms"`
		}
		if err := decoder.Decode(&record); err != nil {
			t.Fatalf("decode log for %s: %v", event, err)
		}
		if record.Time.IsZero() || record.Level != "INFO" || record.Message == "" ||
			record.Component != "agent" || record.Event != event {
			t.Errorf("unexpected log for %s: %+v", event, record)
		}
		if event == "server.started" && record.Address != address {
			t.Errorf("startup address = %q, want %q", record.Address, address)
		}
		if event == "server.shutdown.started" && record.TimeoutMS != 10000 {
			t.Errorf("shutdown timeout_ms = %d, want 10000", record.TimeoutMS)
		}
	}
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		t.Errorf("unexpected data after lifecycle logs: %v, error %v", extra, err)
	}
}
