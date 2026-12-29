// Package circuity measures how far out of its way a route goes: its length from first
// stop to last over that of the most direct path a bus could legally drive between them.
//
// The direct path is the shortest one over OpenStreetMap's roads that obeys one-way
// streets, turn restrictions and barriers and never makes a U-turn. Highways and roads a
// bus has no business on (private, no access, service roads) are closed to it, except
// the stretches the route itself drives.
package circuity

import (
	"container/heap"
	"errors"
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

// edge is a road between two junctions.
type edge struct {
	a, b int32
	road int32
	line *geo.Line
}

// An arc is an edge in one direction: 2*edge along its line, 2*edge+1 against it.

type Net struct {
	roads   []osm.Road
	pts     []geo.XY
	edges   []edge
	out     [][]int32 // arcs leaving each node, in directions the road allows
	blocked map[int32]bool
	no      map[[3]int64]bool    // from way, via node, to way
	only    map[[2]int64][]int64 // from way, via node -> the ways allowed
	ids     []int64              // OSM node ids
	grid    map[[2]int32][]int32 // cells -> edges
}

const cell = 100.0

func at(v float64) int32 { return int32(math.Floor(v / cell)) }

func New(d *osm.DriveNet) *Net {
	n := &Net{roads: d.Roads, blocked: map[int32]bool{}, no: map[[3]int64]bool{}, only: map[[2]int64][]int64{}, grid: map[[2]int32][]int32{}}
	uses := map[int64]int{}
	for i := range d.Roads {
		ids := d.Roads[i].Nodes
		for _, id := range ids {
			uses[id]++
		}
		uses[ids[0]]++ // a road's ends are always nodes of the graph
		uses[ids[len(ids)-1]]++
	}
	for _, id := range d.Blocked {
		uses[id] += 2 // so are barriers, wherever they stand
	}
	index := map[int64]int32{}
	node := func(id int64, p geo.XY) int32 {
		i, ok := index[id]
		if !ok {
			i = int32(len(n.pts))
			index[id] = i
			n.pts, n.ids, n.out = append(n.pts, p), append(n.ids, id), append(n.out, nil)
		}
		return i
	}
	for i := range d.Roads {
		r := &d.Roads[i]
		start := 0
		for j := 1; j < len(r.Nodes); j++ {
			if uses[r.Nodes[j]] < 2 {
				continue
			}
			e := edge{node(r.Nodes[start], r.Pts[start]), node(r.Nodes[j], r.Pts[j]), int32(i), geo.NewLine(r.Pts[start : j+1])}
			start = j
			id := int32(len(n.edges))
			n.edges = append(n.edges, e)
			if r.Dir >= 0 {
				n.out[e.a] = append(n.out[e.a], 2*id)
			}
			if r.Dir <= 0 {
				n.out[e.b] = append(n.out[e.b], 2*id+1)
			}
			last := [2]int32{math.MinInt32, 0}
			for m := 0.0; ; m += cell / 4 {
				p := e.line.At(m)
				if c := [2]int32{at(p.X), at(p.Y)}; c != last {
					last = c
					n.grid[c] = append(n.grid[c], id)
				}
				if m >= e.line.Length() {
					break
				}
			}
		}
	}
	for _, id := range d.Blocked {
		if i, ok := index[id]; ok {
			n.blocked[i] = true
		}
	}
	for _, t := range d.Turns {
		if t.Only {
			k := [2]int64{t.From, t.Via}
			n.only[k] = append(n.only[k], t.To)
		} else {
			n.no[[3]int64{t.From, t.Via, t.To}] = true
		}
	}
	return n
}

// near lists the edges within a cell or so of p, some more than once.
func (n *Net) near(p geo.XY, fn func(e int32)) {
	for x := at(p.X) - 1; x <= at(p.X)+1; x++ {
		for y := at(p.Y) - 1; y <= at(p.Y)+1; y++ {
			for _, e := range n.grid[[2]int32{x, y}] {
				fn(e)
			}
		}
	}
}

func (n *Net) road(e int32) *osm.Road { return &n.roads[n.edges[e].road] }

func (n *Net) shut(e int32) bool { r := n.road(e); return r.Highway || r.Barred }

const (
	matchDist = 20.0 // m between a route's shape and the centreline of a road it uses
	matchCos  = 0.7  // and how parallel they run
)

// heading is the unit direction of a line at measure m.
func heading(l *geo.Line, m float64) geo.XY {
	a, b := l.At(math.Max(0, m-3)), l.At(math.Min(l.Length(), m+3))
	d := geo.Dist(a, b)
	if d == 0 {
		return geo.XY{}
	}
	return geo.XY{X: (b.X - a.X) / d, Y: (b.Y - a.Y) / d}
}

// used finds the closed roads the shape itself drives along, which stay open to the
// direct path: those with at least half their length beside it, in a direction the road
// allows. It also finds the barriers the route passes.
func (n *Net) used(shape *geo.Line) (edges, nodes map[int32]bool) {
	type sample struct{ p, h geo.XY }
	grid := map[[2]int32][]sample{}
	cands := map[int32]bool{}
	edges, nodes = map[int32]bool{}, map[int32]bool{}
	for m := 0.0; m <= shape.Length(); m += 5 {
		s := sample{shape.At(m), heading(shape, m)}
		k := [2]int32{at(s.p.X), at(s.p.Y)}
		grid[k] = append(grid[k], s)
	}
	for m := 0.0; m <= shape.Length(); m += cell / 2 {
		n.near(shape.At(m), func(e int32) { cands[e] = true })
	}
	beside := func(p, h geo.XY, dir int8, dist float64) bool {
		for x := at(p.X - dist); x <= at(p.X+dist); x++ {
			for y := at(p.Y - dist); y <= at(p.Y+dist); y++ {
				for _, s := range grid[[2]int32{x, y}] {
					if geo.Dist(p, s.p) > dist {
						continue
					}
					c := h.X*s.h.X + h.Y*s.h.Y
					if h == (geo.XY{}) || dir >= 0 && c >= matchCos || dir <= 0 && c <= -matchCos {
						return true
					}
				}
			}
		}
		return false
	}
	for e := range cands {
		ed := &n.edges[e]
		for _, v := range []int32{ed.a, ed.b} {
			if n.blocked[v] && beside(n.pts[v], geo.XY{}, 0, 10) {
				nodes[v] = true
			}
		}
		if !n.shut(e) {
			continue
		}
		var hit, all int
		l := ed.line
		steps := max(1, int(l.Length()/10))
		for i := range steps {
			m := (float64(i) + .5) * l.Length() / float64(steps)
			all++
			if beside(l.At(m), heading(l, m), n.road(e).Dir, matchDist) {
				hit++
			}
		}
		if 2*hit >= all {
			edges[e] = true
		}
	}
	return edges, nodes
}

// Path is the most direct drive between a route's ends.
type Path struct {
	Len  float64
	Line *geo.Line
	Via  []Use // roads by name, in order of first use
	// Along is how much of it follows the route's own shape at the ends because the map
	// does not connect the terminal to the streets.
	Along float64
	// Same is set when no legal path on the map is shorter than the route, so the
	// route itself is the most direct one.
	Same bool
}

type Use struct {
	Name string
	Len  float64
}

var ErrNoPath = errors.New("no legal path between the route's ends on the map")

// maxAlong bounds how far from a terminal the search for a connected street goes.
const maxAlong = 1000.0

// Direct finds the most direct path between measures from and to of a route's shape.
func (n *Net) Direct(shape *geo.Line, from, to float64) (Path, error) {
	open, passed := n.used(shape)
	length := to - from
	// Terminals are often off the public streets, on bays the map joins up poorly. Step
	// along the route until the rest can be driven.
	for skip := 0.0; skip <= math.Min(maxAlong, length/4); skip += 25 {
		for _, ends := range [][2]float64{{skip, 0}, {0, skip}, {skip, skip}} {
			a, b := from+ends[0], to-ends[1]
			s, ok1 := n.snap(shape, a, open)
			e, ok2 := n.snap(shape, b, open)
			if !ok1 || !ok2 {
				continue
			}
			arcs, d, ok := n.search(s, e, open, passed, -1)
			if !ok {
				continue
			}
			p := n.trace(arcs, s, e)
			p.Along = ends[0] + ends[1]
			p.Len = d + p.Along
			if p.Along > 0 {
				pts := slices.Concat(shape.Slice(from, a).Pts, p.Line.Pts, shape.Slice(b, to).Pts)
				p.Line = geo.NewLine(pts)
			}
			if p.Len >= length {
				return Path{Len: length, Line: shape.Slice(from, to), Same: true}, nil
			}
			return p, nil
		}
	}
	return Path{}, ErrNoPath
}

type snap struct {
	edge int32
	m    float64
}

// snap puts a point of the shape on the road it is driving there: the nearest open one
// that runs the shape's way, else the nearest open one.
func (n *Net) snap(shape *geo.Line, m float64, open map[int32]bool) (snap, bool) {
	p, h := shape.At(m), heading(shape, m)
	best, cost := snap{}, math.Inf(1)
	n.near(p, func(e int32) {
		if n.shut(e) && !open[e] {
			return
		}
		l := n.edges[e].line
		pr := l.Project(p)
		if pr.Off > 40 {
			return
		}
		g := heading(l, pr.M)
		c, dir := g.X*h.X+g.Y*h.Y, n.road(e).Dir
		off := pr.Off
		if !(dir >= 0 && c >= matchCos || dir <= 0 && c <= -matchCos) {
			off += 40
		}
		if off < cost {
			best, cost = snap{e, pr.M}, off
		}
	})
	return best, !math.IsInf(cost, 1)
}

func (n *Net) head(arc int32) int32 {
	if e := &n.edges[arc/2]; arc%2 == 0 {
		return e.b
	} else {
		return e.a
	}
}

func (n *Net) mayTurn(from, to, via int32) bool {
	if from/2 == to/2 {
		return false // a U-turn
	}
	f, t, v := n.road(from/2).ID, n.road(to/2).ID, n.ids[via]
	if n.no[[3]int64{f, v, t}] {
		return false
	}
	only := n.only[[2]int64{f, v}]
	return len(only) == 0 || slices.Contains(only, t)
}

func (n *Net) goes(arc int32) bool {
	d := n.road(arc / 2).Dir
	return d == 0 || (d > 0) == (arc%2 == 0)
}

// search is A* over arcs, not nodes, since what may follow depends on the road arrived
// by. It returns the arcs from the start's to the end's, and the distance. first, if not
// -1, is the arc to set out along.
func (n *Net) search(s, t snap, open, passed map[int32]bool, first int32) ([]int32, float64, bool) {
	goal := n.edges[t.edge].line.At(t.m)
	size := func(a int32) float64 { return n.edges[a/2].line.Length() }
	// before is how much of an arc lies before a snapped point.
	before := func(a int32, x snap) float64 {
		if a%2 == 0 {
			return x.m
		}
		return size(a) - x.m
	}
	dist, prev := map[int32]float64{}, map[int32]int32{}
	pq := &queue{}
	best, last := math.Inf(1), int32(-1) // the arc before the goal's, -1 if none
	var lastArc int32
	push := func(a, from int32, d float64) {
		if old, ok := dist[a]; !ok || d < old {
			dist[a], prev[a] = d, from
			heap.Push(pq, item{a, d, d + geo.Dist(n.pts[n.head(a)], goal)})
		}
	}
	for _, a := range []int32{2 * s.edge, 2*s.edge + 1} {
		if !n.goes(a) || first >= 0 && a != first {
			continue
		}
		if s.edge == t.edge && before(a, t) >= before(a, s) {
			if d := before(a, t) - before(a, s); d < best {
				best, last, lastArc = d, -1, a
			}
		}
		push(a, -1, size(a)-before(a, s))
	}
	for pq.Len() > 0 {
		it := heap.Pop(pq).(item)
		if it.est >= best {
			break
		}
		if it.d > dist[it.arc] {
			continue
		}
		v := n.head(it.arc)
		if n.blocked[v] && !passed[v] {
			continue
		}
		for _, a := range n.out[v] {
			if n.shut(a/2) && !open[a/2] || !n.mayTurn(it.arc, a, v) {
				continue
			}
			if a/2 == t.edge {
				if d := it.d + before(a, t); d < best {
					best, last, lastArc = d, it.arc, a
				}
			}
			push(a, it.arc, it.d+size(a))
		}
	}
	if math.IsInf(best, 1) {
		return nil, 0, false
	}
	arcs := []int32{lastArc}
	for a := last; a >= 0; a = prev[a] {
		arcs = append(arcs, a)
	}
	slices.Reverse(arcs)
	return arcs, best, true
}

func (n *Net) trace(arcs []int32, s, t snap) Path {
	var pts []geo.XY
	var p Path
	for i, a := range arcs {
		l := n.edges[a/2].line
		lo, hi := 0.0, l.Length()
		fwd := a%2 == 0
		if i == 0 {
			if fwd {
				lo = s.m
			} else {
				hi = s.m
			}
		}
		if i == len(arcs)-1 {
			if fwd {
				hi = t.m
			} else {
				lo = t.m
			}
		}
		part := slices.Clone(l.Slice(lo, hi).Pts)
		if !fwd {
			slices.Reverse(part)
		}
		pts = append(pts, part...)
		if name := n.road(a / 2).Name; name != "" {
			j := slices.IndexFunc(p.Via, func(u Use) bool { return u.Name == name })
			if j < 0 {
				j = len(p.Via)
				p.Via = append(p.Via, Use{Name: name})
			}
			p.Via[j].Len += hi - lo
		}
	}
	p.Line = geo.NewLine(pts)
	return p
}

type item struct {
	arc    int32
	d, est float64
}

type queue []item

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].est < q[j].est }
func (q queue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *queue) Push(x any)        { *q = append(*q, x.(item)) }
func (q *queue) Pop() any {
	o := *q
	x := o[len(o)-1]
	*q = o[:len(o)-1]
	return x
}
