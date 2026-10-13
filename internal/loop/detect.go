// Package loop finds scheduled deviations in route shapes and measures what they cost
// through-riders against what they serve.
package loop

import (
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Params tune detection. The defaults are deliberately conservative: a false loop costs
// a wasted figure, a missed one costs nothing that `loopy loop` with a hand-written
// config entry cannot recover.
type Params struct {
	Step      float64 // resampling interval along the shape, m
	Ratio     float64 // a stretch is a deviation when along > Ratio * straight ...
	MinExcess float64 // ... by at least this much: along - Ratio*straight, m
	MinAlong  float64 // ignore stretches shorter than this, m
	MaxAlong  float64 // and longer than this (that is a route, not a loop), m
	Terminal  float64 // a deviation starting/ending this close to a shape end is a terminal turnaround
}

var DefaultParams = Params{Step: 25, Ratio: 2, MinExcess: 400, MinAlong: 600, MaxAlong: 8000, Terminal: 400}

// Detected is one deviation on one pattern.
type Detected struct {
	Pattern  *gtfs.Pattern
	A, B     float64 // measures where the shape leaves and rejoins the corridor
	Along    float64 // B - A
	Straight float64 // |shape(A) - shape(B)|: a lower bound on the bypass
	Terminal bool    // turnaround loop at a route end, not a mid-route deviation
	Entry    int     // index into Pattern.Stops: last stop at or before A
	Exit     int     // first stop at or after B
}

// Excess is the extra distance the deviation adds over a straight bypass. It is an
// upper bound on what cutting the loop saves, since the real bypass follows streets.
func (d Detected) Excess() float64 { return d.Along - d.Straight }

// Detect finds deviations on one pattern's shape.
//
// For every pair of points (a, b) on the shape it scores excess = along - Ratio*straight
// and takes the best-scoring pair, repeatedly, among pairs that do not overlap one
// already taken. Maximising that score lands on the junctions themselves: moving a and b
// outward along a straight corridor adds as much straight distance as along distance, and
// Ratio > 1 makes that a loss; moving them inward up the deviation's legs loses along
// distance for no gain. A lollipop loop (straight ~ 0 at the junction), an out-and-back
// spur, and a U-shaped detour that rejoins further down the corridor all score this way.
func Detect(p *gtfs.Pattern, prm Params) []Detected {
	pts, ms := p.Shape.Resample(prm.Step)
	n := len(pts)
	window := int(prm.MaxAlong/prm.Step) + 1

	type cand struct {
		i, j  int
		score float64
	}
	var cands []cand
	for i := 0; i < n; i++ {
		for j := i + 1; j < n && j-i <= window; j++ {
			along := ms[j] - ms[i]
			if along < prm.MinAlong {
				continue
			}
			s := along - prm.Ratio*geo.Dist(pts[i], pts[j])
			if s >= prm.MinExcess {
				cands = append(cands, cand{i, j, s})
			}
		}
	}
	slices.SortFunc(cands, func(a, b cand) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return a.i - b.i
	})

	var taken []cand
	for _, c := range cands {
		if slices.ContainsFunc(taken, func(t cand) bool { return c.i < t.j && t.i < c.j }) {
			continue
		}
		taken = append(taken, c)
	}
	slices.SortFunc(taken, func(a, b cand) int { return a.i - b.i })

	out := make([]Detected, 0, len(taken))
	for _, c := range taken {
		a, b := ms[c.i], ms[c.j]
		d := Detected{
			Pattern: p, A: a, B: b, Along: b - a, Straight: geo.Dist(pts[c.i], pts[c.j]),
			Terminal: a < prm.Terminal || p.Shape.Length()-b < prm.Terminal,
		}
		d.Entry, d.Exit = bracket(p.Stops, a, b)
		out = append(out, d)
	}
	return out
}

// bracket finds the last stop at or before a and the first at or after b, with a little
// slack because a stop sits at the curb a few metres from where the shape turns.
func bracket(stops []gtfs.PatternStop, a, b float64) (entry, exit int) {
	const slack = 60
	entry, exit = 0, len(stops)-1
	for i, s := range stops {
		if s.M <= a+slack {
			entry = i
		}
	}
	for i := len(stops) - 1; i >= 0; i-- {
		if stops[i].M >= b-slack {
			exit = i
		}
	}
	if exit <= entry {
		exit = min(entry+1, len(stops)-1)
	}
	return entry, exit
}

// Same reports whether two detections on different patterns of one route are the same
// physical loop: their entry and exit points are within tol metres of each other.
func Same(x, y Detected, tol float64) bool {
	if x.Pattern.RouteID != y.Pattern.RouteID || x.Pattern.Dir != y.Pattern.Dir {
		return false
	}
	return geo.Dist(x.Pattern.Shape.At(x.A), y.Pattern.Shape.At(y.A)) < tol &&
		geo.Dist(x.Pattern.Shape.At(x.B), y.Pattern.Shape.At(y.B)) < tol
}

// Inf is +Inf, for headways with no service.
var Inf = math.Inf(1)
