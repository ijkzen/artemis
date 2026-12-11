//go:build darwin && !ios

package clientui

import (
	"fmt"
	"image"
	"image/color"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"testing"

	"github.com/egoist/mygo/ui"
)

const textRenderProbe = "ARTEMIS_TEXT_RENDER_PROBE"

func TestZCodeTextRenderingProbe(t *testing.T) {
	mode := os.Getenv(textRenderProbe)
	if mode == "" {
		t.Skip("subprocess probe")
	}
	if mode == "thin" {
		UseZCodeTextRendering()
	}

	tt := ui.NewTester(func(c *ui.Context) {
		c.SetTheme(ThemeFor(false))
		// Measure text ink over a known white page: the theme's page color
		// is not what this probe compares, and a tinted page would count as
		// ink in every pixel.
		ui.Column(c).Fill().Background(ui.Hex("#ffffff")).Children(func() {
			ui.Text(c, "Fix the relay reconnect loop 中文字体").FontSize(14).TextColor(ui.Hex("#171717"))
		})
	}, 800, 200)
	tt.SetScale(2)
	tt.Frame()
	fmt.Printf("ARTEMIS_INK=%d\n", imageInk(tt.Image()))
}

func TestZCodeTextRenderingReducesInk(t *testing.T) {
	if os.Getenv(textRenderProbe) != "" {
		return
	}
	normal := renderProbeInk(t, "normal")
	thin := renderProbeInk(t, "thin")
	if thin >= normal {
		t.Fatalf("thin text ink = %d, default = %d; want a reduction", thin, normal)
	}
	if reduction := 1 - float64(thin)/float64(normal); reduction < 0.10 {
		t.Fatalf("ink reduction = %.2f%% (normal %d, thin %d), want at least 10%%", reduction*100, normal, thin)
	}
}

func TestDarwinFontStackKeepsLatinSF(t *testing.T) {
	const want = "SF Pro Text"
	if got := ThemeFor(false).Font; got != want {
		t.Fatalf("light font stack = %q, want %q", got, want)
	}
	if got := ThemeFor(true).Font; got != want {
		t.Fatalf("dark font stack = %q, want %q", got, want)
	}
}

func renderProbeInk(t *testing.T, mode string) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^TestZCodeTextRenderingProbe$", "-test.count=1", "-test.v")
	// The probe child is test infrastructure; the race runtime's one-second
	// exit sleep would only slow the run.
	cmd.Env = append(os.Environ(), textRenderProbe+"="+mode, "GORACE=atexit_sleep_ms=0")
	output, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s probe: %v\n%s", mode, err, output)
	}
	_, value, ok := strings.Cut(string(output), "ARTEMIS_INK=")
	if !ok {
		t.Fatalf("%s probe has no ink measurement:\n%s", mode, output)
	}
	line, _, _ := strings.Cut(value, "\n")
	ink, err := strconv.Atoi(strings.TrimSpace(line))
	if err != nil {
		t.Fatalf("%s probe ink: %v\n%s", mode, err, output)
	}
	return ink
}

func imageInk(img image.Image) int {
	bounds := img.Bounds()
	sum := 0
	for y := bounds.Min.Y; y < bounds.Max.Y; y++ {
		for x := bounds.Min.X; x < bounds.Max.X; x++ {
			c := color.NRGBAModel.Convert(img.At(x, y)).(color.NRGBA)
			sum += (255 - int(c.R)) * int(c.A) / 255
		}
	}
	return sum
}
