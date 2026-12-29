package geo

import "math"

// Hull outlines the area a set of lines covers: every point within radius of a line,
// with interior holes filled and pieces smaller than minArea (m²) dropped, returned as
// smoothed closed rings.
//
// It works on a raster rather than with polygon buffers and unions, which Go has no
// robust library for: mark the cells within radius of a line, flood-fill from the
// border to find the holes, trace the boundary between marked and unmarked cells, and
// round off the staircase with Chaikin's corner cutting. The result is a drawing aid
// with cell-sized precision, not geometry to compute with.
//
// close > 0 applies a morphological closing of that radius after marking (grow by
// close, then shrink by close), which fills the notches between streets without moving
// the outline outward.
func Hull(lines [][]XY, cell, radius, close, minArea float64) [][]XY {
	return Cover(lines, cell, radius, close, minArea, math.Inf(1))
}

// Cover is Hull filling only the holes smaller than maxHole (m²). Outer rings run
// counterclockwise and holes clockwise, so the signed areas sum to the area covered.
func Cover(lines [][]XY, cell, radius, close, minArea, maxHole float64) [][]XY {
	bb := EmptyBBox()
	for _, l := range lines {
		for _, p := range l {
			bb.Extend(p)
		}
	}
	if bb.Empty() {
		return nil
	}
	bb = bb.Pad(radius + close + 2*cell)
	w := int(math.Ceil((bb.Max.X - bb.Min.X) / cell))
	h := int(math.Ceil((bb.Max.Y - bb.Min.Y) / cell))
	grid := make([]bool, w*h)
	at := func(i, j int) bool { return i >= 0 && j >= 0 && i < w && j < h && grid[j*w+i] }
	center := func(i, j int) XY {
		return XY{bb.Min.X + (float64(i)+0.5)*cell, bb.Min.Y + (float64(j)+0.5)*cell}
	}

	// Mark cells whose centre is within radius of a segment.
	for _, l := range lines {
		for k := 0; k+1 < len(l); k++ {
			a, b := l[k], l[k+1]
			i0 := int((math.Min(a.X, b.X) - radius - bb.Min.X) / cell)
			i1 := int((math.Max(a.X, b.X) + radius - bb.Min.X) / cell)
			j0 := int((math.Min(a.Y, b.Y) - radius - bb.Min.Y) / cell)
			j1 := int((math.Max(a.Y, b.Y) + radius - bb.Min.Y) / cell)
			for j := max(j0, 0); j <= min(j1, h-1); j++ {
				for i := max(i0, 0); i <= min(i1, w-1); i++ {
					if !grid[j*w+i] && segDist(center(i, j), a, b) <= radius {
						grid[j*w+i] = true
					}
				}
			}
		}
	}

	if close > 0 {
		grid = morph(morph(grid, w, h, close/cell, true), w, h, close/cell, false)
	}

	// Fill holes: whatever empty cell the border cannot reach is enclosed.
	outside := make([]bool, w*h)
	var stack []int
	for i := range w {
		stack = append(stack, i, (h-1)*w+i)
	}
	for j := range h {
		stack = append(stack, j*w, j*w+w-1)
	}
	for len(stack) > 0 {
		c := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if grid[c] || outside[c] {
			continue
		}
		outside[c] = true
		i, j := c%w, c/w
		if i > 0 {
			stack = append(stack, c-1)
		}
		if i < w-1 {
			stack = append(stack, c+1)
		}
		if j > 0 {
			stack = append(stack, c-w)
		}
		if j < h-1 {
			stack = append(stack, c+w)
		}
	}
	// Holes no larger than maxHole are filled.
	seen := make([]bool, w*h)
	for c := range grid {
		if grid[c] || outside[c] || seen[c] {
			continue
		}
		var hole []int
		stack = append(stack[:0], c)
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if grid[x] || seen[x] {
				continue
			}
			seen[x] = true
			hole = append(hole, x)
			stack = append(stack, x-1, x+1, x-w, x+w) // a hole never touches the border
		}
		if float64(len(hole))*cell*cell <= maxHole {
			for _, x := range hole {
				grid[x] = true
			}
		}
	}

	// Drop small pieces (4-connected components).
	clear(seen)
	for c := range grid {
		if !grid[c] || seen[c] {
			continue
		}
		comp := []int{}
		stack = append(stack[:0], c)
		for len(stack) > 0 {
			x := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			if !grid[x] || seen[x] {
				continue
			}
			seen[x] = true
			comp = append(comp, x)
			i, j := x%w, x/w
			for _, n := range [][2]int{{i - 1, j}, {i + 1, j}, {i, j - 1}, {i, j + 1}} {
				if at(n[0], n[1]) {
					stack = append(stack, n[1]*w+n[0])
				}
			}
		}
		if float64(len(comp))*cell*cell < minArea {
			for _, x := range comp {
				grid[x] = false
			}
		}
	}

	// Trace boundaries as directed cell edges with the area on their left, so every
	// vertex has as many edges in as out and each walk closes into a ring.
	type v struct{ i, j int }
	out := map[v][]v{}
	for j := range h {
		for i := range w {
			if !grid[j*w+i] {
				continue
			}
			if !at(i, j-1) {
				out[v{i, j}] = append(out[v{i, j}], v{i + 1, j})
			}
			if !at(i+1, j) {
				out[v{i + 1, j}] = append(out[v{i + 1, j}], v{i + 1, j + 1})
			}
			if !at(i, j+1) {
				out[v{i + 1, j + 1}] = append(out[v{i + 1, j + 1}], v{i, j + 1})
			}
			if !at(i-1, j) {
				out[v{i, j + 1}] = append(out[v{i, j + 1}], v{i, j})
			}
		}
	}
	var rings [][]XY
	for len(out) > 0 {
		var start v
		for k := range out {
			start = k
			break
		}
		ring := []v{start}
		cur := start
		for {
			ns := out[cur]
			if len(ns) == 0 {
				break
			}
			next := ns[0]
			out[cur] = ns[1:]
			if len(out[cur]) == 0 {
				delete(out, cur)
			}
			if next == start {
				break
			}
			ring = append(ring, next)
			cur = next
		}
		pts := make([]XY, len(ring))
		for k, p := range ring {
			pts[k] = XY{bb.Min.X + float64(p.i)*cell, bb.Min.Y + float64(p.j)*cell}
		}
		pts = chaikin(chaikin(chaikin(pts)))
		rings = append(rings, append(pts, pts[0]))
	}
	return rings
}

// Area is the area inside rings from Cover, m².
func Area(rings [][]XY) (a float64) {
	for _, r := range rings {
		for k := range r {
			p, q := r[k], r[(k+1)%len(r)]
			a += (p.X*q.Y - q.X*p.Y) / 2
		}
	}
	return a
}

// morph dilates (grow) or erodes the grid by a disc of radius r cells.
func morph(g []bool, w, h int, r float64, grow bool) []bool {
	ri := int(math.Ceil(r))
	var disc [][2]int
	for dj := -ri; dj <= ri; dj++ {
		for di := -ri; di <= ri; di++ {
			if float64(di*di+dj*dj) <= r*r {
				disc = append(disc, [2]int{di, dj})
			}
		}
	}
	out := make([]bool, len(g))
	for j := range h {
		for i := range w {
			// Grow: any disc cell set sets this one. Shrink: any disc cell clear (or
			// off the grid) clears it.
			v := !grow
			for _, d := range disc {
				x, y := i+d[0], j+d[1]
				in := x >= 0 && y >= 0 && x < w && y < h && g[y*w+x]
				if grow && in {
					v = true
					break
				}
				if !grow && !in {
					v = false
					break
				}
			}
			out[j*w+i] = v
		}
	}
	return out
}

func segDist(p, a, b XY) float64 {
	dx, dy := b.X-a.X, b.Y-a.Y
	l2 := dx*dx + dy*dy
	t := 0.0
	if l2 > 0 {
		t = math.Max(0, math.Min(1, ((p.X-a.X)*dx+(p.Y-a.Y)*dy)/l2))
	}
	return Dist(p, XY{a.X + t*dx, a.Y + t*dy})
}

// chaikin cuts every corner of a closed ring once.
func chaikin(r []XY) []XY {
	out := make([]XY, 0, 2*len(r))
	for k := range r {
		a, b := r[k], r[(k+1)%len(r)]
		out = append(out,
			XY{0.75*a.X + 0.25*b.X, 0.75*a.Y + 0.25*b.Y},
			XY{0.25*a.X + 0.75*b.X, 0.25*a.Y + 0.75*b.Y})
	}
	return out
}
