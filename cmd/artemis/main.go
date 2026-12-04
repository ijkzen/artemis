// Command artemis is the desktop or mobile client, selected by GOOS.
package main

import (
	"fmt"

	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	fmt.Println("artemis", version.Version)
}
