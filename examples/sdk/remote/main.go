// Command remote connects to an Artemis server over pinned TLS and prints its
// metadata. The token is read from an environment variable so it never appears
// in the process arguments.
package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"os"
	"time"

	"github.com/ijkzen/artemis/protocol"
	"github.com/ijkzen/artemis/sdk"
)

func main() {
	endpoint := flag.String("endpoint", "", "server HTTPS endpoint")
	fingerprint := flag.String("pin", "", "server certificate fingerprint (sha256:...)")
	tokenEnv := flag.String("token-env", "ARTEMIS_TOKEN", "environment variable holding the bearer token")
	flag.Parse()

	if *endpoint == "" || *fingerprint == "" {
		flag.Usage()
		os.Exit(2)
	}
	pin, err := protocol.ParseFingerprint(*fingerprint)
	if err != nil {
		log.Fatalf("invalid pin: %v", err)
	}
	token := os.Getenv(*tokenEnv)
	if token == "" {
		log.Fatalf("%s is not set", *tokenEnv)
	}

	client, err := sdk.NewClient(sdk.Config{
		Endpoint: *endpoint,
		Pin:      pin,
		Token:    sdk.StaticToken(token),
	})
	if err != nil {
		log.Fatal(err)
	}
	defer func() { _ = client.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.Connect(ctx); err != nil {
		log.Fatal(err)
	}
	meta := client.Meta()
	fmt.Printf("protocol=%s server=%s fingerprint=%s capabilities=%v\n",
		meta.ProtocolVersion, meta.ServerVersion, meta.Fingerprint, meta.Capabilities)
}
