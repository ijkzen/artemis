//go:build e2e

package e2e_test

import (
	"bytes"
	"image/png"
	"os"
	"testing"
	"time"
)

// TestDesktopSmoke protects the desktop shell's real-window startup path:
// an e2e build links the Automation plugin, opens its main window with
// native UI content, answers the automation protocol, paints a PNG
// capture, and exits through File > Quit Artemis without leaving its
// socket behind. It launches with no managed daemon beside it, so it
// covers the bare startup, not the attached one the connection tests do.
func TestDesktopSmoke(t *testing.T) {
	t.Parallel()

	f := startApp(t, startOptions{withoutDaemon: true})
	win := f.winID

	if kind := windowKind(f, win); kind != "content" {
		t.Errorf("main window kind = %q, want content (native UI)", kind)
	}

	tree := f.client.tree(win)
	if len(tree.Nodes) == 0 {
		t.Error("the main window's accessibility tree is empty")
	}

	data, width, height, err := f.client.capture(win)
	if err != nil {
		t.Fatalf("capture: %v", err)
	}
	config, err := png.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("the capture is not a PNG: %v", err)
	}
	if config.Width != width || config.Height != height || config.Width < 200 || config.Height < 200 {
		t.Errorf("capture is %dx%d, reported %dx%d", config.Width, config.Height, width, height)
	}

	// Quit through the shell's own menu path; its answer may not arrive
	// because the app exits while handling the request.
	f.quitViaMenu()
	select {
	case <-f.done:
	case <-time.After(15 * time.Second):
		t.Fatalf("artemis did not quit through File > Quit Artemis\n%s", f.output.String())
	}
	if _, err := os.Lstat(f.socket); !os.IsNotExist(err) {
		t.Errorf("the automation socket remains after quit: %v", err)
	}
}

// windowKind reads the kind of the window of id from a fresh listing.
func windowKind(f *appFixture, id int) string {
	for _, w := range f.client.windows() {
		if w.ID == id {
			return w.Kind
		}
	}
	return ""
}
