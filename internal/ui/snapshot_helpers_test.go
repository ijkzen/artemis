package ui

import (
	"image/png"
	"os"
	"path/filepath"
	"testing"

	"github.com/egoist/mygo/ui"
)

// writeSnapshot encodes the tester's last frame to dir/name. The review tests
// call it only when ARTEMIS_UI_SNAPSHOT names a directory.
func writeSnapshot(t *testing.T, dir, name string, tt *ui.Tester) {
	t.Helper()
	img := tt.Image()
	if img == nil {
		t.Fatalf("%s: the tester rendered no image", name)
	}
	file, err := os.Create(filepath.Join(dir, name))
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if err := png.Encode(file, img); err != nil {
		_ = file.Close()
		t.Fatalf("%s: %v", name, err)
	}
	if err := file.Close(); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
}
