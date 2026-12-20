// Command artemis-mobile is the Artemis phone client: the mobile shell over
// the servers it has paired with. It is remote-only — it bundles no server
// and manages no child; the desktop client runs the server it attaches to.
package main

import (
	"fmt"
	"os"

	_ "github.com/egoist/mygo/locales/zh-Hans"

	"github.com/ijkzen/artemis/internal/mobileui"
	"github.com/ijkzen/artemis/internal/version"
)

func main() {
	if len(os.Args) > 1 && os.Args[1] == "version" {
		fmt.Println(version.Version)
		return
	}
	if err := mobileui.Run(mobileui.MobileConfig{}); err != nil {
		fmt.Fprintln(os.Stderr, "artemis-mobile:", err)
		os.Exit(1)
	}
}
