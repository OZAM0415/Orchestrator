package main

import (
	"bytes"
	"errors"
	"flag"
	"io"
	"net"
	"strings"
	"testing"
	"time"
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
		{name: "end of flags", args: []string{"-listen=:0", "--", "-listen=:9000"}, want: ":0"},
		{name: "positional argument", args: []string{"positional", "-listen=:9000"}, want: "127.0.0.1:8091"},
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
				t.Errorf("parseConfig() = %+v, want %+v", got, want)
			}
		})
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
		{name: "unknown flag", args: []string{"-unknown"}, diagnostic: "flag provided but not defined: -unknown"},
		{name: "missing flag value", args: []string{"-listen"}, diagnostic: "flag needs an argument: -listen"},
		{name: "missing logging flag value", args: []string{"-log-level"}, diagnostic: "flag needs an argument: -log-level"},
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
		name    string
		address string
		wantErr bool
	}{
		{name: "empty address"},
		{name: "empty host and port", address: ":"},
		{name: "empty port", address: "127.0.0.1:"},
		{name: "dynamic port", address: ":0"},
		{name: "wildcard", address: "0.0.0.0:8091"},
		{name: "IPv6", address: "[::1]:0"},
		{name: "service name", address: "localhost:http"},
		{name: "hostname resolution deferred", address: "unresolvable.invalid:8091"},
		{name: "missing port", address: "localhost", wantErr: true},
		{name: "unbracketed IPv6", address: "::1:8091", wantErr: true},
		{name: "negative port", address: ":-1", wantErr: true},
		{name: "out of range port", address: "127.0.0.1:65536", wantErr: true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			cfg := config{ListenAddress: tt.address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
			err := cfg.validate()
			if tt.wantErr {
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
