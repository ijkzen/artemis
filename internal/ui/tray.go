package ui

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
)

// trayIconPNG draws the tray's template icon: a 32×32 black round square
// with a notch, so the mark reads as an A. The menu bar tints template
// icons; a template icon needs alpha, not color.
func trayIconPNG() []byte {
	img := image.NewRGBA(image.Rect(0, 0, 32, 32))
	black := color.RGBA{A: 255}
	for y := 2; y < 30; y++ {
		for x := 2; x < 30; x++ {
			dx, dy := x-16, y-16
			if dx*dx+dy*dy > 13*13 {
				continue
			}
			if y >= 13 && y <= 18 && x >= 8 && x <= 24 {
				continue // the horizontal slot of an A
			}
			img.SetRGBA(x, y, black)
		}
	}
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		return nil
	}
	return buf.Bytes()
}
