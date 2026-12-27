// Command pgvhost puts one address in front of many Postgres databases.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/anbturki/pgvhost/internal/config"
)

const usage = `usage: pgvhost <command>

  setup                      ask for a configuration, check it and write it
  serve                      run the router
  check                      check the configuration and exit
  healthcheck                exit 0 while the router beside it answers
  dev-cert <dir> <name>...   write a certificate for local use, and the CA that signed it

environment:

  PGVHOST_CONFIG           configuration file (/etc/pgvhost/config.yaml)
  PGVHOST_LISTEN           address for Postgres clients (:5432)
  PGVHOST_METRICS_LISTEN   address for /metrics, /healthz and /readyz (:9090)
  PGVHOST_LOG_LEVEL        debug, info, warn or error (info)
`

const (
	healthcheckTimeout = 3 * time.Second
	exitUsage          = 2
	defaultConfigPath  = "/etc/pgvhost/config.yaml"
)

var errUsage = errors.New("unknown command")

func main() {
	err := run(os.Args[1:])
	if errors.Is(err, flag.ErrHelp) {
		fmt.Print(setupUsage)
		return
	}
	if errors.Is(err, errUsage) {
		fmt.Fprint(os.Stderr, usage)
		os.Exit(exitUsage)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "pgvhost:", err)
		os.Exit(1)
	}
}

type environment struct {
	configPath    string
	listen        string
	metricsListen string
	logLevel      slog.Level
}

func readEnvironment() (environment, error) {
	env := environment{
		configPath:    variable("PGVHOST_CONFIG", defaultConfigPath),
		listen:        variable("PGVHOST_LISTEN", ":5432"),
		metricsListen: variable("PGVHOST_METRICS_LISTEN", ":9090"),
	}
	if err := env.logLevel.UnmarshalText([]byte(variable("PGVHOST_LOG_LEVEL", "info"))); err != nil {
		return env, fmt.Errorf("PGVHOST_LOG_LEVEL: %w", err)
	}
	return env, nil
}

func variable(name, fallback string) string {
	if value := os.Getenv(name); value != "" {
		return value
	}
	return fallback
}

func run(args []string) error {
	if len(args) == 0 {
		return errUsage
	}
	env, err := readEnvironment()
	if err != nil {
		return err
	}
	command, rest := args[0], args[1:]
	switch {
	case command == "setup":
		return setup(env.configPath, rest)
	case command == "serve" && len(rest) == 0:
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		return serve(ctx, env, slog.New(slog.NewJSONHandler(os.Stdout, &slog.HandlerOptions{Level: env.logLevel})))
	case command == "check" && len(rest) == 0:
		return check(env.configPath)
	case command == "healthcheck" && len(rest) == 0:
		return healthcheck(env.metricsListen)
	case command == "dev-cert" && len(rest) >= 2:
		return writeDevCertificate(rest[0], rest[1:])
	}
	return errUsage
}

func check(path string) error {
	loaded, err := config.Load(path)
	if err != nil {
		return err
	}
	for _, warning := range loaded.Warnings {
		fmt.Fprintln(os.Stderr, "pgvhost: warning:", warning)
	}
	fmt.Println("pgvhost: the configuration is valid")
	return nil
}

func healthcheck(address string) error {
	_, port, err := net.SplitHostPort(address)
	if err != nil {
		return fmt.Errorf("PGVHOST_METRICS_LISTEN: %w", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), healthcheckTimeout)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+net.JoinHostPort("127.0.0.1", port)+healthPath, nil)
	if err != nil {
		return err
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return err
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("the router answered %d", response.StatusCode)
	}
	return nil
}
