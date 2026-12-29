package access

import (
	"math"
	"slices"
	"time"
)

// Cut is one direction of a loop to take out: trips of the route that call at Entry and
// later at Exit run straight between them.
type Cut struct {
	Name        string
	Route       string
	Dir         *int // nil = both
	Entry, Exit int32
	// Saved is the time a trip entering the loop then saves, s: the loop report's
	// observed loop time less its bypass estimate.
	Saved func(day time.Weekday, entry int32) float64
	// Floor is the least the bypass can be timetabled at, s, whatever Saved says.
	Floor float64
}

// CutStats says what a scenario did to one day's timetable.
type CutStats struct {
	Trips    int     // trips changed
	Floored  int     // of those, held at Cut.Floor
	SavedHrs float64 // bus hours no longer run
	RouteHrs float64 // the route's bus hours before
	Added    int     // trips the saved hours pay for (Reinvest)
}

// span finds the calls at entry and then exit; ok=false when the trip does not run it.
func (c *Cut) span(t *Trip) (a, b int, ok bool) {
	if t.Route != c.Route || (c.Dir != nil && *c.Dir != t.Dir) {
		return 0, 0, false
	}
	a = slices.IndexFunc(t.Calls, func(x Call) bool { return x.Stop == c.Entry })
	if a < 0 {
		return 0, 0, false
	}
	b = slices.IndexFunc(t.Calls[a+1:], func(x Call) bool { return x.Stop == c.Exit })
	if b < 0 {
		return 0, 0, false
	}
	return a, a + 1 + b, true
}

// Apply returns the day with the loops cut: their stops dropped and everything after
// them earlier by the time saved. Trips up to a loop's entry keep their times. The
// original day is not changed.
func Apply(d *Day, cuts []Cut) (*Day, CutStats) {
	var st CutStats
	out := &Day{Date: d.Date, Trips: slices.Clone(d.Trips)}
	routes := map[string]bool{}
	for _, c := range cuts {
		routes[c.Route] = true
	}
	for i := range out.Trips {
		t := &out.Trips[i]
		if !routes[t.Route] {
			continue
		}
		st.RouteHrs += hours(t)
		changed := false
		for k := range cuts {
			c := &cuts[k]
			a, b, ok := c.span(t)
			if !ok {
				continue
			}
			old := float64(t.Calls[b].Arr - t.Calls[a].Dep)
			ride := old - c.Saved(d.Date.Weekday(), t.Calls[a].Dep)
			if ride < c.Floor {
				ride = c.Floor
				st.Floored++
			}
			shift := int32(math.Round(math.Max(0, old-ride)))
			calls := append(slices.Clone(t.Calls[:a+1]), t.Calls[b:]...)
			for j := a + 1; j < len(calls); j++ {
				calls[j].Arr -= shift
				calls[j].Dep -= shift
			}
			t.Calls = calls
			st.SavedHrs += float64(shift) / 3600
			changed = true
		}
		if changed {
			st.Trips++
		}
	}
	return out, st
}

func hours(t *Trip) float64 {
	return float64(t.Calls[len(t.Calls)-1].Arr-t.Calls[0].Dep) / 3600
}

// Reinvest runs each cut route more often, so that it uses the bus hours it used in
// before. Every headway shrinks by the same share, all day: trip k of the new timetable
// starts where the old one's k/f-th would have (f = hours before / hours after) and
// copies its nearest old trip. extra adds bus hours to a route's budget, or takes them
// away when negative; it may be nil.
func Reinvest(before, after *Day, routes []string, extra map[string]float64) (*Day, int) {
	out := &Day{Date: after.Date}
	added := 0
	hrs := func(d *Day, r string) (h float64) {
		for i := range d.Trips {
			if d.Trips[i].Route == r {
				h += hours(&d.Trips[i])
			}
		}
		return h
	}
	for _, t := range after.Trips {
		if !slices.Contains(routes, t.Route) {
			out.Trips = append(out.Trips, t)
		}
	}
	for _, r := range routes {
		h := hrs(after, r)
		if h == 0 {
			continue
		}
		f := (hrs(before, r) + extra[r]) / h
		byDir := map[int][]Trip{}
		for _, t := range after.Trips {
			if t.Route == r {
				byDir[t.Dir] = append(byDir[t.Dir], t)
			}
		}
		for _, dir := range []int{0, 1} {
			ts := byDir[dir]
			n := len(ts)
			slices.SortStableFunc(ts, func(a, b Trip) int { return int(a.Calls[0].Dep - b.Calls[0].Dep) })
			for k := 0; ; k++ {
				u := (float64(k)+0.5)/f - 0.5
				if u > float64(n)-0.5 {
					break
				}
				u = min(max(u, 0), float64(n-1))
				lo := int(u)
				hi := min(lo+1, n-1)
				start := float64(ts[lo].Calls[0].Dep) + (u-float64(lo))*float64(ts[hi].Calls[0].Dep-ts[lo].Calls[0].Dep)
				src := ts[int(math.Round(u))]
				shift := int32(math.Round(start)) - src.Calls[0].Dep
				t := Trip{Route: r, Dir: dir, Calls: slices.Clone(src.Calls)}
				for j := range t.Calls {
					t.Calls[j].Arr += shift
					t.Calls[j].Dep += shift
				}
				out.Trips = append(out.Trips, t)
				added++
			}
			added -= n
		}
	}
	return out, added
}

// Shift returns the day with a route's trips all run by seconds later (earlier when
// negative): the same service meeting everything else at different moments. What that
// changes is luck with connections, the size below which a scenario's change means
// nothing.
func Shift(d *Day, route string, by int32) *Day {
	out := &Day{Date: d.Date, Trips: slices.Clone(d.Trips)}
	for i := range out.Trips {
		t := &out.Trips[i]
		if t.Route != route {
			continue
		}
		t.Calls = slices.Clone(t.Calls)
		for j := range t.Calls {
			t.Calls[j].Arr += by
			t.Calls[j].Dep += by
		}
	}
	return out
}
