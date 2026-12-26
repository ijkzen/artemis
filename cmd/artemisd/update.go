package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/ijkzen/artemis/internal/daemon"
	"github.com/ijkzen/artemis/internal/update"
	"github.com/ijkzen/artemis/internal/version"
)

// serverUpdateDisableReason returns "" when unattended server auto-update is
// permitted for this process, or a short loggable reason when it is off.
func serverUpdateDisableReason(goos, ver, pubKey, disableEnv, managedEnv, exePath string, dirWritable bool) string {
	switch {
	case goos != "linux":
		return "unattended server auto-update is Linux-only"
	case update.IsDevVersion(ver):
		return "development build"
	case strings.TrimSpace(pubKey) == "":
		return "no release public key linked into this binary"
	case disableEnv == "1" || strings.EqualFold(disableEnv, "true"):
		return "disabled by ARTEMIS_DISABLE_AUTO_UPDATE"
	case managedEnv == "1":
		return "managed desktop child; updated with the desktop bundle"
	case exePath == "":
		return "executable path unavailable"
	case !dirWritable:
		return "executable directory is not writable by this user"
	default:
		return ""
	}
}

func directoryWritable(dir string) bool {
	probe, err := os.MkdirTemp(dir, ".artemis-update-probe-*")
	if err != nil {
		return false
	}
	_ = os.Remove(probe)
	return true
}

func resolvedExecutable() (string, error) {
	exe, err := os.Executable()
	if err != nil {
		return "", err
	}
	if real, err := filepath.EvalSymlinks(exe); err == nil {
		exe = real
	}
	return exe, nil
}

func updateSourceFromEnv() *update.Source {
	base := strings.TrimSpace(os.Getenv("ARTEMIS_UPDATE_BASE_URL"))
	if base == "" {
		return &update.Source{}
	}
	return &update.Source{BaseURL: base}
}

// startServerAutoUpdate starts the background idle-gated updater for a
// standalone Linux server. When disabled it returns a nil channel (which
// blocks forever in select) and a no-op stop function.
func startServerAutoUpdate(server *daemon.Server, logger *slog.Logger) (ready <-chan update.StagedUpdate, exePath string, stop func()) {
	noop := func() {}
	if update.EmbeddedPublicKey() == "" {
		return nil, "", noop
	}
	exe, err := resolvedExecutable()
	if err != nil {
		logger.Info("server auto-update disabled", "reason", err.Error())
		return nil, "", noop
	}
	reason := serverUpdateDisableReason(
		runtime.GOOS, version.Version, update.EmbeddedPublicKey(), os.Getenv("ARTEMIS_DISABLE_AUTO_UPDATE"), os.Getenv("ARTEMIS_MANAGED_CHILD"),
		exe, directoryWritable(filepath.Dir(exe)),
	)
	if reason != "" {
		logger.Info("server auto-update disabled", "reason", reason)
		return nil, "", noop
	}
	ctrl, err := update.NewServerController(update.ServerOptions{
		Source:         updateSourceFromEnv(),
		CurrentVersion: version.Version,
		TargetKey:      "linux-" + runtime.GOARCH,
		ExePath:        exe,
		Gate:           server.Runtime(),
		Logger:         logger,
	})
	if err != nil {
		logger.Info("server auto-update disabled", "reason", err.Error())
		return nil, "", noop
	}
	ctx, cancel := context.WithCancel(context.Background())
	logger.Info("server auto-update enabled", "version", version.Version, "target", "linux-"+runtime.GOARCH)
	go ctrl.Run(ctx)
	return ctrl.Ready(), exe, cancel
}

// restartWithStagedBinary drains the server, atomically swaps in the staged
// binary (retaining .previous), and re-execs the executable in the same PID.
// If the swap fails, exe still points to the previous binary and exec restarts
// that old binary so a failed install never leaves the server down.
func restartWithStagedBinary(
	stagedPath, exePath string,
	shutdown func(context.Context) error,
	execFn func(string, []string, []string) error,
) error {
	shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	shutErr := shutdown(shutdownCtx)
	installErr := update.InstallBinary(stagedPath, exePath)
	execErr := execFn(exePath, os.Args, os.Environ())
	if execErr != nil {
		return errors.Join(
			fmt.Errorf("re-exec %s after update: %w", exePath, execErr),
			wrapOptional("graceful shutdown", shutErr),
			wrapOptional("install staged binary", installErr),
		)
	}
	return nil
}

func wrapOptional(op string, err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%s: %w", op, err)
}

// runUpdate implements `artemisd update [--check]`: it checks the signed
// release feed and updates the artemisd binary on disk (with a .previous
// backup) without interrupting a currently running server process.
func runUpdate(args []string) int {
	return runUpdateWith(args, os.Stdout, nil, "", version.Version)
}

func runUpdateWith(args []string, out io.Writer, src *update.Source, exeOverride, currentVersion string) int {
	fs := flag.NewFlagSet("update", flag.ContinueOnError)
	fs.SetOutput(out)
	checkOnly := fs.Bool("check", false, "only report whether a newer release exists")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if src == nil {
		src = updateSourceFromEnv()
	}
	if src.PublicKey == "" {
		src.PublicKey = update.EmbeddedPublicKey()
	}
	if strings.TrimSpace(src.PublicKey) == "" {
		_, _ = fmt.Fprintln(out, "update: this binary has no release public key linked (development build)")
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	m, err := src.Check(ctx)
	if err != nil {
		_, _ = fmt.Fprintf(out, "update: check failed: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "current version: %s\nlatest release:  %s\n", currentVersion, m.Version)
	if update.Compare(m.Version, currentVersion) <= 0 {
		_, _ = fmt.Fprintln(out, "already up to date")
		return 0
	}
	if *checkOnly {
		_, _ = fmt.Fprintln(out, "a newer release is available")
		return 0
	}
	exe := exeOverride
	if exe == "" {
		exe, err = resolvedExecutable()
		if err != nil {
			_, _ = fmt.Fprintf(out, "update: resolve executable: %v\n", err)
			return 1
		}
	}
	tmpDir, err := os.MkdirTemp(filepath.Dir(exe), ".artemisd-update-cli-*")
	if err != nil {
		_, _ = fmt.Fprintf(out, "update: create staging dir next to %s (not writable): %v\n", exe, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(tmpDir) }()

	path, err := src.Download(ctx, m, "linux-"+runtime.GOARCH, update.KindLinuxServer, tmpDir, nil)
	if err != nil {
		_, _ = fmt.Fprintf(out, "update: download failed: %v\n", err)
		return 1
	}
	if err := update.InstallBinary(path, exe); err != nil {
		_, _ = fmt.Fprintf(out, "update: install failed: %v\n", err)
		return 1
	}
	_, _ = fmt.Fprintf(out, "installed %s on disk (previous binary saved at %s.previous).\n", m.Version, exe)
	_, _ = fmt.Fprintln(out, "If artemisd is currently running, restart it to run the new version.")
	return 0
}
