package osm

import (
	"math"
	"testing"
)

func TestAssembleJoinsSplitRing(t *testing.T) {
	// A square split into two ways, the second drawn backwards.
	a := [][2]float64{{0, 0}, {1, 0}, {1, 1}}
	b := [][2]float64{{0, 0}, {0, 1}, {1, 1}}
	rings := assemble([][][2]float64{a, b})
	if len(rings) != 1 || len(rings[0]) != 5 || rings[0][0] != rings[0][4] {
		t.Fatalf("got %v", rings)
	}
	if got := assemble([][][2]float64{{{0, 0}, {1, 0}}}); len(got) != 0 {
		t.Errorf("an open segment made a ring: %v", got)
	}
}

func TestRingAreaIsMetres(t *testing.T) {
	// About 0.001° square at DC's latitude: ~86.8 m x 111 m.
	r := [][2]float64{{-77, 38.9}, {-76.999, 38.9}, {-76.999, 38.901}, {-77, 38.901}, {-77, 38.9}}
	a, _, _ := ringAreaCentroid(r)
	if math.Abs(a-9640) > 150 {
		t.Errorf("area %.0f m², want about 9640", a)
	}
}
