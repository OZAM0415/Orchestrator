package logging

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestNewJSONLoggerFiltersByLevel(t *testing.T) {
	tests := []struct {
		level string
		want  []string
	}{
		{level: "  DeBuG ", want: []string{"DEBUG", "INFO", "WARN", "ERROR"}},
		{level: "info", want: []string{"INFO", "WARN", "ERROR"}},
		{level: "warn", want: []string{"WARN", "ERROR"}},
		{level: "error", want: []string{"ERROR"}},
	}
	for _, tt := range tests {
		t.Run(strings.TrimSpace(tt.level), func(t *testing.T) {
			var output bytes.Buffer
			opts, err := ParseOptions(tt.level, " JSON ")
			if err != nil {
				t.Fatal(err)
			}
			logger, err := New(&output, "agent", opts)
			if err != nil {
				t.Fatal(err)
			}
			for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
				logger.Log(t.Context(), level, "sample message", "event", "test.sample")
			}

			decoder := json.NewDecoder(&output)
			var seen []string
			for {
				var record struct {
					Time      time.Time `json:"time"`
					Level     string    `json:"level"`
					Message   string    `json:"msg"`
					Component string    `json:"component"`
					Event     string    `json:"event"`
				}
				err := decoder.Decode(&record)
				if errors.Is(err, io.EOF) {
					break
				}
				if err != nil {
					t.Fatal(err)
				}
				if record.Time.IsZero() || record.Message != "sample message" ||
					record.Component != "agent" || record.Event != "test.sample" {
					t.Errorf("unexpected structured record: %+v", record)
				}
				seen = append(seen, record.Level)
			}
			if !slices.Equal(seen, tt.want) {
				t.Errorf("logged levels = %v, want %v", seen, tt.want)
			}
		})
	}
}

func TestDefaultLoggerOutputsInfoAsText(t *testing.T) {
	var output bytes.Buffer
	opts, err := ParseOptions(DefaultLevel, DefaultFormat)
	if err != nil {
		t.Fatal(err)
	}
	logger, err := New(&output, "manager", opts)
	if err != nil {
		t.Fatal(err)
	}
	logger.Debug("filtered")
	logger.Info("sample message", "event", "test.sample")

	got := output.String()
	if strings.Count(got, "\n") != 1 {
		t.Errorf("output = %q, want one log line", got)
	}
	for _, field := range []string{"time=", "level=INFO", `msg="sample message"`, "component=manager", "event=test.sample"} {
		if !strings.Contains(got, field) {
			t.Errorf("output = %q, missing %q", got, field)
		}
	}
}

func TestParseOptionsRejectsInvalidInputs(t *testing.T) {
	const privateValue = "sensitive-input-marker"
	tests := []struct {
		name   string
		level  string
		format string
		flag   string
	}{
		{name: "unknown level", level: privateValue, format: "text", flag: "-log-level"},
		{name: "empty level", level: "", format: "text", flag: "-log-level"},
		{name: "level offset", level: "info+1", format: "text", flag: "-log-level"},
		{name: "unknown format", level: "info", format: privateValue, flag: "-log-format"},
		{name: "empty format", level: "info", format: " ", flag: "-log-format"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			opts, err := ParseOptions(tt.level, tt.format)
			if err == nil || !strings.Contains(err.Error(), tt.flag) || strings.Contains(err.Error(), privateValue) {
				t.Fatalf("error = %v, want an error identifying %s without echoing the input", err, tt.flag)
			}
			if logger, err := New(io.Discard, "agent", opts); err == nil || logger != nil {
				t.Error("logger constructed from rejected options")
			}
		})
	}
}

func TestNewRejectsZeroOptionsAndNilOutput(t *testing.T) {
	if logger, err := New(io.Discard, "manager", Options{}); err == nil || logger != nil {
		t.Error("logger constructed from zero options")
	}
	opts, err := ParseOptions(DefaultLevel, DefaultFormat)
	if err != nil {
		t.Fatal(err)
	}
	if logger, err := New(nil, "manager", opts); err == nil || logger != nil {
		t.Error("logger constructed with a nil output writer")
	}
}
