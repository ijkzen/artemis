// Command artemisd is the standalone Artemis server.
package main

import (
	"fmt"

	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	fmt.Println("artemisd", version.Version)
}
