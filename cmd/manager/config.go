package main

import (
	"flag"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/OZAM0415/Orchestrator/internal/logging"
)

type config struct {
	ListenAddress     string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	LogLevel          string
	LogFormat         string
}

func parseConfig(program string, args []string, output io.Writer) (config, error) {
	cfg := config{
		ListenAddress:     "127.0.0.1:8080",
		ReadHeaderTimeout: 5 * time.Second,
		ShutdownTimeout:   10 * time.Second,
		LogLevel:          logging.DefaultLevel,
		LogFormat:         logging.DefaultFormat,
	}
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.SetOutput(output)
	flags.StringVar(&cfg.ListenAddress, "listen", cfg.ListenAddress, "Manager HTTP listen address")
	flags.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Minimum log level: debug, info, warn, or error")
	flags.StringVar(&cfg.LogFormat, "log-format", cfg.LogFormat, "Log output format: text or json")
	if err := flags.Parse(args); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (cfg config) validate() error {
	if cfg.ReadHeaderTimeout <= 0 {
		return fmt.Errorf("read header timeout must be positive, got %s", cfg.ReadHeaderTimeout)
	}
	if cfg.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown timeout must be positive, got %s", cfg.ShutdownTimeout)
	}
	if cfg.ListenAddress == "" {
		// net.Listen accepts an empty TCP address as an unspecified host and port.
		return nil
	}

	_, port, err := net.SplitHostPort(cfg.ListenAddress)
	if err != nil {
		return fmt.Errorf("invalid listen address %q: %w", cfg.ListenAddress, err)
	}
	if _, err := net.LookupPort("tcp", port); err != nil {
		return fmt.Errorf("invalid listen address %q: %w", cfg.ListenAddress, err)
	}
	return nil
}
