// Command artemis-relay is the self-hosted relay: a stateless WSS forwarder
// between Artemis clients and servers.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"syscall"

	"github.com/ijkzen/artemis/internal/relay"
	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	os.Exit(run(os.Args[1:]))
}

func run(args []string) int {
	flags := flag.NewFlagSet("artemis-relay", flag.ContinueOnError)
	configPath := flags.String("config", relay.DefaultFileName, "path to artemis-relay.jsonc")
	check := flags.Bool("check", false, "validate the config and exit")
	showVersion := flags.Bool("version", false, "print the version and exit")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		fmt.Fprintln(os.Stderr, err)
		return 2
	}
	if *showVersion {
		fmt.Println("artemis-relay", version.Version)
		return 0
	}
	if *check {
		if err := relay.Check(*configPath); err != nil {
			fmt.Fprintf(os.Stderr, "artemis-relay: %v\n", err)
			return 1
		}
		fmt.Printf("artemis-relay: %s is valid\n", *configPath)
		return 0
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := relay.Serve(ctx, relay.ServeOptions{ConfigPath: *configPath}); err != nil {
		fmt.Fprintf(os.Stderr, "artemis-relay: %v\n", err)
		return 1
	}
	return 0
}
