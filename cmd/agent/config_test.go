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
	for _, tt := range []struct {
		name string
		args []string
		want string
	}{
		{name: "defaults", want: "127.0.0.1:8091"},
		{name: "listen override", args: []string{"-listen", "localhost:9000"}, want: "localhost:9000"},
		{name: "empty listen override", args: []string{"-listen="}, want: ""},
		{name: "last listen wins", args: []string{"-listen", "invalid", "-listen=:0"}, want: ":0"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseConfig("agent", tt.args, io.Discard)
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
	for _, tt := range []struct {
		name      string
		env       map[string]string
		wantToken string
		wantErr   bool
	}{
		{name: "unconfigured"},
		{name: "token without mode", env: map[string]string{"ORCHESTRATOR_AGENT_TOKEN": "agent-token"}, wantErr: true},
		{name: "empty auth", env: map[string]string{"ORCHESTRATOR_AUTH": ""}, wantErr: true},
		{name: "none with empty token", env: map[string]string{"ORCHESTRATOR_AUTH": "none", "ORCHESTRATOR_AGENT_TOKEN": ""}, wantErr: true},
		{name: "missing token", env: map[string]string{"ORCHESTRATOR_AUTH": "bearer"}, wantErr: true},
		{name: "ignore manager settings", env: map[string]string{"ORCHESTRATOR_MANAGER_TOKEN": "", "ORCHESTRATOR_AGENT_URL": "", "ORCHESTRATOR_AGENT_TIMEOUT": ""}},
		{name: "configured", env: map[string]string{"ORCHESTRATOR_AUTH": "bearer", "ORCHESTRATOR_AGENT_TOKEN": "agent-token"}, wantToken: "agent-token"},
		{name: "empty token", env: map[string]string{"ORCHESTRATOR_AUTH": "bearer", "ORCHESTRATOR_AGENT_TOKEN": ""}, wantErr: true},
		{name: "invalid token", env: map[string]string{"ORCHESTRATOR_AUTH": "bearer", "ORCHESTRATOR_AGENT_TOKEN": "invalid token"}, wantErr: true},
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
			var want httpauth.Inbound
			if !tt.wantErr {
				mode := httpauth.None
				if tt.wantToken != "" {
					mode = httpauth.Bearer
				}
				want = testInbound(t, mode, tt.wantToken)
			}
			if cfg.inbound != want {
				t.Error("unexpected Agent token after loading environment")
			}
		})
	}
}

func TestConfigAuthenticatedListenAddress(t *testing.T) {
	cfg, err := parseConfig("agent", nil, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	cfg.inbound = testInbound(t, httpauth.Bearer, "agent-token")
	cfg.authExplicit = true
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

func TestParseLoggingFlags(t *testing.T) {
	cfg, err := parseConfig("agent", []string{"-log-level", "debug", "-log-format=json"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LogLevel != "debug" || cfg.LogFormat != "json" {
		t.Errorf("logging flags parsed as level %q and format %q, want debug and json", cfg.LogLevel, cfg.LogFormat)
	}
}

func TestParseConfigDiagnostics(t *testing.T) {
	for _, tt := range []struct {
		name       string
		args       []string
		diagnostic string
	}{
		{name: "help", args: []string{"-h"}},
		{name: "help before validation", args: []string{"-listen", "invalid", "-help"}},
		{name: "unknown flag", args: []string{"-unknown"}, diagnostic: "invalid command-line arguments"},
		{name: "missing flag value", args: []string{"-listen"}, diagnostic: "invalid command-line arguments"},
		{name: "missing logging flag value", args: []string{"-log-level"}, diagnostic: "invalid command-line arguments"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var output bytes.Buffer
			_, err := parseConfig("agent-test", tt.args, &output)
			if tt.diagnostic == "" {
				if !errors.Is(err, flag.ErrHelp) {
					t.Fatalf("parseConfig() error = %v, want flag.ErrHelp", err)
				}
			} else {
				if err == nil || errors.Is(err, flag.ErrHelp) {
					t.Fatalf("parseConfig() error = %v, want a parsing error", err)
				}
				if !strings.Contains(output.String(), tt.diagnostic) {
					t.Errorf("output = %q, want %q", output.String(), tt.diagnostic)
				}
			}
			if !strings.Contains(output.String(), "Usage of agent-test:") ||
				!strings.Contains(output.String(), `(default "127.0.0.1:8091")`) ||
				!strings.Contains(output.String(), "-log-level") || !strings.Contains(output.String(), "-log-format") {
				t.Errorf("output = %q, want named usage with the default address and logging flags", output.String())
			}
		})
	}
}

func TestConfigValidateListenAddress(t *testing.T) {
	for _, tt := range []struct {
		name        string
		address     string
		wantErr     bool
		policyError bool
	}{
		{wantErr: true, name: "empty address"},
		{wantErr: true, name: "empty host and port", address: ":"},
		{name: "empty port", address: "127.0.0.1:"},
		{wantErr: true, name: "dynamic port", address: ":0"},
		{policyError: true, name: "wildcard", address: "0.0.0.0:8091"},
		{name: "IPv6", address: "[::1]:0"},
		{name: "service name", address: "localhost:http"},
		{wantErr: true, name: "hostname not allowed", address: "unresolvable.invalid:8091"},
		{name: "missing port", address: "localhost", wantErr: true},
		{name: "unbracketed IPv6", address: "::1:8091", wantErr: true},
		{name: "negative port", address: ":-1", wantErr: true},
		{name: "out of range port", address: "127.0.0.1:65536", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{inbound: testInbound(t, httpauth.None, ""), ListenAddress: tt.address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
			err := cfg.validate()
			if tt.policyError {
				if err == nil || !strings.Contains(err.Error(), "explicit none") {
					t.Errorf("expected listener policy error, got %v", err)
				}
			} else if tt.wantErr {
				var addrErr *net.AddrError
				if !errors.As(err, &addrErr) {
					t.Errorf("validate() error = %v, want wrapped *net.AddrError", err)
				}
			} else if err != nil {
				t.Errorf("validate() error = %v, want nil", err)
			}
		})
	}
}

func TestConfigValidateTimeouts(t *testing.T) {
	for _, tt := range []struct {
		name              string
		readHeaderTimeout time.Duration
		shutdownTimeout   time.Duration
	}{
		{name: "zero header timeout", shutdownTimeout: time.Second},
		{name: "negative header timeout", readHeaderTimeout: -time.Second, shutdownTimeout: time.Second},
		{name: "zero shutdown timeout", readHeaderTimeout: time.Second},
		{name: "negative shutdown timeout", readHeaderTimeout: time.Second, shutdownTimeout: -time.Second},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{
				inbound:           testInbound(t, httpauth.None, ""),
				ListenAddress:     "127.0.0.1:8091",
				ReadHeaderTimeout: tt.readHeaderTimeout,
				ShutdownTimeout:   tt.shutdownTimeout,
			}
			if err := cfg.validate(); err == nil {
				t.Error("validate() accepted a non-positive timeout")
			}
		})
	}
}

func TestAgentFileAndExplicitNone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "agent")
	if err := os.WriteFile(path, []byte("agent-token\n"), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := parseConfig("agent", []string{"-auth=bearer", "-agent-token-file", path}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.loadEnvironment(func(k string) (string, bool) { return "bad", k == "ORCHESTRATOR_AGENT_TOKEN_FILE" }); err != nil {
		t.Fatal(err)
	}
	if cfg.inbound != testInbound(t, httpauth.Bearer, "agent-token") || !cfg.authExplicit {
		t.Fatal("wrong file credential")
	}
	cfg, err = parseConfig("agent", []string{"-auth=none", "-listen=[::]:8091"}, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	if err := cfg.loadEnvironment(func(k string) (string, bool) { return "bearer", k == "ORCHESTRATOR_AUTH" }); err != nil {
		t.Fatal(err)
	}
	if err := cfg.validate(); err != nil || !cfg.remoteListen || !cfg.authExplicit {
		t.Fatalf("explicit CLI none: %v", err)
	}
}
