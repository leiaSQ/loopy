package access

import (
	"math"
	"slices"
	"time"
)

// Detour is one direction of a route sent another way between two of its stops.
type Detour struct {
	Route         string
	Dir           int
	Leave, Rejoin int32
	Stops         []int32   // called at in between, in order
	At            []float64 // their distances along the detour from Leave, m
	Len           float64   // the whole detour, m
	// Speed is how fast it is driven, stops included, m/s.
	Speed func(day time.Weekday, leaving int32) float64
}

// DetourStats says what diverting did to one day.
type DetourStats struct {
	Trips    int
	AddedHrs float64 // bus hours it takes; negative if the detour is quicker
}

// Divert returns the day with trips that call at Leave and later at Rejoin running the
// detour. They keep their times up to Leave; everything from Rejoin on moves by the
// difference.
func Divert(d *Day, ds []Detour) (*Day, DetourStats) {
	var st DetourStats
	out := &Day{Date: d.Date, Trips: slices.Clone(d.Trips)}
	for i := range out.Trips {
		t := &out.Trips[i]
		for k := range ds {
			x := &ds[k]
			span := Cut{Route: x.Route, Dir: &x.Dir, Entry: x.Leave, Exit: x.Rejoin}
			a, b, ok := span.span(t)
			if !ok {
				continue
			}
			dep := t.Calls[a].Dep
			v := x.Speed(d.Date.Weekday(), dep)
			when := func(m float64) int32 { return dep + int32(math.Round(m/v)) }
			calls := slices.Clone(t.Calls[:a+1])
			for j, s := range x.Stops {
				calls = append(calls, Call{s, when(x.At[j]), when(x.At[j])})
			}
			by := when(x.Len) - t.Calls[b].Arr
			for _, c := range t.Calls[b:] {
				calls = append(calls, Call{c.Stop, c.Arr + by, c.Dep + by})
			}
			t.Calls = calls
			st.Trips++
			st.AddedHrs += float64(by) / 3600
			break
		}
	}
	return out, st
}
