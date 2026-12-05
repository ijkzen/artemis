package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/ijkzen/artemis/internal/auth"
	"github.com/ijkzen/artemis/internal/state"
	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

// runDB implements `artemisd db check|rebuild`.
//
// A live server owns the state-directory lock and is the only process allowed
// to write projections, so the command first routes through it over the local
// pinned-TLS API. When no server is reachable it opens the state directory
// itself, which acquires the same lock. Either path therefore runs under the
// state-directory lock and reports the same structured result.
func runDB(args []string) int {
	if len(args) == 0 {
		fmt.Fprintln(os.Stderr, "usage: artemisd db check|rebuild [--state-dir DIR] [--session ID | --all] [--json]")
		return 2
	}
	mode := args[0]
	if mode != state.ProjectionModeCheck && mode != state.ProjectionModeRebuild {
		fmt.Fprintf(os.Stderr, "artemisd db: unknown command %q; want check or rebuild\n", mode)
		return 2
	}

	flags := flag.NewFlagSet("artemisd db "+mode, flag.ContinueOnError)
	flags.SetOutput(os.Stderr)
	stateDir := flags.String("state-dir", "", "state directory (default: the platform data directory)")
	sessionID := flags.String("session", "", "check or rebuild one session")
	all := flags.Bool("all", false, "check or rebuild every session")
	jsonOutput := flags.Bool("json", false, "print the structured report as JSON")
	if err := flags.Parse(args[1:]); err != nil {
		return 2
	}
	if (*sessionID == "") == !*all {
		fmt.Fprintln(os.Stderr, "artemisd db: exactly one of --session and --all is required")
		return 2
	}
	if *sessionID != "" && !protocol.ValidID(*sessionID) {
		fmt.Fprintf(os.Stderr, "artemisd db: invalid session ID %q\n", *sessionID)
		return 2
	}
	dir := *stateDir
	if dir == "" {
		var err error
		dir, err = state.DefaultDir()
		if err != nil {
			fmt.Fprintf(os.Stderr, "artemisd db: %v\n", err)
			return 2
		}
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	target := state.ProjectionTarget{SessionID: *sessionID, All: *all}
	report, err := maintainProjections(ctx, dir, mode, target)
	if err != nil {
		fmt.Fprintf(os.Stderr, "artemisd db %s: %v\n", mode, err)
		return 2
	}
	if *jsonOutput {
		encoder := json.NewEncoder(os.Stdout)
		encoder.SetIndent("", "  ")
		if err := encoder.Encode(report); err != nil {
			fmt.Fprintf(os.Stderr, "artemisd db %s: encode report: %v\n", mode, err)
			return 2
		}
	} else {
		printProjectionReport(mode, report)
	}
	if !report.Clean {
		return 1
	}
	return 0
}

// maintainProjections prefers a live server and falls back to opening the
// state directory when none is reachable.
func maintainProjections(ctx context.Context, dir, mode string, target state.ProjectionTarget) (state.ProjectionReport, error) {
	report, liveErr := liveProjectionMaintenance(ctx, dir, mode, target)
	if liveErr == nil {
		return report, nil
	}
	// A live server that answered but rejected the request is authoritative;
	// retrying the same operation offline would only fail on the lock.
	var apiErr *sdk.APIError
	var pinErr *sdk.PinMismatchError
	var incompatible *sdk.IncompatibleError
	if errors.As(liveErr, &apiErr) || errors.As(liveErr, &pinErr) || errors.As(liveErr, &incompatible) {
		return state.ProjectionReport{}, liveErr
	}

	store, err := state.Open(ctx, dir)
	if err != nil {
		if errors.Is(err, state.ErrLocked) {
			return state.ProjectionReport{}, fmt.Errorf(
				"a server holds the state directory but maintenance routing failed: %w", liveErr)
		}
		return state.ProjectionReport{}, err
	}
	defer func() { _ = store.Close() }()

	if mode == state.ProjectionModeRebuild {
		return store.RebuildProjections(ctx, target)
	}
	return store.CheckProjections(ctx, target)
}

// liveDiscovery is the subset of <state>/server.json the command needs.
type liveDiscovery struct {
	Endpoint    string `json:"endpoint"`
	Fingerprint string `json:"fingerprint"`
}

// liveProjectionMaintenance asks the running daemon to perform the operation.
// A missing discovery file or token reports an error, and the caller falls
// back to the offline path.
func liveProjectionMaintenance(ctx context.Context, dir, mode string, target state.ProjectionTarget) (state.ProjectionReport, error) {
	raw, err := os.ReadFile(filepath.Join(dir, "server.json"))
	if err != nil {
		return state.ProjectionReport{}, fmt.Errorf("no live server: %w", err)
	}
	var discovery liveDiscovery
	if err := json.Unmarshal(raw, &discovery); err != nil {
		return state.ProjectionReport{}, fmt.Errorf("decode discovery file: %w", err)
	}
	if discovery.Endpoint == "" || discovery.Fingerprint == "" {
		return state.ProjectionReport{}, errors.New("discovery file has no endpoint or fingerprint")
	}
	token, err := os.ReadFile(filepath.Join(dir, auth.LocalTokenFile))
	if err != nil {
		return state.ProjectionReport{}, fmt.Errorf("read local token: %w", err)
	}
	pin, err := protocol.ParseFingerprint(discovery.Fingerprint)
	if err != nil {
		return state.ProjectionReport{}, fmt.Errorf("parse server fingerprint: %w", err)
	}
	client, err := sdk.NewClient(sdk.Config{
		Endpoint: discovery.Endpoint,
		Token:    sdk.StaticToken(strings.TrimSpace(string(token))),
		Pin:      pin,
	})
	if err != nil {
		return state.ProjectionReport{}, err
	}
	defer func() { _ = client.Close() }()
	if err := client.Connect(ctx); err != nil {
		return state.ProjectionReport{}, err
	}

	request := &protocol.ProjectionMaintenanceRequest{
		Mode: protocol.ProjectionMaintenanceRequestMode(mode),
	}
	if target.SessionID != "" {
		request.SessionID = protocol.NewOptID(protocol.ID(target.SessionID))
	} else {
		request.All = protocol.NewOptBool(true)
	}
	live, err := client.API().RunProjectionMaintenance(ctx, request)
	if err != nil {
		return state.ProjectionReport{}, err
	}
	return reportFromWire(live), nil
}

// reportFromWire converts the API shape to the state report the offline path
// produces, so both print identically.
func reportFromWire(live *protocol.ProjectionMaintenanceReport) state.ProjectionReport {
	if live == nil {
		return state.ProjectionReport{}
	}
	report := state.ProjectionReport{
		Mode:     string(live.Mode),
		Sessions: int(live.Sessions),
		Drift:    make([]state.ProjectionDrift, 0, len(live.Drift)),
		Repaired: int(live.Repaired),
		Clean:    live.Clean,
	}
	for _, drift := range live.Drift {
		item := state.ProjectionDrift{
			SessionID: string(drift.SessionID),
			Table:     drift.Table,
			Key:       drift.Key,
			Kind:      string(drift.Kind),
		}
		item.Field = drift.Field.Value
		item.LiveValue = drift.LiveValue.Value
		item.RebuiltValue = drift.RebuiltValue.Value
		report.Drift = append(report.Drift, item)
	}
	for _, skip := range live.Skipped {
		report.Skipped = append(report.Skipped, state.ProjectionSkip{
			SessionID: string(skip.SessionID), Reason: string(skip.Reason),
		})
	}
	for _, failure := range live.Failures {
		report.Failures = append(report.Failures, state.ProjectionFailure{
			SessionID: string(failure.SessionID), Error: failure.Error,
		})
	}
	return report
}

func printProjectionReport(mode string, report state.ProjectionReport) {
	fmt.Printf("%s: %d sessions, %d drift, %d repaired\n",
		mode, report.Sessions, len(report.Drift), report.Repaired)
	for _, drift := range report.Drift {
		field := drift.Field
		if field != "" {
			field = " " + field
		}
		fmt.Printf("  %s %s%s %s: live=%q rebuilt=%q\n",
			drift.SessionID, drift.Table, field, drift.Kind, drift.LiveValue, drift.RebuiltValue)
	}
	for _, skip := range report.Skipped {
		fmt.Printf("  %s skipped: %s\n", skip.SessionID, skip.Reason)
	}
	for _, failure := range report.Failures {
		fmt.Printf("  %s failed: %s\n", failure.SessionID, failure.Error)
	}
	if report.Clean {
		fmt.Println("clean")
	} else if mode == state.ProjectionModeRebuild {
		fmt.Println("not clean: run rebuild again or inspect the failures")
	}
}
