package serviceconfig

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"io"
	"log/slog"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OZAM0415/Orchestrator/internal/httpauth"
)

func TestParseAndResolve(t *testing.T) {
	for _, tt := range []struct {
		args     []string
		env      string
		present  bool
		mode     httpauth.Mode
		explicit bool
	}{
		{nil, "", false, httpauth.None, false},
		{nil, "none", true, httpauth.None, true},
		{[]string{"-auth", "none"}, "bearer", true, httpauth.None, true},
		{[]string{"-auth=bearer"}, "unknown", true, httpauth.Bearer, true},
		{[]string{"-auth="}, "bearer", true, "", true},
		{nil, "", true, "", true},
	} {
		var option Option
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		option.Bind(fs, "auth", "method")
		if err := Parse(fs, tt.args, io.Discard); err != nil {
			t.Fatal(err)
		}
		mode, explicit, err := AuthMode(option, func(string) (string, bool) { return tt.env, tt.present })
		if (err != nil) != (tt.mode == "") || mode != tt.mode || explicit != tt.explicit {
			t.Errorf("args %v: mode %q explicit %t err %v", tt.args, mode, explicit, err)
		}
	}
}

func TestSafeUsage(t *testing.T) {
	for _, args := range [][]string{{"-unknown-secret-marker"}, {"--", "secret-marker"}, {"-auth=a", "-auth=secret-marker"}, {"-auth=secret-marker", "-help"}} {
		fs := flag.NewFlagSet("test", flag.ContinueOnError)
		var option Option
		option.Bind(fs, "auth", "method")
		var buf bytes.Buffer
		err := Parse(fs, args, &buf)
		if err == nil || strings.Contains(buf.String()+err.Error(), "secret-marker") || strings.Count(buf.String(), "Usage of ") != 1 {
			t.Fatal("expected one safe usage message")
		}
	}
}

func TestTokenSources(t *testing.T) {
	file := filepath.Join(t.TempDir(), "secret-marker")
	if err := os.WriteFile(file, []byte("supplied-by-file\n"), 0600); err != nil {
		t.Fatal(err)
	}
	const key = "ORCHESTRATOR_AGENT_TOKEN"
	for _, tt := range []struct {
		name    string
		mode    httpauth.Mode
		args    []string
		env     map[string]string
		want    string
		wantErr bool
	}{
		{"no credentials", httpauth.None, nil, nil, "", false},
		{"raw", httpauth.Bearer, nil, map[string]string{key: "raw"}, "raw", false},
		{"file", httpauth.Bearer, nil, map[string]string{key + "_FILE": file}, "supplied-by-file", false},
		{"cli wins", httpauth.Bearer, []string{"-file", file}, map[string]string{key + "_FILE": "bad"}, "supplied-by-file", false},
		{"empty cli wins", httpauth.Bearer, []string{"-file="}, map[string]string{key + "_FILE": file}, "", true},
		{"raw and file", httpauth.Bearer, []string{"-file", file}, map[string]string{key: "supplied-by-file"}, "", true},
		{"empty raw and file", httpauth.Bearer, nil, map[string]string{key: "", key + "_FILE": file}, "", true},
		{"missing file", httpauth.Bearer, nil, map[string]string{key + "_FILE": file + ".missing"}, "", true},
		{"invalid raw", httpauth.Bearer, nil, map[string]string{key: "secret-marker bad"}, "", true},
		{"missing", httpauth.Bearer, nil, nil, "", true},
		{"unexpected file", httpauth.None, []string{"-file", file}, nil, "", true},
		{"unexpected empty", httpauth.None, nil, map[string]string{key + "_FILE": ""}, "", true},
		{"invalid mode", "", nil, nil, "", true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			fs := flag.NewFlagSet("test", flag.ContinueOnError)
			var option Option
			option.Bind(fs, "file", "token file")
			if err := Parse(fs, tt.args, io.Discard); err != nil {
				t.Fatal(err)
			}
			got, err := Token(tt.mode, key, option, func(k string) (string, bool) { v, ok := tt.env[k]; return v, ok })
			if (err != nil) != tt.wantErr || got != tt.want || (err != nil && strings.Contains(err.Error(), "secret-marker")) {
				t.Fatal("unexpected token result or unsafe diagnostic")
			}
			if tt.name == "missing file" && !errors.Is(err, os.ErrNotExist) {
				t.Fatal("missing file cause lost")
			}
		})
	}
}

func TestListenExposure(t *testing.T) {
	for _, input := range []string{"0.0.0.0:0", "[::]:0", "192.0.2.1:8091"} {
		if addr, remote, err := ListenAddress(input, httpauth.None, true); err != nil || !remote || addr != input {
			t.Errorf("explicit none %q: %v", input, err)
		}
		if _, _, err := ListenAddress(input, httpauth.None, false); err == nil {
			t.Error("implicit remote listen")
		}
		if _, _, err := ListenAddress(input, httpauth.Bearer, true); err == nil {
			t.Error("remote plaintext bearer listener")
		}
	}
	for _, input := range []string{"", ":", ":0", "does-not-exist.invalid:0", "127.0.0.1:65536"} {
		if _, _, err := ListenAddress(input, httpauth.None, true); err == nil {
			t.Errorf("invalid listener %q", input)
		}
	}
	if addr, remote, err := ListenAddress("localhost:0", httpauth.None, false); err != nil || remote || addr != "127.0.0.1:0" {
		t.Error("not pinned")
	}
}

func TestBadAddressRedactsInput(t *testing.T) {
	for _, addr := range []string{"secret-marker", "secret-marker:8091", "127.0.0.1:secret-marker"} {
		_, _, err := ListenAddress(addr, httpauth.None, false)
		var cause net.Error
		if err == nil || strings.Contains(err.Error(), "secret-marker") || !errors.As(err, &cause) {
			t.Error("expected a safe error preserving the network cause")
		}
	}
}

func TestExposureWarning(t *testing.T) {
	for _, tt := range []struct {
		mode          httpauth.Mode
		listen, agent bool
		directions    []string
	}{
		{httpauth.None, false, false, nil},
		{httpauth.Bearer, false, true, nil},
		{httpauth.None, true, false, []string{"inbound"}},
		{httpauth.None, false, true, []string{"outbound"}},
		{httpauth.None, true, true, []string{"inbound", "outbound"}},
	} {
		var buf bytes.Buffer
		logger := slog.New(slog.NewJSONHandler(&buf, nil))
		WarnRemote(logger, tt.mode, tt.listen, tt.agent)
		dec := json.NewDecoder(&buf)
		for _, direction := range tt.directions {
			var got map[string]any
			if err := dec.Decode(&got); err != nil {
				t.Fatal(err)
			}
			if got["level"] != "WARN" || got["event"] != "auth.unauthenticated_remote" || got["direction"] != direction || got["mode"] != "none" || len(got) != 6 {
				t.Errorf("unexpected warning: %v", got)
			}
		}
		if err := dec.Decode(new(any)); err != io.EOF {
			t.Fatal("unexpected additional warning")
		}
	}
}
