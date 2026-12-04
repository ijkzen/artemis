// Command embed starts an Artemis server in a temporary state directory,
// connects to it through the SDK, prints the server metadata, and shuts down.
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/ijkzen/artemis/sdk/server"
)

func main() {
	dir, err := os.MkdirTemp("", "artemis-embed-*")
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = os.RemoveAll(dir) }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	srv, err := server.Start(ctx, server.Options{StateDir: dir})
	if err != nil {
		log.Fatal(err)
	}
	defer func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			log.Printf("shutdown: %v", err)
		}
	}()

	client, err := srv.Client()
	if err != nil {
		log.Fatal(err)
	}
	meta := client.Meta()
	fmt.Printf("protocol=%s server=%s fingerprint=%s capabilities=%v\n",
		meta.ProtocolVersion, meta.ServerVersion, meta.Fingerprint, meta.Capabilities)
}
