// Command artemis is the Artemis desktop client. The mobile client is
// selected by GOOS; the desktop shell runs the managed server, the one
// main window, and the tray.
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/egoist/mygo"

	"github.com/ijkzen/artemis/internal/ui"
	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version.Version)
		return
	}
	managed := ui.ManagedConfig{
		StateDir:  defaultManagedState(),
		Binary:    bundledServerPath(),
		SpawnArgs: debugSpawnArgs(os.Getenv("ARTEMIS_PPROF_LISTEN"), os.Getenv("ARTEMIS_METRICS_LISTEN"), os.Getenv("ARTEMIS_TELEMETRY_SPANS_FILE")),
	}
	if err := ui.Run(managed); err != nil {
		fmt.Fprintln(os.Stderr, "artemis:", err)
		os.Exit(1)
	}
}

// pprofSpawnArgs translates ARTEMIS_PPROF_LISTEN into the managed server's
// --pprof-listen argument. Unset or blank keeps pprof disabled by default; the
// address travels as one argv element so extra flags cannot ride in with it.
func pprofSpawnArgs(raw string) []string {
	addr := strings.TrimSpace(raw)
	if addr == "" {
		return nil
	}
	return []string{"--pprof-listen", addr}
}

// debugSpawnArgs extends pprofSpawnArgs with opt-in metrics/telemetry flags,
// each value in its own argv element and all defaulting to off when env is unset.
func debugSpawnArgs(pprofListen, metricsListen, spansFile string) []string {
	args := pprofSpawnArgs(pprofListen)
	if v := strings.TrimSpace(metricsListen); v != "" {
		args = append(args, "--metrics-listen", v)
	}
	if v := strings.TrimSpace(spansFile); v != "" {
		args = append(args, "--telemetry-spans-file", v)
	}
	return args
}

// bundledServerPath resolves the bundled artemisd: the resources directory
// of the packaged app first, then the executable's directory, then the
// development build in bin/. An empty result asks the shell to run without
// a managed child rather than to guess.
func bundledServerPath() string {
	name := "artemisd"
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	if resources, err := mygo.App.Path(mygo.PathResources); err == nil && resources != "" {
		if candidate := filepath.Join(resources, name); fileExists(candidate) {
			return candidate
		}
	}
	if exe, err := os.Executable(); err == nil {
		if candidate := filepath.Join(filepath.Dir(exe), name); fileExists(candidate) {
			return candidate
		}
	}
	for _, candidate := range []string{filepath.Join("bin", name), name} {
		if fileExists(candidate) {
			return candidate
		}
	}
	return ""
}

// defaultManagedState is the managed child's state directory under the
// desktop's own data area.
func defaultManagedState() string {
	_, _, serverState, err := ui.DefaultDesktopPaths()
	if err != nil || serverState == "" {
		return ""
	}
	return serverState
}

// fileExists reports whether a regular file is there.
func fileExists(path string) bool {
	info, err := os.Stat(path)
	return err == nil && !info.IsDir()
}
