package geo

import (
	"math"
	"testing"
)

// Reference values from GDAL/PROJ: printf 'lon lat' | gdaltransform -s_srs EPSG:4326
// -t_srs EPSG:32618.
func TestToUTMMatchesPROJ(t *testing.T) {
	cases := []struct {
		name     string
		lon, lat float64
		x, y     float64
	}{
		{"Washington Monument", -77.0353, 38.8895, 323478.063369666, 4306483.2418158},
		{"US Capitol", -77.0091, 38.8899, 325751.572291868, 4306477.25868249},
		{"Laurel MD", -76.8, 39.1, 344349.184351016, 4329416.0433215},
	}
	for _, c := range cases {
		p := ToUTM(c.lon, c.lat)
		if math.Abs(p.X-c.x) > 0.01 || math.Abs(p.Y-c.y) > 0.01 {
			t.Errorf("%s: got (%.3f, %.3f), PROJ says (%.3f, %.3f)", c.name, p.X, p.Y, c.x, c.y)
		}
		lon, lat := FromUTM(p)
		if math.Abs(lon-c.lon) > 1e-8 || math.Abs(lat-c.lat) > 1e-8 {
			t.Errorf("%s: round trip gave (%.9f, %.9f)", c.name, lon, lat)
		}
	}
}

// A shape that runs east along y=0, loops up and around, and comes back west along the
// same street (y=0) — the geometry of an out-and-back loop deviation.
func overlapShape() *Line {
	return NewLine([]XY{{0, 0}, {1000, 0}, {1000, 200}, {500, 200}, {500, 0}, {0, 0}})
}

func TestProjectWindowPicksTheRightPass(t *testing.T) {
	l := overlapShape()
	p := XY{250, 3} // on the shared street

	// Global nearest is ambiguous between the outbound pass (m=250) and the return
	// pass (m=2150); whichever it picks, it is wrong for one of the two buses.
	out := l.ProjectWindow(p, 0, 600)
	if math.Abs(out.M-250) > 1e-9 {
		t.Errorf("outbound bus: m=%.1f, want 250", out.M)
	}
	ret := l.ProjectWindow(p, 1900, 2400)
	if math.Abs(ret.M-2150) > 1e-9 {
		t.Errorf("returning bus: m=%.1f, want 2150", ret.M)
	}
	if math.Abs(out.Off-3) > 1e-9 || math.Abs(ret.Off-3) > 1e-9 {
		t.Errorf("offsets %.3f %.3f, want 3", out.Off, ret.Off)
	}
}

func TestProjectWindowClampsInsideSegment(t *testing.T) {
	l := NewLine([]XY{{0, 0}, {1000, 0}})
	got := l.ProjectWindow(XY{900, 0}, 0, 400)
	if got.M != 400 || got.Off != 500 {
		t.Errorf("got m=%v off=%v, want the window edge m=400 off=500", got.M, got.Off)
	}
}

func TestAtAndSlice(t *testing.T) {
	l := overlapShape()
	if l.Length() != 2400 {
		t.Fatalf("length %v", l.Length())
	}
	if p := l.At(1100); p != (XY{1000, 100}) {
		t.Errorf("At(1100) = %v", p)
	}
	s := l.Slice(900, 1300)
	if math.Abs(s.Length()-400) > 1e-9 {
		t.Errorf("slice length %v", s.Length())
	}
	if s.Pts[0] != (XY{900, 0}) || s.Pts[len(s.Pts)-1] != (XY{900, 200}) {
		t.Errorf("slice ends %v %v", s.Pts[0], s.Pts[len(s.Pts)-1])
	}
}

func TestOffsetIsRightOfTravel(t *testing.T) {
	l := NewLine([]XY{{0, 0}, {100, 0}, {100, 100}})
	o := l.Offset(5)
	if o[0] != (XY{0, -5}) {
		t.Errorf("start %v, want (0,-5)", o[0])
	}
	// The corner miters to (105, -5).
	if math.Abs(o[1].X-105) > 1e-9 || math.Abs(o[1].Y+5) > 1e-9 {
		t.Errorf("corner %v, want (105,-5)", o[1])
	}
}

// Two unit squares sharing an edge dissolve to one 6-unit outline; the shared edge goes.
func TestOutlineDissolvesSharedEdges(t *testing.T) {
	a := []XY{{X: 0, Y: 0}, {X: 1, Y: 0}, {X: 1, Y: 1}, {X: 0, Y: 1}}
	b := []XY{{X: 1, Y: 0}, {X: 2, Y: 0}, {X: 2, Y: 1}, {X: 1, Y: 1}}
	total := 0.0
	for _, l := range Outline([][]XY{a, b}) {
		total += NewLine(l).Length()
		for i := 0; i+1 < len(l); i++ {
			if l[i].X == 1 && l[i+1].X == 1 {
				t.Errorf("shared edge survived: %v", l)
			}
		}
	}
	if total != 6 {
		t.Errorf("outline length %v, want 6", total)
	}
}

// A T-junction: the right square's left side has a midpoint vertex the left square's
// right side does not. The shared border must still cancel.
func TestOutlineHandlesTJunctions(t *testing.T) {
	a := []XY{{X: 0, Y: 0}, {X: 1, Y: 0}, {X: 1, Y: 1}, {X: 0, Y: 1}}
	b := []XY{{X: 1, Y: 0}, {X: 2, Y: 0}, {X: 2, Y: 1}, {X: 1, Y: 1}, {X: 1, Y: 0.5}}
	total := 0.0
	for _, l := range Outline([][]XY{a, b}) {
		total += NewLine(l).Length()
	}
	if total != 6 {
		t.Errorf("outline length %v, want 6", total)
	}
}

// A square loop of street 400 m on a side: the hull is one ring covering the square
// (the inside is a hole the fill closes), and a far-off 20 m stub is dropped as a speck.
func TestHullFillsAndDropsSpecks(t *testing.T) {
	sq := []XY{{X: 0, Y: 0}, {X: 400, Y: 0}, {X: 400, Y: 400}, {X: 0, Y: 400}, {X: 0, Y: 0}}
	stub := []XY{{X: 2000, Y: 0}, {X: 2020, Y: 0}}
	rings := Hull([][]XY{sq, stub}, 10, 30, 40, 20000)
	if len(rings) != 1 {
		t.Fatalf("%d rings, want 1 (the square; the stub is a speck, the inside a filled hole)", len(rings))
	}
	bb := EmptyBBox()
	for _, p := range rings[0] {
		bb.Extend(p)
	}
	if bb.Min.X > -20 || bb.Max.X < 420 || bb.Max.X > 450 {
		t.Errorf("hull spans x %.0f..%.0f, want about -30..430", bb.Min.X, bb.Max.X)
	}
}

// Cover keeps a hole bigger than maxHole, and its rings' signed areas net it out.
func TestCoverKeepsBigHoles(t *testing.T) {
	sq := []XY{{X: 0, Y: 0}, {X: 400, Y: 0}, {X: 400, Y: 400}, {X: 0, Y: 400}, {X: 0, Y: 0}}
	rings := Cover([][]XY{sq}, 10, 30, 0, 20000, 50000)
	if want := 460.0*460 - 340*340; len(rings) != 2 || math.Abs(Area(rings)-want) > 0.05*want {
		t.Errorf("%d rings of %.0f m², want 2 of about %.0f", len(rings), Area(rings), want)
	}
	if rings = Cover([][]XY{sq}, 10, 30, 0, 20000, 200000); len(rings) != 1 {
		t.Errorf("%d rings, want the hole filled", len(rings))
	}
}
