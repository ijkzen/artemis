// Command artemisd is the standalone Artemis server.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/logging"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

// run dispatches the maintenance commands and otherwise serves. `db`,
// `import`, and `relay init` are the subcommands; the bare invocation keeps
// its historical meaning.
func run(args []string) int {
	if len(args) > 0 && args[0] == "db" {
		return runDB(args[1:])
	}
	if len(args) > 0 && args[0] == "import" {
		return runImport(args[1:])
	}
	if len(args) > 0 && args[0] == "relay" {
		return runRelay(args[1:])
	}
	if err := serve(args); err != nil {
		slog.Error("artemisd", "error", err)
		return 1
	}
	return 0
}

func serve(args []string) error {
	flags := flag.NewFlagSet("artemisd", flag.ContinueOnError)
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	listen := flags.String("listen", "127.0.0.1:0", "TLS listen address; empty runs without a listener")
	configPath := flags.String("config", "", "explicit high-precedence configuration file")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if *showVersion {
		fmt.Println(version.Version)
		return nil
	}

	dir := *stateDir
	if dir == "" {
		var err error
		dir, err = state.DefaultDir()
		if err != nil {
			return err
		}
	}

	logger, closeLogs := newLogger(dir)
	defer closeLogs()
	slog.SetDefault(logger)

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

// newLogger writes to stderr and to the state directory's bounded log file.
// A log setup failure is not fatal: the server still serves and reports to
// stderr.
func newLogger(dir string) (*slog.Logger, func()) {
	writer, err := logging.Open(filepath.Join(dir, "logs", "artemisd.log"),
		logging.DefaultSegmentBytes, logging.DefaultSegments)
	if err != nil {
		return slog.New(slog.NewTextHandler(os.Stderr, nil)), func() {}
	}
	logger := slog.New(slog.NewTextHandler(io.MultiWriter(os.Stderr, writer), nil))
	return logger, func() { _ = writer.Close() }
}
