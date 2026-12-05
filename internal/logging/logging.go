// Package logging configures standard structured loggers for the application.
package logging

import (
	"errors"
	"io"
	"log/slog"
	"strings"
)

const (
	DefaultLevel  = "info"
	DefaultFormat = "text"
)

// Options contains a validated log level and format. Construct it with ParseOptions.
type Options struct {
	level  slog.Level
	format string
}

// ParseOptions validates a level and format without substituting defaults.
func ParseOptions(level, format string) (Options, error) {
	var options Options
	switch strings.ToLower(strings.TrimSpace(level)) {
	case "debug":
		options.level = slog.LevelDebug
	case "info":
		options.level = slog.LevelInfo
	case "warn":
		options.level = slog.LevelWarn
	case "error":
		options.level = slog.LevelError
	default:
		return Options{}, errors.New("invalid -log-level, expected debug, info, warn, or error")
	}

	options.format = strings.ToLower(strings.TrimSpace(format))
	switch options.format {
	case DefaultFormat, "json":
		return options, nil
	default:
		return Options{}, errors.New("invalid -log-format, expected text or json")
	}
}

// New returns a component logger using options validated by ParseOptions.
func New(output io.Writer, component string, options Options) (*slog.Logger, error) {
	if output == nil {
		return nil, errors.New("logging requires an output writer")
	}

	handlerOptions := &slog.HandlerOptions{Level: options.level}
	var handler slog.Handler
	switch options.format {
	case DefaultFormat:
		handler = slog.NewTextHandler(output, handlerOptions)
	case "json":
		handler = slog.NewJSONHandler(output, handlerOptions)
	default:
		return nil, errors.New("logging options must be created by ParseOptions")
	}

	return slog.New(handler).With("component", component), nil
}
