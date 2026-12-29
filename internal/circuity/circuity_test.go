package circuity

import (
	"errors"
	"math"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

// The test town. The route drives 1-2-3-4, up, across and down, 1400 m; the direct way
// is 1-4 along the bottom, 1000 m, cut into two roads at 5.
//
//	2 ------- 3
//	|         |
//	1 --- 5 --- 4
var town = map[int64]geo.XY{1: {X: 0, Y: 0}, 2: {X: 0, Y: 200}, 3: {X: 1000, Y: 200}, 4: {X: 1000, Y: 0}, 5: {X: 500, Y: 0},
	10: {X: -300, Y: 0}, 11: {X: 1300, Y: 0}, 6: {X: 250, Y: -300}}

func road(id int64, nodes ...int64) osm.Road {
	r := osm.Road{ID: id, Class: "primary", Name: string(rune('A' + id)), Nodes: nodes}
	for _, n := range nodes {
		r.Pts = append(r.Pts, town[n])
	}
	return r
}

func shape(nodes ...int64) *geo.Line { return geo.NewLine(road(0, nodes...).Pts) }

// The stops are 100 m outside 1 and 4 on the stems 10-1 and 4-11.
func direct(t *testing.T, change func(d *osm.DriveNet), via ...int64) (Path, error) {
	t.Helper()
	d := &osm.DriveNet{Roads: []osm.Road{road(1, 10, 1), road(2, 1, 2, 3, 4), road(3, 1, 5), road(4, 5, 4), road(5, 4, 11)}}
	if change != nil {
		change(d)
	}
	if via == nil {
		via = []int64{10, 1, 2, 3, 4, 11}
	}
	s := shape(via...)
	return New(d).Direct(s, 200, s.Length()-200)
}

func TestDirect(t *testing.T) {
	const around = 1600.0 // the route itself: 100 + 1400 + 100
	for _, c := range []struct {
		name   string
		change func(d *osm.DriveNet)
		via    []int64
		want   float64
		same   bool
	}{
		{name: "straight through", want: 1200},
		{name: "highway", change: func(d *osm.DriveNet) { d.Roads[3].Highway = true }, want: around, same: true},
		{name: "private road", change: func(d *osm.DriveNet) { d.Roads[2].Barred = true }, want: around, same: true},
		{name: "one way against", change: func(d *osm.DriveNet) { d.Roads[2].Dir = -1 }, want: around, same: true},
		{name: "one way along", change: func(d *osm.DriveNet) { d.Roads[2].Dir = 1 }, want: 1200},
		{name: "no turn", change: func(d *osm.DriveNet) { d.Turns = []osm.Turn{{From: 1, Via: 1, To: 3}} }, want: around, same: true},
		{name: "only turn", change: func(d *osm.DriveNet) { d.Turns = []osm.Turn{{From: 1, Via: 1, To: 2, Only: true}} }, want: around, same: true},
		{name: "a turn restriction elsewhere", change: func(d *osm.DriveNet) { d.Turns = []osm.Turn{{From: 1, Via: 5, To: 3}} }, want: 1200},
		{name: "bollard", change: func(d *osm.DriveNet) { d.Blocked = []int64{5} }, want: around, same: true},
		// The route comes round by 6 and then takes the highway 5-4, so that stretch is
		// open to the direct path too.
		{name: "highway the route uses", change: func(d *osm.DriveNet) {
			d.Roads[3].Highway = true
			d.Roads = append(d.Roads, road(6, 1, 6, 5))
		}, via: []int64{10, 1, 6, 5, 4, 11}, want: 1200},
	} {
		p, err := direct(t, c.change, c.via...)
		if err != nil || math.Abs(p.Len-c.want) > 0.5 || p.Same != c.same || math.Abs(p.Line.Length()-p.Len) > 0.5 {
			t.Errorf("%s: %.1f m (line %.1f), same %v, %v; want %.0f, same %v", c.name, p.Len, p.Line.Length(), p.Same, err, c.want, c.same)
		}
	}
}

// A dead-end terminal: the map does not join its bay to the street, so the path follows
// the route out of it.
func TestDirectLeavesUnmappedTerminal(t *testing.T) {
	p, err := direct(t, func(d *osm.DriveNet) { d.Roads[0].Pts = []geo.XY{{X: -150, Y: 0}, {X: 0, Y: 0}} })
	if err != nil || math.Abs(p.Len-1200) > 45 {
		t.Errorf("got %+v, %v", p.Len, err)
	}
	_, err = direct(t, func(d *osm.DriveNet) { d.Roads = d.Roads[:1] })
	if !errors.Is(err, ErrNoPath) {
		t.Errorf("cut-off end: %v", err)
	}
}

func TestNoUTurn(t *testing.T) {
	// One way out of the start leads only to a dead end; turning there is not allowed.
	d := &osm.DriveNet{Roads: []osm.Road{road(1, 1, 5), road(2, 1, 10)}}
	n := New(d)
	if arcs, _, ok := n.search(snap{0, 100}, snap{0, 50}, nil, nil, -1); !ok || len(arcs) != 1 || arcs[0]%2 != 1 {
		t.Errorf("back along a two-way street: %v %v", arcs, ok)
	}
	d.Roads[0].Dir = 1
	if arcs, l, ok := New(d).search(snap{0, 100}, snap{0, 50}, nil, nil, -1); ok {
		t.Errorf("found %v, %.0f m, by turning round", arcs, l)
	}
}

// Through visits points in order and may not turn round at them.
func TestThrough(t *testing.T) {
	d := &osm.DriveNet{Roads: []osm.Road{road(1, 10, 1), road(2, 1, 2, 3, 4), road(3, 1, 5), road(4, 5, 4), road(5, 4, 11)}}
	n := New(d)
	line, at, err := n.Through([]geo.XY{{X: -100}, {X: 500, Y: 200}, {X: 1100}})
	if err != nil {
		t.Fatal(err)
	}
	if want := []float64{0, 800, 1600}; math.Abs(at[1]-want[1]) > 1 || math.Abs(at[2]-want[2]) > 1 || math.Abs(line.Length()-want[2]) > 1 {
		t.Errorf("at %v, length %.0f, want %v", at, line.Length(), want)
	}
	// Up to the top road and back to the start's side: on past 4 and round by the
	// bottom, 100+700+700+1000+100, not a U-turn back the 800 m it came.
	if _, at, err = n.Through([]geo.XY{{X: -100}, {X: 500, Y: 200}, {X: -100}}); err != nil || math.Abs(at[2]-2600) > 1 {
		t.Errorf("there and back: %v %v, want 2600", at, err)
	}
	if _, _, err = n.Through([]geo.XY{{X: -100}, {X: 500, Y: 900}}); err == nil {
		t.Error("a point off every street was accepted")
	}
}
