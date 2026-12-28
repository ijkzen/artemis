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
	"runtime/debug"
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

// run dispatches the maintenance and headless run commands and otherwise
// serves. `db`, `import`, `relay init`, `update`, and `run` are the
// subcommands; the bare invocation keeps its historical meaning.
func run(args []string) int {
	if len(args) > 0 && args[0] == "db" {
		return runDB(args[1:])
	}
	if len(args) > 0 && args[0] == "run" {
		return runHeadless(args[1:])
	}
	if len(args) > 0 && args[0] == "import" {
		return runImport(args[1:])
	}
	if len(args) > 0 && args[0] == "relay" {
		return runRelay(args[1:])
	}
	if len(args) > 0 && args[0] == "update" {
		return runUpdate(args[1:])
	}
	if err := serve(args); err != nil {
		slog.Error("artemisd", "error", err)
		return 1
	}
	return 0
}

func serve(args []string) error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	return serveContext(ctx, args)
}

func serveContext(ctx context.Context, args []string) error {
	restoreGC := applyServerMemoryDefaults(os.Getenv)
	defer restoreGC()

	flags := flag.NewFlagSet("artemisd", flag.ContinueOnError)
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	listen := flags.String("listen", "127.0.0.1:0", "TLS listen address; empty runs without a listener")
	pprofListen := flags.String("pprof-listen", os.Getenv("ARTEMIS_PPROF_LISTEN"),
		"loopback-only pprof debug listen address (e.g. 127.0.0.1:6060); empty disables (default: ARTEMIS_PPROF_LISTEN)")
	metricsListen := flags.String("metrics-listen", os.Getenv("ARTEMIS_METRICS_LISTEN"),
		"loopback-only Prometheus /metrics listen address (e.g. 127.0.0.1:9090); empty disables (default: ARTEMIS_METRICS_LISTEN)")
	telemetrySpansFile := flags.String("telemetry-spans-file", os.Getenv("ARTEMIS_TELEMETRY_SPANS_FILE"),
		"JSONL span export regular file path (0600, appended via bounded background worker); empty disables (default: ARTEMIS_TELEMETRY_SPANS_FILE)")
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

	server, err := daemon.Start(ctx, daemon.Options{
		StateDir:           dir,
		ConfigPath:         *configPath,
		Listen:             *listen,
		PProfListen:        *pprofListen,
		MetricsListen:      *metricsListen,
		TelemetrySpansFile: *telemetrySpansFile,
		Logger:             logger,
	})
	if err != nil {
		if errors.Is(err, context.Canceled) {
			return nil
		}
		return err
	}

	// Startup parsing and index building leave free spans behind; hand them
	// back to the OS once now instead of holding them into steady-state serving.
	debug.FreeOSMemory()

	readyUpdate, updateExe, stopUpdater := startServerAutoUpdate(server, logger)
	defer stopUpdater()

	select {
	case <-ctx.Done():
		logger.Info("artemisd shutting down", "reason", ctx.Err())
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		return server.Shutdown(shutdownCtx)
	case staged := <-readyUpdate:
		logger.Info("artemisd idle and staged update verified; restarting into new version", "version", staged.Version)
		stopUpdater()
		return restartWithStagedBinary(staged.Path, updateExe, server.Shutdown, syscall.Exec)
	}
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
