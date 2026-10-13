package geo

// Outline returns the boundary of the union of polygons (given as rings) as polylines:
// every edge used by exactly one ring, chained end to end.
//
// It relies on the polygons being topologically clean, so that a border two of them
// share runs through the same vertices — true of Census blocks, which TIGER builds from
// one shared edge set. That makes the union a matter of cancelling shared edges, with
// none of the general polygon clipping Go has no robust library for. Edges are first
// split at any other ring's vertex lying on them, because TIGER does leave T-junctions:
// a vertex on one block's side of a border that the neighbour's side skips.
func Outline(rings [][]XY) [][]XY {
	type edge struct{ a, b XY }
	count := map[edge]int{}
	split := splitter(rings)
	for _, r := range rings {
		for i := range r {
			pts := split(r[i], r[(i+1)%len(r)])
			for j := 0; j+1 < len(pts); j++ {
				a, b := pts[j], pts[j+1]
				if a == b {
					continue
				}
				if b.X < a.X || (b.X == a.X && b.Y < a.Y) {
					a, b = b, a
				}
				count[edge{a, b}]++
			}
		}
	}
	next := map[XY][]XY{}
	for e, n := range count {
		if n == 1 {
			next[e.a] = append(next[e.a], e.b)
			next[e.b] = append(next[e.b], e.a)
		}
	}
	take := func(a, b XY) {
		remove := func(from, to XY) {
			ns := next[from]
			for i, n := range ns {
				if n == to {
					next[from] = append(ns[:i], ns[i+1:]...)
					break
				}
			}
			if len(next[from]) == 0 {
				delete(next, from)
			}
		}
		remove(a, b)
		remove(b, a)
	}
	var out [][]XY
	for len(next) > 0 {
		var start XY
		for p := range next {
			start = p
			break
		}
		line := []XY{start}
		for cur := start; ; {
			ns := next[cur]
			if len(ns) == 0 {
				break
			}
			n := ns[0]
			take(cur, n)
			line = append(line, n)
			cur = n
		}
		out = append(out, line)
	}
	return out
}

// splitter returns a function that breaks segment a-b at every input vertex lying on it
// (within 1 cm), in order from a.
func splitter(rings [][]XY) func(a, b XY) []XY {
	const cell, tol = 25.0, 0.01
	key := func(p XY) [2]int64 { return [2]int64{int64(p.X / cell), int64(p.Y / cell)} }
	grid := map[[2]int64][]XY{}
	seen := map[XY]bool{}
	for _, r := range rings {
		for _, p := range r {
			if !seen[p] {
				seen[p] = true
				grid[key(p)] = append(grid[key(p)], p)
			}
		}
	}
	return func(a, b XY) []XY {
		dx, dy := b.X-a.X, b.Y-a.Y
		l2 := dx*dx + dy*dy
		if l2 == 0 {
			return []XY{a, b}
		}
		type hit struct {
			t float64
			p XY
		}
		var hits []hit
		ka, kb := key(a), key(b)
		for x := min(ka[0], kb[0]) - 1; x <= max(ka[0], kb[0])+1; x++ {
			for y := min(ka[1], kb[1]) - 1; y <= max(ka[1], kb[1])+1; y++ {
				for _, p := range grid[[2]int64{x, y}] {
					if p == a || p == b {
						continue
					}
					t := ((p.X-a.X)*dx + (p.Y-a.Y)*dy) / l2
					if t <= 0 || t >= 1 {
						continue
					}
					fx, fy := a.X+t*dx-p.X, a.Y+t*dy-p.Y
					if fx*fx+fy*fy < tol*tol {
						hits = append(hits, hit{t, p})
					}
				}
			}
		}
		for i := 1; i < len(hits); i++ {
			for j := i; j > 0 && hits[j].t < hits[j-1].t; j-- {
				hits[j], hits[j-1] = hits[j-1], hits[j]
			}
		}
		out := []XY{a}
		for _, h := range hits {
			out = append(out, h.p)
		}
		return append(out, b)
	}
}
