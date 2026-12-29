package access

import (
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// walker is the pedestrian graph packed for one search per place in the region, with
// stops and destinations hung on it: each hangs from both ends of the street it snaps
// to, so settling a junction reaches everything on the streets around it.
type walker struct {
	g     *walkshed.Graph
	first []int32 // node -> its arcs in to/len
	to    []int32
	len   []float32

	things  []thing // stops' entrances, then destinations
	byNode  [][]hang
	byEdge  map[int32][]int32 // edge -> things on it
	maxSnap float64
}

type thing struct {
	stop, dest int32 // one of them is -1
	edge       int32
	m, off     float32 // along the edge; from the point (plus any station extra) to it
}

type hang struct {
	thing int32
	d     float32
}

func newWalker(g *walkshed.Graph) *walker {
	w := &walker{g: g, byNode: make([][]hang, len(g.Nodes)), byEdge: map[int32][]int32{}, maxSnap: 300}
	deg := make([]int32, len(g.Nodes)+1)
	for _, e := range g.Edges {
		deg[e.A+1]++
		deg[e.B+1]++
	}
	for i := 1; i < len(deg); i++ {
		deg[i] += deg[i-1]
	}
	w.first = deg
	w.to = make([]int32, 2*len(g.Edges))
	w.len = make([]float32, 2*len(g.Edges))
	next := slices.Clone(deg)
	for _, e := range g.Edges {
		l := float32(e.Line.Length())
		w.to[next[e.A]], w.len[next[e.A]] = int32(e.B), l
		next[e.A]++
		w.to[next[e.B]], w.len[next[e.B]] = int32(e.A), l
		next[e.B]++
	}
	return w
}

// hang attaches a stop (dest -1) or destination (stop -1); extra metres are added to
// every walk to it. ok=false when no walkable street is near.
func (w *walker) hang(p geo.XY, stop, dest int32, extra float64) bool {
	s, ok := w.g.Nearest(p, w.maxSnap)
	if !ok {
		return false
	}
	i := int32(len(w.things))
	t := thing{stop, dest, int32(s.Edge), float32(s.M), float32(s.Off + extra)}
	w.things = append(w.things, t)
	e := &w.g.Edges[s.Edge]
	w.byNode[e.A] = append(w.byNode[e.A], hang{i, t.off + t.m})
	w.byNode[e.B] = append(w.byNode[e.B], hang{i, t.off + float32(e.Line.Length()) - t.m})
	w.byEdge[t.edge] = append(w.byEdge[t.edge], i)
	return true
}

type walkSource struct {
	snap  walkshed.Snap
	extra float64
}

// walkSearch is one worker's scratch space.
type walkSearch struct {
	w       *walker
	dist    []float32
	stamp   []int32
	tDist   []float32 // by thing
	tStamp  []int32
	reached []int32 // things
	now     int32
	pq      []pqItem
	visit   func(node int32, d float32) // if set, called once for each junction in reach
}

type pqItem struct {
	n int32
	d float32
}

func (w *walker) search() *walkSearch {
	return &walkSearch{w: w, dist: make([]float32, len(w.g.Nodes)), stamp: make([]int32, len(w.g.Nodes)),
		tDist: make([]float32, len(w.things)), tStamp: make([]int32, len(w.things))}
}

// from finds every thing within limit metres; read them from reached and tDist.
func (s *walkSearch) from(src []walkSource, limit float64) {
	w, lim := s.w, float32(limit)
	s.now++
	s.reached, s.pq = s.reached[:0], s.pq[:0]
	thing := func(i int32, d float32) {
		if d > lim {
			return
		}
		if s.tStamp[i] != s.now {
			s.tStamp[i], s.tDist[i] = s.now, d
			s.reached = append(s.reached, i)
		} else if d < s.tDist[i] {
			s.tDist[i] = d
		}
	}
	for _, x := range src {
		e := &w.g.Edges[x.snap.Edge]
		off, m := float32(x.snap.Off+x.extra), float32(x.snap.M)
		s.push(int32(e.A), off+m, lim)
		s.push(int32(e.B), off+float32(e.Line.Length())-m, lim)
		for _, i := range w.byEdge[int32(x.snap.Edge)] {
			t := &w.things[i]
			d := t.m - m
			if d < 0 {
				d = -d
			}
			thing(i, off+d+t.off)
		}
	}
	for len(s.pq) > 0 {
		it := s.pop()
		if it.d > s.dist[it.n] {
			continue
		}
		if s.visit != nil {
			s.visit(it.n, it.d)
		}
		for _, h := range w.byNode[it.n] {
			thing(h.thing, it.d+h.d)
		}
		for a := w.first[it.n]; a < w.first[it.n+1]; a++ {
			s.push(w.to[a], it.d+w.len[a], lim)
		}
	}
}

func (s *walkSearch) push(n int32, d, lim float32) {
	if d > lim || (s.stamp[n] == s.now && d >= s.dist[n]) {
		return
	}
	s.stamp[n], s.dist[n] = s.now, d
	s.pq = append(s.pq, pqItem{n, d})
	for i := len(s.pq) - 1; i > 0; {
		p := (i - 1) / 2
		if s.pq[p].d <= s.pq[i].d {
			break
		}
		s.pq[p], s.pq[i] = s.pq[i], s.pq[p]
		i = p
	}
}

func (s *walkSearch) pop() pqItem {
	top := s.pq[0]
	n := len(s.pq) - 1
	s.pq[0] = s.pq[n]
	s.pq = s.pq[:n]
	for i := 0; ; {
		c := 2*i + 1
		if c >= n {
			break
		}
		if c+1 < n && s.pq[c+1].d < s.pq[c].d {
			c++
		}
		if s.pq[i].d <= s.pq[c].d {
			break
		}
		s.pq[i], s.pq[c] = s.pq[c], s.pq[i]
		i = c
	}
	return top
}
