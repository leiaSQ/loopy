package walkshed

import (
	"math"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

// A plus-shaped street grid: a 1 km east-west street crossed at its middle by a 1 km
// north-south street, plus a motorway (not walkable) running parallel 50 m north.
func plus() *osm.Network {
	return &osm.Network{Ways: []osm.Way{
		{ID: 1, Walk: true, Nodes: []int64{1, 2, 3}, Pts: []geo.XY{{X: 0, Y: 0}, {X: 500, Y: 0}, {X: 1000, Y: 0}}},
		{ID: 2, Walk: true, Nodes: []int64{4, 2, 5}, Pts: []geo.XY{{X: 500, Y: -500}, {X: 500, Y: 0}, {X: 500, Y: 500}}},
		{ID: 3, Walk: false, Nodes: []int64{6, 7}, Pts: []geo.XY{{X: 0, Y: 50}, {X: 1000, Y: 50}}},
	}}
}

func TestBuildSplitsAtJunctions(t *testing.T) {
	g := Build(plus())
	if len(g.Edges) != 4 || len(g.Nodes) != 5 {
		t.Fatalf("got %d edges / %d nodes, want 4 / 5", len(g.Edges), len(g.Nodes))
	}
}

func TestSearchAndDistAt(t *testing.T) {
	g := Build(plus())
	// A stop 10 m south of the east-west street, 100 m from the west end.
	src, ok := g.Nearest(geo.XY{X: 100, Y: -10}, 50)
	if !ok || math.Abs(src.Off-10) > 1e-9 {
		t.Fatalf("snap %+v %v", src, ok)
	}
	r := g.Search([]Snap{src}, 700)

	cases := []struct {
		p    geo.XY
		want float64
	}{
		{geo.XY{X: 500, Y: 200}, 10 + 400 + 200}, // round the corner
		{geo.XY{X: 50, Y: 0}, 10 + 50},           // same edge, behind the stop
		{geo.XY{X: 500, Y: 400}, math.Inf(1)},    // 810 m: beyond the cutoff
		// 5 m from the motorway but it is not walkable, so it snaps 45 m to the street:
		// 10 + 700 along + 45 off = 755 > 700.
		{geo.XY{X: 800, Y: 45}, math.Inf(1)},
		{geo.XY{X: 600, Y: 45}, 10 + 500},
	}
	for _, c := range cases {
		s, ok := g.Nearest(c.p, 100)
		if !ok {
			t.Fatalf("%v did not snap", c.p)
		}
		got := r.DistAt(s)
		want := c.want
		if !math.IsInf(want, 1) {
			want += s.Off
		}
		if math.Abs(got-want) > 1e-6 && !(math.IsInf(got, 1) && math.IsInf(want, 1)) {
			t.Errorf("DistAt(%v) = %v, want %v", c.p, got, want)
		}
	}

	// The budget after the stop's 10 m is 690: the west edge fully (100 m behind the stop,
	// 400 ahead to the junction), then 290 m out along each of the other three arms.
	total := 0.0
	for _, l := range r.Reached() {
		total += l.Length()
	}
	if math.Abs(total-(500+3*290)) > 1e-6 {
		t.Errorf("reached %.1f m, want %.1f", total, 500.0+3*290)
	}
}

func TestPathAroundTheCorner(t *testing.T) {
	g := Build(plus())
	from, _ := g.Nearest(geo.XY{X: 100, Y: 0}, 10)
	to, _ := g.Nearest(geo.XY{X: 500, Y: 300}, 10)
	l, line, ok := g.Path(from, to)
	if !ok || math.Abs(l-700) > 1e-9 || math.Abs(line.Length()-700) > 1e-9 {
		t.Fatalf("path %v %v ok=%v, want 700 m", l, line.Length(), ok)
	}
	if line.Pts[0] != (geo.XY{X: 100, Y: 0}) || line.Pts[len(line.Pts)-1] != (geo.XY{X: 500, Y: 300}) {
		t.Errorf("path runs %v -> %v", line.Pts[0], line.Pts[len(line.Pts)-1])
	}
	// Same edge, backwards.
	a, _ := g.Nearest(geo.XY{X: 400, Y: 0}, 10)
	if l, line, ok := g.Path(a, from); !ok || l != 300 || line.Pts[0].X != 400 {
		t.Errorf("same-edge path %v %v", l, line.Pts)
	}
}

// Two stops at opposite ends of the east-west street, each with a 300 m budget: the
// first reaches m 0..400 (stop at 100), the second m 700..1000 plus up the cross street.
// What only the first reaches is everything it reaches, minus the overlap.
func TestReachedOnly(t *testing.T) {
	g := Build(plus())
	a, _ := g.Nearest(geo.XY{X: 100, Y: 0}, 10)
	b, _ := g.Nearest(geo.XY{X: 600, Y: 0}, 10)
	ra := g.Search([]Snap{a}, 450) // reaches 0..500 and 50 m up/down the cross street
	rb := g.Search([]Snap{b}, 150) // reaches 450..750 and 50 m up/down the cross street
	total := 0.0
	for _, l := range ra.ReachedOnly(rb) {
		total += l.Length()
	}
	// ra: west edge 0..500 = 500 (100 back, 400 ahead to the junction), 50 m on each of
	// the three other arms = 150. rb covers 450..500 of the west edge, all 50 m of the
	// east arm ra reached, and 50 m of each cross arm. Left: 450.
	if math.Abs(total-450) > 1e-6 {
		t.Errorf("only-a length %.1f, want 450", total)
	}
}

func TestSubtract(t *testing.T) {
	got := subtract([][2]float64{{0, 10}, {20, 30}}, [][2]float64{{2, 4}, {8, 22}, {29, 40}})
	want := [][2]float64{{0, 2}, {4, 8}, {22, 29}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("got %v, want %v", got, want)
		}
	}
}
