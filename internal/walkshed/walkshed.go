// Package walkshed computes network walking distance from bus stops over the OSM
// pedestrian graph.
//
// The output is deliberately not a polygon. What a walkshed is used for here is (a)
// deciding whether a Census block is within walking distance, which needs a distance
// at a point, and (b) drawing it, which a set of reached street segments stroked wide
// does as well as a buffered polygon, without the polygon union Go has no robust
// library for.
package walkshed

import (
	"container/heap"
	"math"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

type Edge struct {
	A, B int // node indices
	Line *geo.Line
	Way  int64
	Cost float64 // routing cost: length times the way's weight
}

type adj struct {
	edge int
	to   int
}

type Graph struct {
	Nodes []geo.XY
	Edges []Edge
	adj   [][]adj
	grid  map[[2]int32][]segRef
}

type segRef struct{ edge, seg int32 }

const cell = 150.0 // spatial index cell, m

// Build makes the pedestrian graph: walkable ways split at every node shared with
// another walkable way, so that edges meet only at real junctions.
func Build(n *osm.Network) *Graph {
	return BuildWeighted(n, func(w *osm.Way) float64 {
		if w.Walk {
			return 1
		}
		return 0
	})
}

// BuildWeighted builds a graph over the ways weight gives a positive value, with that
// value multiplying edge length as the routing cost (Search and DistAt still measure
// plain length). The loop report uses it for a road graph that prefers arterials. Edges
// are undirected: one-way streets are not modelled, which can understate a bypass
// where the corridor is a one-way pair.
func BuildWeighted(n *osm.Network, weight func(*osm.Way) float64) *Graph {
	keep := func(w *osm.Way) bool { return weight(w) > 0 }
	uses := map[int64]int{}
	for i := range n.Ways {
		w := &n.Ways[i]
		if !keep(w) {
			continue
		}
		for j, id := range w.Nodes {
			uses[id]++
			if j == 0 || j == len(w.Nodes)-1 {
				uses[id]++ // way ends are always graph nodes
			}
		}
	}
	g := &Graph{grid: map[[2]int32][]segRef{}}
	index := map[int64]int{}
	node := func(id int64, p geo.XY) int {
		if i, ok := index[id]; ok {
			return i
		}
		index[id] = len(g.Nodes)
		g.Nodes = append(g.Nodes, p)
		g.adj = append(g.adj, nil)
		return len(g.Nodes) - 1
	}
	for i := range n.Ways {
		w := &n.Ways[i]
		if !keep(w) {
			continue
		}
		start := 0
		for j := 1; j < len(w.Nodes); j++ {
			if uses[w.Nodes[j]] < 2 && j != len(w.Nodes)-1 {
				continue
			}
			a, b := node(w.Nodes[start], w.Pts[start]), node(w.Nodes[j], w.Pts[j])
			g.addEdge(a, b, geo.NewLine(append([]geo.XY(nil), w.Pts[start:j+1]...)), w.ID, weight(w))
			start = j
		}
	}
	return g
}

func (g *Graph) addEdge(a, b int, l *geo.Line, way int64, weight float64) {
	e := len(g.Edges)
	g.Edges = append(g.Edges, Edge{A: a, B: b, Line: l, Way: way, Cost: l.Length() * weight})
	g.adj[a] = append(g.adj[a], adj{e, b})
	g.adj[b] = append(g.adj[b], adj{e, a})
	for s := 0; s+1 < len(l.Pts); s++ {
		bb := geo.EmptyBBox()
		bb.Extend(l.Pts[s])
		bb.Extend(l.Pts[s+1])
		for x := cellOf(bb.Min.X); x <= cellOf(bb.Max.X); x++ {
			for y := cellOf(bb.Min.Y); y <= cellOf(bb.Max.Y); y++ {
				k := [2]int32{x, y}
				g.grid[k] = append(g.grid[k], segRef{int32(e), int32(s)})
			}
		}
	}
}

func cellOf(v float64) int32 { return int32(math.Floor(v / cell)) }

// Snap is a point's attachment to the graph.
type Snap struct {
	Edge int
	M    float64 // measure along the edge
	Off  float64 // straight-line distance from the point to the edge
}

// Nearest snaps p to the closest edge within maxOff metres; ok=false if none.
func (g *Graph) Nearest(p geo.XY, maxOff float64) (Snap, bool) {
	best := Snap{Edge: -1, Off: math.Inf(1)}
	cx, cy := cellOf(p.X), cellOf(p.Y)
	seen := map[int32]bool{}
	for r := int32(0); float64(r-1)*cell <= math.Min(best.Off, maxOff); r++ {
		for x := cx - r; x <= cx+r; x++ {
			for y := cy - r; y <= cy+r; y++ {
				if r > 0 && x != cx-r && x != cx+r && y != cy-r && y != cy+r {
					continue // interior cells were searched at smaller r
				}
				for _, s := range g.grid[[2]int32{x, y}] {
					if seen[s.edge] {
						continue
					}
					seen[s.edge] = true
					pr := g.Edges[s.edge].Line.Project(p)
					if pr.Off < best.Off {
						best = Snap{Edge: int(s.edge), M: pr.M, Off: pr.Off}
					}
				}
			}
		}
	}
	return best, best.Edge >= 0 && best.Off <= maxOff
}

// Result is a completed search: network distance from the nearest source to every node
// within the cutoff, plus the sources themselves for the edges they sit on.
type Result struct {
	g       *Graph
	Cutoff  float64
	Dist    map[int]float64 // node -> distance
	sources []Snap
}

// Search runs Dijkstra from every source at once, to cutoff metres. The walk from the
// stop to the street it snapped to counts toward the distance.
func (g *Graph) Search(sources []Snap, cutoff float64) *Result {
	r := &Result{g: g, Cutoff: cutoff, Dist: map[int]float64{}, sources: sources}
	pq := &queue{}
	push := func(n int, d float64) {
		if old, ok := r.Dist[n]; (!ok || d < old) && d <= cutoff {
			r.Dist[n] = d
			heap.Push(pq, item{n, d})
		}
	}
	for _, s := range sources {
		e := g.Edges[s.Edge]
		push(e.A, s.Off+s.M)
		push(e.B, s.Off+e.Line.Length()-s.M)
	}
	for pq.Len() > 0 {
		it := heap.Pop(pq).(item)
		if it.d > r.Dist[it.n] {
			continue // stale entry
		}
		for _, a := range g.adj[it.n] {
			push(a.to, it.d+g.Edges[a.edge].Line.Length())
		}
	}
	return r
}

// Within is a Result made from distances found some other way, in the same metres.
func (g *Graph) Within(dist map[int]float64, cutoff float64) *Result {
	return &Result{g: g, Cutoff: cutoff, Dist: dist}
}

// DistAt is the network distance from the nearest source to a snapped point, +Inf when
// beyond the cutoff.
func (r *Result) DistAt(s Snap) float64 {
	e := r.g.Edges[s.Edge]
	d := math.Inf(1)
	if da, ok := r.Dist[e.A]; ok {
		d = math.Min(d, da+s.M)
	}
	if db, ok := r.Dist[e.B]; ok {
		d = math.Min(d, db+e.Line.Length()-s.M)
	}
	for _, src := range r.sources { // a source on the same edge reaches it directly
		if src.Edge == s.Edge {
			d = math.Min(d, src.Off+math.Abs(src.M-s.M))
		}
	}
	d += s.Off
	if d > r.Cutoff {
		return math.Inf(1)
	}
	return d
}

// Reached returns the walkable pieces within the cutoff, for drawing: from each end of
// an edge as far as the remaining budget goes, and outward from any source on it.
func (r *Result) Reached() []*geo.Line {
	return r.lines(r.intervals(), nil)
}

// ReachedOnly returns the pieces r reaches that other does not: the streets only r's
// sources serve. Both must come from the same Graph. other's own cutoff applies, so
// search it at the radius that counts as "served".
func (r *Result) ReachedOnly(other *Result) []*geo.Line {
	return r.lines(r.intervals(), other.intervals())
}

func (r *Result) lines(have, minus map[int][][2]float64) []*geo.Line {
	var out []*geo.Line
	for e, iv := range have {
		for _, m := range subtract(iv, minus[e]) {
			if m[1]-m[0] > 0.5 {
				out = append(out, r.g.Edges[e].Line.Slice(m[0], m[1]))
			}
		}
	}
	return out
}

// intervals is, per edge, the merged measure ranges within the cutoff.
func (r *Result) intervals() map[int][][2]float64 {
	out := map[int][][2]float64{}
	bySrc := map[int][]Snap{}
	for _, s := range r.sources {
		bySrc[s.Edge] = append(bySrc[s.Edge], s)
	}
	for i, e := range r.g.Edges {
		l := e.Line.Length()
		da, okA := r.Dist[e.A]
		db, okB := r.Dist[e.B]
		srcs := bySrc[i]
		if !okA && !okB && len(srcs) == 0 {
			continue
		}
		var iv [][2]float64
		if okA {
			iv = append(iv, [2]float64{0, math.Min(l, r.Cutoff-da)})
		}
		if okB {
			iv = append(iv, [2]float64{math.Max(0, l-(r.Cutoff-db)), l})
		}
		for _, s := range srcs {
			left := r.Cutoff - s.Off
			if left > 0 {
				iv = append(iv, [2]float64{math.Max(0, s.M-left), math.Min(l, s.M+left)})
			}
		}
		if m := merge(iv); len(m) > 0 {
			out[i] = m
		}
	}
	return out
}

// subtract removes the sorted, merged intervals b from a.
func subtract(a, b [][2]float64) [][2]float64 {
	if len(b) == 0 {
		return a
	}
	var out [][2]float64
	for _, x := range a {
		lo := x[0]
		for _, y := range b {
			if y[1] <= lo || y[0] >= x[1] {
				continue
			}
			if y[0] > lo {
				out = append(out, [2]float64{lo, y[0]})
			}
			lo = math.Max(lo, y[1])
		}
		if lo < x[1] {
			out = append(out, [2]float64{lo, x[1]})
		}
	}
	return out
}

func merge(iv [][2]float64) [][2]float64 {
	for i := 1; i < len(iv); i++ { // insertion sort: there are at most a handful
		for j := i; j > 0 && iv[j][0] < iv[j-1][0]; j-- {
			iv[j], iv[j-1] = iv[j-1], iv[j]
		}
	}
	var out [][2]float64
	for _, v := range iv {
		if n := len(out); n > 0 && v[0] <= out[n-1][1] {
			out[n-1][1] = math.Max(out[n-1][1], v[1])
		} else {
			out = append(out, v)
		}
	}
	return out
}

// Path is the cheapest route between two snapped points by edge Cost, returning its
// length in metres and its geometry. ok=false when they are not connected.
func (g *Graph) Path(from, to Snap) (length float64, line *geo.Line, ok bool) {
	ef, et := g.Edges[from.Edge], g.Edges[to.Edge]
	if from.Edge == to.Edge {
		a, b := from.M, to.M
		l := ef.Line.Slice(math.Min(a, b), math.Max(a, b))
		if a > b {
			l = reverse(l)
		}
		return math.Abs(a - b), l, true
	}
	dist := map[int]float64{}
	prev := map[int]int{} // node -> edge it was reached by
	pq := &queue{}
	push := func(n int, d float64, via int) {
		if old, ok := dist[n]; !ok || d < old {
			dist[n], prev[n] = d, via
			heap.Push(pq, item{n, d})
		}
	}
	wf := ef.Cost / math.Max(ef.Line.Length(), 1e-9)
	push(ef.A, from.M*wf, -1)
	push(ef.B, (ef.Line.Length()-from.M)*wf, -1)
	for pq.Len() > 0 {
		it := heap.Pop(pq).(item)
		if it.d > dist[it.n] {
			continue
		}
		if it.n == et.A || it.n == et.B {
			if _, ta := dist[et.A]; ta {
				if _, tb := dist[et.B]; tb {
					break // both ends of the target edge settled or reached
				}
			}
		}
		for _, a := range g.adj[it.n] {
			push(a.to, it.d+g.Edges[a.edge].Cost, a.edge)
		}
	}
	wt := et.Cost / math.Max(et.Line.Length(), 1e-9)
	da, okA := dist[et.A]
	db, okB := dist[et.B]
	da += to.M * wt
	db += (et.Line.Length() - to.M) * wt
	if !okA && !okB {
		return 0, nil, false
	}
	end, tail := et.A, et.Line.Slice(0, to.M)
	if !okA || (okB && db < da) {
		end, tail = et.B, reverse(et.Line.Slice(to.M, et.Line.Length()))
	}

	// Walk predecessors back to the source edge, then stitch the pieces in order.
	pieces := []*geo.Line{tail}
	n := end
	for prev[n] >= 0 {
		e := g.Edges[prev[n]]
		if e.B == n {
			pieces = append(pieces, e.Line)
			n = e.A
		} else {
			pieces = append(pieces, reverse(e.Line))
			n = e.B
		}
	}
	if n == ef.A {
		pieces = append(pieces, reverse(ef.Line.Slice(0, from.M)))
	} else {
		pieces = append(pieces, ef.Line.Slice(from.M, ef.Line.Length()))
	}
	var pts []geo.XY
	total := 0.0
	for _, p := range pieces {
		total += p.Length()
	}
	for i := len(pieces) - 1; i >= 0; i-- {
		for _, p := range pieces[i].Pts {
			if len(pts) == 0 || pts[len(pts)-1] != p {
				pts = append(pts, p)
			}
		}
	}
	return total, geo.NewLine(pts), true
}

func reverse(l *geo.Line) *geo.Line {
	pts := make([]geo.XY, len(l.Pts))
	for i, p := range l.Pts {
		pts[len(pts)-1-i] = p
	}
	return geo.NewLine(pts)
}

type item struct {
	n int
	d float64
}

type queue []item

func (q queue) Len() int           { return len(q) }
func (q queue) Less(i, j int) bool { return q[i].d < q[j].d }
func (q queue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *queue) Push(x any)        { *q = append(*q, x.(item)) }
func (q *queue) Pop() any          { o := *q; it := o[len(o)-1]; *q = o[:len(o)-1]; return it }
