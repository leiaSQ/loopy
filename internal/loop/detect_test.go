package loop

import (
	"math"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
)

func xy(x, y float64) geo.XY { return geo.XY{X: x, Y: y} }

func pattern(pts ...geo.XY) *gtfs.Pattern {
	return &gtfs.Pattern{RouteID: "R", Shape: geo.NewLine(pts), Stops: []gtfs.PatternStop{{M: 0}}}
}

// A corridor along y=0 with a 400 m-wide, 800 m-deep U-shaped detour between x=2000 and
// x=2400. Detection should land on the two junctions.
func TestDetectUShapedDeviation(t *testing.T) {
	p := pattern(xy(0, 0), xy(2000, 0), xy(2000, 800), xy(2400, 800), xy(2400, 0), xy(5000, 0))
	got := Detect(p, DefaultParams)
	if len(got) != 1 {
		t.Fatalf("got %d deviations, want 1: %+v", len(got), got)
	}
	d := got[0]
	if math.Abs(d.A-2000) > 30 || math.Abs(d.B-4000) > 30 {
		t.Errorf("junctions at m=%.0f..%.0f, want 2000..4000", d.A, d.B)
	}
	if math.Abs(d.Excess()-1600) > 60 {
		t.Errorf("excess %.0f, want ~1600", d.Excess())
	}
	if d.Terminal {
		t.Error("mid-route deviation flagged terminal")
	}
}

// Out-and-back spur: up a side street 700 m and straight back.
func TestDetectSpur(t *testing.T) {
	p := pattern(xy(0, 0), xy(1500, 0), xy(1500, 700), xy(1500, 0), xy(3000, 0))
	got := Detect(p, DefaultParams)
	if len(got) != 1 || math.Abs(got[0].Along-1400) > 30 {
		t.Fatalf("got %+v, want one 1400 m spur", got)
	}
}

// A grid jog — right angle turns — is not a loop.
func TestDetectIgnoresGridJogs(t *testing.T) {
	p := pattern(xy(0, 0), xy(1000, 0), xy(1000, 1000), xy(2000, 1000), xy(2000, 2000), xy(3000, 2000))
	if got := Detect(p, DefaultParams); len(got) != 0 {
		t.Errorf("grid jog detected as %+v", got)
	}
}

func TestDetectTerminalLoop(t *testing.T) {
	p := pattern(xy(0, 0), xy(3000, 0), xy(3000, 500), xy(2600, 500), xy(2600, 0))
	got := Detect(p, DefaultParams)
	if len(got) != 1 || !got[0].Terminal {
		t.Errorf("got %+v, want one terminal loop", got)
	}
}
