package clientui

import (
	"math"
	"testing"

	"github.com/egoist/mygo/ui"
)

// The shimmer's band is out of the box at the cycle's ends and sweeps from
// the left edge to the right over its first half, so the reference's 4 s
// gradient pass is reproduced without animating layout.
func TestShimmerBandSweepsAcrossTheGlyphs(t *testing.T) {
	t.Parallel()
	for _, phase := range []float32{0, 0.5, 0.75, 0.999} {
		if stops := shimmerStops(phase); stops != nil {
			t.Errorf("phase %v has a band: %+v", phase, stops)
		}
	}

	// The transparent middle of the band walks left to right.
	center := func(stops []ui.GradientStop) float32 {
		for _, stop := range stops {
			if stop.Color.A == 0 {
				return stop.At
			}
		}
		return -1
	}
	left := center(shimmerStops(0.125))
	middle := center(shimmerStops(0.25))
	right := center(shimmerStops(0.375))
	if left < 0 || middle < 0 || right < 0 {
		t.Fatalf("a band has no transparent middle: %v %v %v", left, middle, right)
	}
	if !(left < middle && middle < right) {
		t.Errorf("the band does not sweep left to right: %v %v %v", left, middle, right)
	}
	if math.Abs(float64(middle)-0.5) > 0.001 {
		t.Errorf("the band's middle at half time = %v, want 0.5", middle)
	}

	// Stops stay ordered and reach the box's end, as a gradient requires.
	for _, phase := range []float32{0.1, 0.2, 0.25, 0.3, 0.4} {
		stops := shimmerStops(phase)
		if len(stops) < 2 {
			t.Fatalf("phase %v: stops = %+v", phase, stops)
		}
		for i := 1; i < len(stops); i++ {
			if stops[i].At <= stops[i-1].At {
				t.Errorf("phase %v: stops out of order at %d: %+v", phase, i, stops)
			}
		}
		if last := stops[len(stops)-1]; last.At != 1 {
			t.Errorf("phase %v: last stop = %+v, want a stop at 1", phase, last)
		}
	}
}
