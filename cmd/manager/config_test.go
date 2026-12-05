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
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "defaults", want: "127.0.0.1:8080"},
		{name: "listen override", args: []string{"-listen", "localhost:0"}, want: "localhost:0"},
		{name: "empty override", args: []string{"-listen="}, want: ""},
		{name: "last listen wins", args: []string{"-listen", "malformed", "--listen=[::1]:0"}, want: "[::1]:0"},
		{name: "terminator stops parsing", args: []string{"--", "-listen", ":0"}, want: "127.0.0.1:8080"},
		{name: "positional stops parsing", args: []string{"positional", "-listen", ":0"}, want: "127.0.0.1:8080"},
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
				t.Errorf("parseConfig() = %+v, want %+v", got, want)
			}
		})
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
		{name: "unknown flag", args: []string{"-unknown"}, wantDiagnostic: "flag provided but not defined: -unknown"},
		{name: "missing listen value", args: []string{"-listen"}, wantDiagnostic: "flag needs an argument: -listen"},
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
		"", ":", "127.0.0.1:", "127.0.0.1:0", ":0", "0.0.0.0:0",
		"[::]:0", "[::1]:0", "localhost:http", "does-not-exist.invalid:0",
	} {
		t.Run("listen="+address, func(t *testing.T) {
			cfg := config{ListenAddress: address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
			if err := cfg.validate(); err != nil {
				t.Errorf("validate() rejected %q: %v", address, err)
			}
		})
	}
}

func TestConfigValidateRejectsInvalidListenAddress(t *testing.T) {
	for _, address := range []string{"127.0.0.1", "[::1]", "127.0.0.1:-1", "127.0.0.1:65536"} {
		t.Run(address, func(t *testing.T) {
			cfg := config{ListenAddress: address, ReadHeaderTimeout: time.Second, ShutdownTimeout: time.Second}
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
