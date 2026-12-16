package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/OZAM0415/Orchestrator/cmd/internal/serviceconfig"
	"github.com/OZAM0415/Orchestrator/internal/httpauth"
	"github.com/OZAM0415/Orchestrator/internal/logging"
)

type config struct {
	ListenAddress             string
	ReadHeaderTimeout         time.Duration
	ShutdownTimeout           time.Duration
	LogLevel                  string
	LogFormat                 string
	auth, agentFile           serviceconfig.Option
	inbound                   httpauth.Inbound
	authExplicit              bool
	remoteListen              bool
	managerFile, url, timeout serviceconfig.Option
	outbound                  httpauth.Outbound
	AgentURL                  string
	AgentTimeout              time.Duration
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
	flags.StringVar(&cfg.ListenAddress, "listen", cfg.ListenAddress, "Manager HTTP listen address")
	flags.StringVar(&cfg.LogLevel, "log-level", cfg.LogLevel, "Minimum log level: debug, info, warn, or error")
	flags.StringVar(&cfg.LogFormat, "log-format", cfg.LogFormat, "Log output format: text or json")
	cfg.auth.Bind(flags, "auth", "HTTP authentication: none (default) or bearer")
	cfg.agentFile.Bind(flags, "agent-token-file", "Absolute path to the Agent bearer token file")
	cfg.managerFile.Bind(flags, "manager-token-file", "Absolute path to the Manager bearer token file")
	cfg.url.Bind(flags, "agent-url", "Agent origin (default http://127.0.0.1:8091)")
	cfg.timeout.Bind(flags, "agent-timeout", "Agent status timeout (default 2s)")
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
	managerToken, err := serviceconfig.Token(mode, "ORCHESTRATOR_MANAGER_TOKEN", cfg.managerFile, lookup)
	if err != nil {
		return err
	}
	if mode == httpauth.Bearer && managerToken == agentToken {
		return errors.New("ORCHESTRATOR_MANAGER_TOKEN and ORCHESTRATOR_AGENT_TOKEN must differ")
	}
	origin, ok := cfg.url.Resolve(lookup, "ORCHESTRATOR_AGENT_URL")
	if !ok {
		origin = "http://127.0.0.1:8091"
	} else if origin == "" {
		return errors.New("ORCHESTRATOR_AGENT_URL must not be empty")
	}
	timeout := 2 * time.Second
	if value, ok := cfg.timeout.Resolve(lookup, "ORCHESTRATOR_AGENT_TIMEOUT"); ok {
		timeout, err = time.ParseDuration(value)
		if err != nil || timeout <= 0 {
			return errors.New("ORCHESTRATOR_AGENT_TIMEOUT must be a positive duration")
		}
	}
	in, err := httpauth.NewInbound(mode, managerToken)
	if err != nil {
		return err
	}
	out, err := httpauth.NewOutbound(mode, agentToken)
	if err != nil {
		return err
	}
	cfg.inbound, cfg.outbound, cfg.authExplicit = in, out, explicit
	cfg.AgentURL, cfg.AgentTimeout = origin, timeout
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
