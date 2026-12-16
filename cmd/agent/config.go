package main

import (
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/OZAM0415/Orchestrator/cmd/internal/serviceconfig"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/logging"
)

type config struct {
	ListenAddress     string
	ReadHeaderTimeout time.Duration
	ShutdownTimeout   time.Duration
	LogLevel          string
	LogFormat         string
	auth, agentFile   serviceconfig.Option
	inbound           httpauth.Inbound
	authExplicit      bool
	remoteListen      bool
}

func parseConfig(program string, args []string, output io.Writer) (config, error) {
	cfg := config{
		ListenAddress:     "127.0.0.1:8091",
		ReadHeaderTimeout: 5 * time.Second,
		ShutdownTimeout:   10 * time.Second,
		LogLevel:          logging.DefaultLevel,
		LogFormat:         logging.DefaultFormat,
	}
	flags := flag.NewFlagSet(program, flag.ContinueOnError)
	flags.StringVar(&cfg.ListenAddress, "listen", cfg.ListenAddress, "Agent HTTP listen address")
	flags.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Log level (debug, info, warn, error)")
	flags.StringVar(&cfg.LogFormat, "log-format", cfg.LogFormat, "Log format (text, json)")
	cfg.auth.Bind(flags, "auth", "HTTP authentication: none (default) or bearer")
	cfg.agentFile.Bind(flags, "agent-token-file", "Absolute path to the Agent bearer token file")
	if err := serviceconfig.Parse(flags, args, output); err != nil {
		return config{}, err
	}
	return cfg, nil
}

func (cfg *config) loadEnvironment(lookup func(string) (string, bool)) error {
	mode, explicit, err := serviceconfig.AuthMode(cfg.auth, lookup)
	if err != nil {
		return err
	}
	agentToken, err := serviceconfig.Token(mode, "ORCHESTRATOR_AGENT_TOKEN", cfg.agentFile, lookup)
	if err != nil {
		return err
	}
	in, err := httpauth.NewInbound(mode, agentToken)
	if err != nil {
		return err
	}
	cfg.inbound, cfg.authExplicit = in, explicit
	return nil
}

func (cfg *config) validate() error {
	if cfg.ReadHeaderTimeout <= 0 {
		return fmt.Errorf("read header timeout must be positive, got %s", cfg.ReadHeaderTimeout)
	}
	if cfg.ShutdownTimeout <= 0 {
		return fmt.Errorf("shutdown timeout must be positive, got %s", cfg.ShutdownTimeout)
	}
	address, remote, err := serviceconfig.ListenAddress(cfg.ListenAddress, cfg.inbound.Mode(), cfg.authExplicit)
	if err != nil {
		return err
	}
	cfg.ListenAddress, cfg.remoteListen = address, remote
	return nil
}
