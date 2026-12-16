package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

func TestParseConfig(t *testing.T) {
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "defaults", want: "127.0.0.1:8080"},
		{name: "listen override", args: []string{"-listen", "localhost:0"}, want: "localhost:0"},
		{name: "empty override", args: []string{"-listen="}, want: ""},
		{name: "last listen wins", args: []string{"-listen", "malformed", "--listen=[::1]:0"}, want: "[::1]:0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConfig("manager", tt.args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			want := config{
				ListenAddress:     tt.want,
				ReadHeaderTimeout: 5 * time.Second,
				ShutdownTimeout:   10 * time.Second,
				LogLevel:          "info",
				LogFormat:         "text",
			}
			if got != want {
				t.Error("unexpected CLI configuration")
			}
		})
	}
}

func TestRejectedCLIArguments(t *testing.T) {
	for _, args := range [][]string{
		{"-listen", "-auth=bearer", "-listen=127.0.0.1:0"},
		{"-log-level", "--auth=bearer", "-log-level=info"},
		{"-log-format", "-agent-token-file=/example", "-log-format=json"},
		{"--", "-listen", ":0"},
		{"positional", "-listen", ":0"},
		{"-listen=:0", "--", "-listen=:9000"},
		{"ignored", "-auth=bearer"},
		{"-auth=none", "-auth=bearer"},
		{"-agent-token-file=/x", "-agent-token-file=/y"},
	} {
		if _, err := parseConfig("service", args, io.Discard); err == nil {
			t.Errorf("accepted %q", args)
		}
	}
}

func testInbound(t *testing.T, mode httpauth.Mode, token string) httpauth.Inbound {
	t.Helper()
	in, err := httpauth.NewInbound(mode, token)
	if err != nil {
		t.Fatal(err)
	}
	return in
}

func TestLoadEnvironment(t *testing.T) {
	const (
		auth         = "ORCHESTRATOR_AUTH"
		managerToken = "ORCHESTRATOR_MANAGER_TOKEN"
		agentToken   = "ORCHESTRATOR_AGENT_TOKEN"
		agentURL     = "ORCHESTRATOR_AGENT_URL"
		timeout      = "ORCHESTRATOR_AGENT_TIMEOUT"
	)
	noneOut, err := httpauth.NewOutbound(httpauth.None, "")
	if err != nil {
		t.Fatal(err)
	}
	bearerOut, err := httpauth.NewOutbound(httpauth.Bearer, "agent-token")
	if err != nil {
		t.Fatal(err)
	}
	defaults := config{inbound: testInbound(t, httpauth.None, ""), outbound: noneOut, AgentURL: "http://127.0.0.1:8091", AgentTimeout: 2 * time.Second}
	for _, tt := range []struct {
		name    string
		env     map[string]string
		want    config
		wantErr bool
	}{
		{name: "unconfigured", want: defaults},
		{name: "tokens without auth", env: map[string]string{managerToken: "manager-token", agentToken: "agent-token"}, wantErr: true},
		{name: "none with token", env: map[string]string{auth: "none", managerToken: "manager-token"}, wantErr: true},
		{name: "empty auth", env: map[string]string{auth: ""}, wantErr: true},
		{name: "missing both", env: map[string]string{auth: "bearer"}, wantErr: true},
		{
			name: "defaults", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token"},
			want: config{inbound: testInbound(t, httpauth.Bearer, "manager-token"), outbound: bearerOut, authExplicit: true, AgentURL: "http://127.0.0.1:8091", AgentTimeout: 2 * time.Second},
		},
		{
			name: "overrides",
			env:  map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", agentURL: "http://localhost:9001", timeout: "350ms"},
			want: config{inbound: testInbound(t, httpauth.Bearer, "manager-token"), outbound: bearerOut, authExplicit: true, AgentURL: "http://localhost:9001", AgentTimeout: 350 * time.Millisecond},
		},
		{name: "missing agent token", env: map[string]string{auth: "bearer", managerToken: "manager-token"}, wantErr: true},
		{name: "missing manager token", env: map[string]string{auth: "bearer", agentToken: "agent-token"}, wantErr: true},
		{name: "empty URL alone", env: map[string]string{agentURL: ""}, wantErr: true},
		{name: "timeout alone", env: map[string]string{timeout: "1s"}, want: config{inbound: defaults.inbound, outbound: noneOut, AgentURL: defaults.AgentURL, AgentTimeout: time.Second}},
		{name: "empty manager token", env: map[string]string{auth: "bearer", managerToken: "", agentToken: "agent-token"}, wantErr: true},
		{name: "empty agent token", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: ""}, wantErr: true},
		{name: "invalid manager token", env: map[string]string{auth: "bearer", managerToken: "invalid token", agentToken: "agent-token"}, wantErr: true},
		{name: "invalid agent token", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "invalid token"}, wantErr: true},
		{name: "same token", env: map[string]string{auth: "bearer", managerToken: "same-token", agentToken: "same-token"}, wantErr: true},
		{name: "empty URL", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", agentURL: ""}, wantErr: true},
		{name: "empty timeout", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", timeout: ""}, wantErr: true},
		{name: "zero timeout", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", timeout: "0s"}, wantErr: true},
		{name: "negative timeout", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", timeout: "-1s"}, wantErr: true},
		{name: "invalid timeout", env: map[string]string{auth: "bearer", managerToken: "manager-token", agentToken: "agent-token", timeout: "invalid-duration"}, wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cfg config
			err := cfg.loadEnvironment(func(key string) (string, bool) {
				value, ok := tt.env[key]
				return value, ok
			})
			if (err != nil) != tt.wantErr {
				t.Fatalf("loadEnvironment() error present = %t, want %t", err != nil, tt.wantErr)
			}
			if err != nil {
				for key, value := range tt.env {
					if key != auth && value != "" && strings.Contains(err.Error(), value) {
						t.Fatal("loadEnvironment() exposed an environment value")
					}
				}
			}
			if cfg != tt.want {
				t.Error("unexpected Manager configuration after loading environment")
			}
		})
	}
}

func TestConfigAuthenticatedListenAddress(t *testing.T) {
	cfg, err := parseConfig("manager", nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.authExplicit = true
	cfg.inbound = testInbound(t, httpauth.Bearer, "manager-token")
	cfg.AgentURL = "http://127.0.0.1:8091"
	cfg.AgentTimeout = 2 * time.Second
	for _, address := range []string{"127.0.0.1:0", "[::1]:0", "localhost:0"} {
		cfg.ListenAddress = address
		if err := cfg.validate(); err != nil {
			t.Errorf("validate() rejected loopback address %q: %v", address, err)
		}
		if address == "localhost:0" && cfg.ListenAddress != "127.0.0.1:0" {
			t.Error("authenticated listener must not resolve localhost via DNS")
		}
	}
	for _, address := range []string{"", ":0", "0.0.0.0:0", "[::]:0", "192.0.2.1:0", "example.test:0"} {
		cfg.ListenAddress = address
		if err := cfg.validate(); err == nil {
			t.Errorf("validate() accepted non-loopback address %q", address)
		}
	}
}

func TestParseConfigLoggingFlags(t *testing.T) {
	for _, tt := range []struct {
		name       string
		args       []string
		wantLevel  string
		wantFormat string
	}{
		{name: "overrides", args: []string{"--log-level=debug", "-log-format", "json"}, wantLevel: "debug", wantFormat: "json"},
		{name: "explicit empty options", args: []string{"-log-level=", "-log-format="}},
		{name: "last options win", args: []string{"-log-level=warn", "-log-format=json", "-log-level=error", "-log-format=text"}, wantLevel: "error", wantFormat: "text"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConfig("manager", tt.args, io.Discard)
			if err != nil {
				t.Fatal(err)
			}
			if got.LogLevel != tt.wantLevel || got.LogFormat != tt.wantFormat {
				t.Errorf("logging options = %q/%q, want %q/%q", got.LogLevel, got.LogFormat, tt.wantLevel, tt.wantFormat)
			}
		})
	}
}

func TestParseConfigReportsFlagErrors(t *testing.T) {
	tests := []struct {
		name           string
		args           []string
		wantHelp       bool
		wantDiagnostic string
	}{
		{name: "help", args: []string{"-h"}, wantHelp: true, wantDiagnostic: "Manager HTTP listen address"},
		{name: "help before validation", args: []string{"-listen", "malformed", "-h"}, wantHelp: true, wantDiagnostic: "Manager HTTP listen address"},
		{name: "unknown flag", args: []string{"-unknown"}, wantDiagnostic: "invalid command-line arguments"},
		{name: "missing listen value", args: []string{"-listen"}, wantDiagnostic: "invalid command-line arguments"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			_, err := parseConfig("test-manager", tt.args, &output)
			if err == nil || errors.Is(err, flag.ErrHelp) != tt.wantHelp {
				t.Errorf("parseConfig() error = %v, want flag.ErrHelp = %t", err, tt.wantHelp)
			}
			got := output.String()
			if strings.Count(got, "Usage of test-manager:") != 1 || !strings.Contains(got, tt.wantDiagnostic) {
				t.Errorf("diagnostic = %q, want one usage message and %q", got, tt.wantDiagnostic)
			}
			if tt.wantHelp && (!strings.Contains(got, "-log-level string") || !strings.Contains(got, "-log-format string")) {
				t.Errorf("diagnostic = %q, want logging flags in usage", got)
			}
		})
	}
}

func TestConfigValidateAcceptsListenAddress(t *testing.T) {
	for _, address := range []string{
		"127.0.0.1:", "127.0.0.1:0", "[::1]:0", "localhost:http",
	} {
		t.Run("listen="+address, func(t *testing.T) {
			cfg := config{inbound: testInbound(t, httpauth.None, ""), ListenAddress: address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
			if err := cfg.validate(); err != nil {
				t.Errorf("validate() rejected %q: %v", address, err)
			}
		})
	}
}

func TestConfigValidateRejectsInvalidListenAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "[::1]", "127.0.0.1:-1", "127.0.0.1:65536"} {
		t.Run(address, func(t *testing.T) {
			cfg := config{inbound: testInbound(t, httpauth.None, ""), ListenAddress: address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
			err := cfg.validate()
			var cause *net.AddrError
			if !errors.As(err, &cause) {
				t.Errorf("validate() error for %q = %v, want wrapped *net.AddrError", address, err)
			}
		})
	}
}

func TestConfigValidateRejectsNonPositiveTimeouts(t *testing.T) {
	tests := []struct {
		name              string
		readHeaderTimeout time.Duration
		shutdownTimeout   time.Duration
	}{
		{name: "zero header timeout", readHeaderTimeout: 0, shutdownTimeout: time.Second},
		{name: "negative header timeout", readHeaderTimeout: -time.Second, shutdownTimeout: time.Second},
		{name: "zero shutdown timeout", readHeaderTimeout: time.Second, shutdownTimeout: 0},
		{name: "negative shutdown timeout", readHeaderTimeout: time.Second, shutdownTimeout: -time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{
				inbound:           testInbound(t, httpauth.None, ""),
				ListenAddress:     "127.0.0.1:0",
				ReadHeaderTimeout: tt.readHeaderTimeout,
				ShutdownTimeout:   tt.shutdownTimeout,
			}
			if err := cfg.validate(); err == nil {
				t.Error("validate() accepted a non-positive timeout")
			}
		})
	}
}

func TestManagerFileFlagsAndOverrides(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, "agent")
	manager := filepath.Join(dir, "manager")
	for path, contents := range map[string]string{agent: "agent-token\n", manager: "manager-token\r\n"} {
		if err := os.WriteFile(path, []byte(contents), 0600); err != nil {
			t.Fatal(err)
		}
	}
	env := map[string]string{
		"ORCHESTRATOR_AUTH":               "none",
		"ORCHESTRATOR_MANAGER_TOKEN_FILE": "invalid",
		"ORCHESTRATOR_AGENT_TOKEN_FILE":   "invalid",
		"ORCHESTRATOR_AGENT_URL":          "",
		"ORCHESTRATOR_AGENT_TIMEOUT":      "-1s",
	}
	lookup := func(key string) (string, bool) { v, ok := env[key]; return v, ok }
	for _, same := range []bool{false, true} {
		agentPath := agent
		if same {
			agentPath = manager
		}
		cfg, err := parseConfig("manager", []string{
			"-auth=bearer", "-manager-token-file", manager, "-agent-token-file", agentPath,
			"-agent-url=http://localhost:8091", "-agent-timeout=700ms",
		}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		err = cfg.loadEnvironment(lookup)
		if same {
			if err == nil || !strings.Contains(err.Error(), "must differ") {
				t.Fatal("same file token accepted")
			}
			continue
		}
		if err != nil {
			t.Fatal(err)
		}
		out, err := httpauth.NewOutbound(httpauth.Bearer, "agent-token")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.inbound != testInbound(t, httpauth.Bearer, "manager-token") || cfg.outbound != out ||
			!cfg.authExplicit || cfg.AgentURL != "http://localhost:8091" || cfg.AgentTimeout != 700*time.Millisecond {
			t.Fatal("CLI overrides or service credential isolation failed")
		}
	}
}

func TestManagerExplicitRemoteListener(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		cfg, err := parseConfig("manager", []string{"-listen=0.0.0.0:0"}, io.Discard)
		if err != nil {
			t.Fatal(err)
		}
		if err := cfg.loadEnvironment(func(key string) (string, bool) {
			if key == "ORCHESTRATOR_AUTH" && explicit {
				return "none", true
			}
			return "", false
		}); err != nil {
			t.Fatal(err)
		}
		if err := cfg.validate(); (err == nil) != explicit || cfg.remoteListen != explicit {
			t.Errorf("explicit %t: %v", explicit, err)
		}
	}
}
