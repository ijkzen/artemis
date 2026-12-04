// Command artemisd is the standalone Artemis server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	if err := run(); err != nil {
		slog.Error("artemisd", "error", err)
		os.Exit(1)
	}
}

func run() error {
	flags := flag.NewFlagSet("artemisd", flag.ContinueOnError)
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	listen := flags.String("listen", "127.0.0.1:0", "TLS listen address; empty runs without a listener")
	configPath := flags.String("config", "", "configuration file (reserved)")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if err := flags.Parse(os.Args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(version.Version)
		return nil
	}

	logger := slog.New(slog.NewTextHandler(os.Stderr, nil))
	slog.SetDefault(logger)

	dir := *stateDir
	if dir == "" {
		var err error
		dir, err = state.DefaultDir()
		if err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	server, err := daemon.Start(ctx, daemon.Options{
		StateDir:   dir,
		ConfigPath: *configPath,
		Listen:     *listen,
		Logger:     logger,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	<-ctx.Done()
	logger.Info("artemisd shutting down", "reason", ctx.Err())

	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	return server.Shutdown(shutdownCtx)
}
