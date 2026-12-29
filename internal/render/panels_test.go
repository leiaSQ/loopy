package render

import (
	"math"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
)

func TestClip(t *testing.T) {
	b := geo.BBox{Min: geo.XY{X: 0, Y: 0}, Max: geo.XY{X: 10, Y: 10}}
	// In, out over the right edge, back in: two pieces of 5 and 5.
	parts := clipLine([]geo.XY{{X: 5, Y: 2}, {X: 15, Y: 2}, {X: 15, Y: 8}, {X: 5, Y: 8}}, b)
	if len(parts) != 2 || geo.NewLine(parts[0]).Length() != 5 || geo.NewLine(parts[1]).Length() != 5 {
		t.Errorf("parts %v", parts)
	}
	if got := clipLine([]geo.XY{{X: -5, Y: 5}, {X: 15, Y: 5}}, b); len(got) != 1 || geo.NewLine(got[0]).Length() != 10 {
		t.Errorf("straight through: %v", got)
	}
	if got := clipLine([]geo.XY{{X: 11, Y: 0}, {X: 11, Y: 9}}, b); got != nil {
		t.Errorf("outside: %v", got)
	}
	for _, c := range []struct {
		r    []geo.XY
		want float64
	}{
		{[]geo.XY{{X: 5, Y: 5}, {X: 15, Y: 5}, {X: 15, Y: 15}, {X: 5, Y: 15}}, 25},
		{[]geo.XY{{X: -5, Y: -5}, {X: 15, Y: -5}, {X: 15, Y: 15}, {X: -5, Y: 15}}, 100},
		{[]geo.XY{{X: 20, Y: 20}, {X: 25, Y: 20}, {X: 25, Y: 25}}, 0},
	} {
		if got := geo.Area([][]geo.XY{clipRing(c.r, b)}); math.Abs(got-c.want) > 1e-9 {
			t.Errorf("ring %v: area %v, want %v", c.r, got, c.want)
		}
	}
}
