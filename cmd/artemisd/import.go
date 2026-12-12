package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"github.com/ijkzen/artemis/internal/config"
	"github.com/ijkzen/artemis/internal/credential"
	"github.com/ijkzen/artemis/internal/definition"
	"github.com/ijkzen/artemis/internal/state"
)

// runImport implements `artemisd import`: the one-way OpenCode import
// (GLOSSARY: OpenCode import). It converts OpenCode configuration and
// definition files into the regular Artemis paths, reports the mapped and
// dropped definitions, imports API-key credentials only when asked, and never
// turns a configuration problem into a failure — a problem is a dropped
// entry. Conflicts that need --force exit 1.
func runImport(args []string) int {
	flags := flag.NewFlagSet("artemisd import", flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	global := flags.Bool("global", false, "import OpenCode's global configuration and definitions")
	workspace := flags.String("workspace", "", "import a workspace's OpenCode project configuration and definitions")
	credentials := flags.Bool("credentials", false, "import OpenCode's API-key credentials into the credential store")
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	dryRun := flags.Bool("dry-run", false, "report what would change and write nothing")
	force := flags.Bool("force", false, "overwrite conflicting definitions, keeping a timestamped backup")
	jsonOutput := flags.Bool("json", false, "print the structured report as JSON")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if !*global && *workspace == "" {
		fmt.Fprintln(os.Stderr, "usage: artemisd import [--global] [--workspace DIR] [--credentials] [--state-dir DIR] [--dry-run] [--force] [--json]")
		fmt.Fprintln(os.Stderr, "artemisd import: select a scope with --global or --workspace")
		return 2
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	opts := config.OpenCodeImportOptions{
		Workspace:   *workspace,
		Global:      *global,
		Credentials: *credentials,
		DryRun:      *dryRun,
		Force:       *force,
	}
	if *credentials && !*dryRun {
		dir := *stateDir
		if dir == "" {
			var err error
			dir, err = state.DefaultDir()
			if err != nil {
				fmt.Fprintf(os.Stderr, "artemisd import: %v\n", err)
				return 2
			}
		}
		stateStore, err := state.Open(ctx, dir)
		if err != nil {
			fmt.Fprintf(os.Stderr,
				"artemisd import: open the state directory %s: %v\n"+
					"stop a running server first, or run without --credentials\n", dir, err)
			return 2
		}
		defer func() { _ = stateStore.Close() }()
		store, err := credential.New(credential.Options{State: stateStore})
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd import: %v\n", err)
			return 2
		}
		opts.Store = store
	}
	opts.ValidateDefinition = definition.ValidateDefinition

	report, err := config.ImportOpenCode(ctx, opts)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd import: %v\n", err)
		return 2
	}
	if *jsonOutput {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd import: encode report: %v\n", err)
			return 2
		}
	} else {
		printImportReport(report)
	}
	if len(report.Conflicts) > 0 {
		fmt.Fprintln(os.Stderr, "artemisd import: conflicts were skipped; use --force to overwrite them")
		return 1
	}
	return 0
}

// printImportReport renders the report for a human.
func printImportReport(report *config.OpenCodeImportReport) {
	heading := "opencode import"
	if report.DryRun {
		heading += " (dry run, nothing written)"
	}
	fmt.Printf("%s: %d mapped, %d dropped, %d conflicts\n",
		heading, len(report.Mapped), len(report.Dropped), len(report.Conflicts))
	for _, entry := range report.Mapped {
		fmt.Printf("  + %s %s -> %s (%s)\n", entry.Scope, entry.Kind, entry.Target, entry.Action)
	}
	for _, diagnostic := range report.Dropped {
		path := diagnostic.Path
		if path != "" {
			path = diagnostic.Source + " " + path
		} else {
			path = diagnostic.Source
		}
		fmt.Printf("  - %s %s %s: %s\n", diagnostic.Severity, diagnostic.Code, path, diagnostic.Message)
	}
	for _, conflict := range report.Conflicts {
		fmt.Printf("  ! conflict %s %s -> %s (use --force to overwrite)\n",
			conflict.Kind, conflict.ID, conflict.Target)
	}
	for _, written := range report.Written {
		fmt.Printf("wrote %s\n", written)
	}
	for _, backup := range report.Backups {
		fmt.Printf("backed up to %s\n", backup)
	}
	if report.CredentialsSkipped != "" {
		fmt.Printf("credentials skipped: %s\n", report.CredentialsSkipped)
	} else if len(report.CredentialsImported) > 0 {
		fmt.Printf("credentials imported: %s\n", strings.Join(report.CredentialsImported, ", "))
	}
}
