// Command artemis-relay is the self-hosted relay.
package main

import (
	"fmt"

	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	fmt.Println("artemis-relay", version.Version)
}
