package access

import (
	"slices"
)

// Group is a set of residents to average over.
type Group struct {
	Name  string
	In    []int // origin indices
	Pop   float64
	Local bool // people near the change, not a whole jurisdiction
}

// Groups are the region and each of its jurisdictions. Residents too far from any
// street of the network (its edge, mostly) are left out of every group.
func (r *Result) Groups() []Group {
	out := []Group{r.Group("Region", func(int) bool { return true })}
	for _, c := range Counties {
		out = append(out, r.Group(c.Name, func(i int) bool { return r.Origins[i].Block[:5] == c.FIPS }))
	}
	return out
}

func (r *Result) Group(name string, in func(i int) bool) Group {
	g := Group{Name: name}
	for i := range r.Origins {
		if !r.OffStreet[i] && in(i) {
			g.In = append(g.In, i)
			g.Pop += r.Origins[i].Pop
		}
	}
	return g
}

// Near is the residents within dist metres' walk of any of the stops.
func (r *Result) Near(name string, stops []int32, dist float64) Group {
	g := r.Group(name, func(i int) bool { return r.nearest(i, stops) <= dist })
	g.Local = true
	return g
}

// Only is the residents within dist of one of stops and not of any of others.
func (r *Result) Only(name string, stops, others []int32, dist float64) Group {
	g := r.Group(name, func(i int) bool { return r.nearest(i, stops) <= dist && r.nearest(i, others) > dist })
	g.Local = true
	return g
}

func (r *Result) nearest(i int, stops []int32) float64 {
	best := 1e18
	for _, s := range r.NearStops[i] {
		if slices.Contains(stops, s.Stop) {
			best = min(best, float64(s.D))
		}
	}
	return best
}

// Mean is the destinations of a kind the group's average resident reaches within
// budget b, averaged over the windows given (all weigh the same).
func (r *Result) Mean(s int, g Group, windows []int, kind, b int) float64 {
	if g.Pop == 0 {
		return 0
	}
	var sum float64
	for _, w := range windows {
		n := r.N[s][w]
		for _, i := range g.In {
			sum += r.Origins[i].Pop * float64(n[i][kind][b])
		}
	}
	return sum / g.Pop / float64(len(windows))
}

// Shift counts the group's residents whose reach changes by at least share (0.01 = 1%)
// against the base, averaged over the windows.
func (r *Result) Shift(s int, g Group, windows []int, kind, b int, share float64) (lose, gain float64) {
	for _, i := range g.In {
		var was, is float64
		for _, w := range windows {
			was += float64(r.N[0][w][i][kind][b])
			is += float64(r.N[s][w][i][kind][b])
		}
		switch d := is - was; {
		case d == 0:
		case d <= -share*was:
			lose += r.Origins[i].Pop
		case d >= share*was:
			gain += r.Origins[i].Pop
		}
	}
	return lose, gain
}

// WindowsWhere lists the indices of the windows keep accepts.
func (r *Result) WindowsWhere(keep func(Window) bool) []int {
	var out []int
	for i, w := range r.Windows {
		if keep(w) {
			out = append(out, i)
		}
	}
	return out
}
