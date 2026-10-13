package geo

import "math"

// Line is a projected polyline with its cumulative length precomputed, so a position
// along it ("measure", metres from the start) and a point on it convert both ways in
// O(log n). GTFS shapes, walk-graph edges and loop bypasses are all Lines.
type Line struct {
	Pts []XY
	Cum []float64 // Cum[i] = length from Pts[0] to Pts[i]
}

func NewLine(pts []XY) *Line {
	cum := make([]float64, len(pts))
	for i := 1; i < len(pts); i++ {
		cum[i] = cum[i-1] + Dist(pts[i-1], pts[i])
	}
	return &Line{Pts: pts, Cum: cum}
}

func (l *Line) Length() float64 {
	if len(l.Cum) == 0 {
		return 0
	}
	return l.Cum[len(l.Cum)-1]
}

// At returns the point at measure m, clamped to the line.
func (l *Line) At(m float64) XY {
	if len(l.Pts) == 0 {
		return XY{}
	}
	if m <= 0 {
		return l.Pts[0]
	}
	if m >= l.Length() {
		return l.Pts[len(l.Pts)-1]
	}
	i := l.segAt(m)
	seg := l.Cum[i+1] - l.Cum[i]
	if seg == 0 {
		return l.Pts[i]
	}
	t := (m - l.Cum[i]) / seg
	a, b := l.Pts[i], l.Pts[i+1]
	return XY{a.X + t*(b.X-a.X), a.Y + t*(b.Y-a.Y)}
}

// segAt is the index i of the segment [i, i+1] containing measure m.
func (l *Line) segAt(m float64) int {
	lo, hi := 0, len(l.Cum)-1
	for hi-lo > 1 {
		mid := (lo + hi) / 2
		if l.Cum[mid] <= m {
			lo = mid
		} else {
			hi = mid
		}
	}
	return lo
}

// Projection is where a point lands on a line.
type Projection struct {
	M    float64 // measure along the line
	Off  float64 // perpendicular distance from the point to the line
	Seg  int
	Foot XY
}

// Project finds the nearest point on the whole line.
func (l *Line) Project(p XY) Projection {
	return l.ProjectWindow(p, 0, math.Inf(1))
}

// ProjectWindow finds the nearest point on the stretch of the line between measures
// lo and hi. This is what makes matching work on loop routes: a loop or an out-and-back
// shape passes the same street twice, so the globally nearest point is right only half
// the time. Restricting the search to just ahead of where the bus last was picks the
// pass it is actually on.
func (l *Line) ProjectWindow(p XY, lo, hi float64) Projection {
	best := Projection{Off: math.Inf(1), M: math.NaN()}
	if len(l.Pts) < 2 {
		if len(l.Pts) == 1 {
			best = Projection{M: 0, Off: Dist(p, l.Pts[0]), Foot: l.Pts[0]}
		}
		return best
	}
	lo = math.Max(lo, 0)
	hi = math.Min(hi, l.Length())
	if lo > hi {
		return best
	}
	start := l.segAt(lo)
	for i := start; i < len(l.Pts)-1 && l.Cum[i] <= hi; i++ {
		a, b := l.Pts[i], l.Pts[i+1]
		dx, dy := b.X-a.X, b.Y-a.Y
		seg2 := dx*dx + dy*dy
		t := 0.0
		if seg2 > 0 {
			t = ((p.X-a.X)*dx + (p.Y-a.Y)*dy) / seg2
		}
		// Clamp to the segment, then to the window, which can cut a segment in two.
		t = math.Max(0, math.Min(1, t))
		m := l.Cum[i] + t*math.Sqrt(seg2)
		if m < lo || m > hi {
			m = math.Max(lo, math.Min(hi, m))
			if seg2 > 0 {
				t = (m - l.Cum[i]) / math.Sqrt(seg2)
			}
		}
		foot := XY{a.X + t*dx, a.Y + t*dy}
		if d := Dist(p, foot); d < best.Off {
			best = Projection{M: m, Off: d, Seg: i, Foot: foot}
		}
	}
	return best
}

// Slice returns the part of the line between measures a < b as a new Line.
func (l *Line) Slice(a, b float64) *Line {
	a = math.Max(0, a)
	b = math.Min(l.Length(), b)
	if a >= b {
		return NewLine(nil)
	}
	pts := []XY{l.At(a)}
	for i := l.segAt(a) + 1; i < len(l.Pts) && l.Cum[i] < b; i++ {
		pts = append(pts, l.Pts[i])
	}
	pts = append(pts, l.At(b))
	return NewLine(pts)
}

// Offset shifts the line sideways by d metres (positive = right of travel), mitering
// at vertices. It is a drawing aid for showing two directions of one route side by
// side, not a robust buffer: very tight bends can self-intersect.
func (l *Line) Offset(d float64) []XY {
	n := len(l.Pts)
	if n < 2 || d == 0 {
		return append([]XY(nil), l.Pts...)
	}
	normal := func(a, b XY) (float64, float64) {
		dx, dy := b.X-a.X, b.Y-a.Y
		h := math.Hypot(dx, dy)
		if h == 0 {
			return 0, 0
		}
		return dy / h, -dx / h // right-hand normal
	}
	out := make([]XY, n)
	for i := range n {
		var nx, ny float64
		switch {
		case i == 0:
			nx, ny = normal(l.Pts[0], l.Pts[1])
		case i == n-1:
			nx, ny = normal(l.Pts[n-2], l.Pts[n-1])
		default:
			ax, ay := normal(l.Pts[i-1], l.Pts[i])
			bx, by := normal(l.Pts[i], l.Pts[i+1])
			mx, my := ax+bx, ay+by
			h := math.Hypot(mx, my)
			if h < 1e-9 { // a full reversal; fall back to the incoming normal
				nx, ny = ax, ay
				break
			}
			mx, my = mx/h, my/h
			// Miter length grows as 1/cos(half-angle); cap it so a hairpin does not spike.
			scale := 1 / math.Max(0.25, mx*ax+my*ay)
			nx, ny = mx*scale, my*scale
		}
		out[i] = XY{l.Pts[i].X + d*nx, l.Pts[i].Y + d*ny}
	}
	return out
}

// ProjectFirst finds the earliest point at or after measure lo that lies within tol of
// p, refined to the local minimum there. It falls back to the nearest point over the
// rest of the line when nothing is within tol. Placing a trip's stops in sequence with
// it keeps each stop on the right pass of a shape that revisits a street: the nearest
// point over the rest of the line could be the return pass, the first close one is not.
func (l *Line) ProjectFirst(p XY, lo, tol float64) Projection {
	if len(l.Pts) < 2 {
		return l.Project(p)
	}
	lo = math.Max(lo, 0)
	for i := l.segAt(lo); i < len(l.Pts)-1; i++ {
		segLo := math.Max(lo, l.Cum[i])
		pr := l.ProjectWindow(p, segLo, l.Cum[i+1])
		if pr.Off > tol {
			continue
		}
		// Walk forward while the distance keeps shrinking: the first segment within tol
		// may only be the approach to the closest point.
		for j := i + 1; j < len(l.Pts)-1; j++ {
			next := l.ProjectWindow(p, l.Cum[j], l.Cum[j+1])
			if next.Off >= pr.Off {
				break
			}
			pr = next
		}
		return pr
	}
	return l.ProjectWindow(p, lo, math.Inf(1))
}

// Resample returns points every step metres along the line, with their measures. The
// last point is the line's end even when it falls short of a full step.
func (l *Line) Resample(step float64) (pts []XY, ms []float64) {
	n := int(l.Length() / step)
	for i := 0; i <= n; i++ {
		m := float64(i) * step
		pts = append(pts, l.At(m))
		ms = append(ms, m)
	}
	if last := l.Length(); len(ms) == 0 || ms[len(ms)-1] < last {
		pts = append(pts, l.At(last))
		ms = append(ms, last)
	}
	return pts, ms
}
