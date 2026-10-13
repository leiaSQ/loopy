package gtfs

import (
	"slices"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Pattern is one distinct stopping pattern: a route, a direction, a shape and the
// ordered stops on it. Trips sharing all four are interchangeable for geometry, so
// matching, speed binning and loop detection work per pattern, not per trip.
type Pattern struct {
	Key     string // stable across GTFS versions while the shape and stops are unchanged
	RouteID string
	Dir     int
	ShapeID string
	Shape   *geo.Line
	Stops   []PatternStop
	Trips   []string
}

type PatternStop struct {
	StopID string
	M      float64 // measure along the shape
	Off    float64 // distance from the stop to the shape; large means the placement is suspect
}

// Patterns groups the loaded trips. Needs stop_times.
func (f *Feed) Patterns() []*Pattern {
	if f.patterns != nil {
		return f.patterns
	}
	f.patternOf = map[string]*Pattern{}
	byKey := map[string]*Pattern{}
	var keys []string
	for _, t := range f.Trips {
		st := f.StopTimes[t.ID]
		shape := f.Shapes[t.ShapeID]
		if len(st) < 2 || shape == nil {
			continue
		}
		ids := make([]string, len(st))
		for i, s := range st {
			ids[i] = s.StopID
		}
		key := t.RouteID + "|" + t.ShapeID + "|" + strings.Join(ids, ",")
		p := byKey[key]
		if p == nil {
			p = &Pattern{Key: key, RouteID: t.RouteID, Dir: t.Dir, ShapeID: t.ShapeID, Shape: shape}
			p.Stops = f.placeStops(shape, ids)
			byKey[key] = p
			keys = append(keys, key)
		}
		p.Trips = append(p.Trips, t.ID)
		f.patternOf[t.ID] = p
	}
	slices.Sort(keys)
	out := make([]*Pattern, len(keys))
	for i, k := range keys {
		out[i] = byKey[k]
		slices.Sort(out[i].Trips)
	}
	f.patterns = out
	return out
}

// PatternOf returns the pattern a trip runs, or nil.
func (f *Feed) PatternOf(tripID string) *Pattern {
	f.Patterns()
	return f.patternOf[tripID]
}

// placeStops puts each stop on the shape in sequence, never behind the previous one.
func (f *Feed) placeStops(shape *geo.Line, ids []string) []PatternStop {
	out := make([]PatternStop, len(ids))
	m := 0.0
	for i, id := range ids {
		s := f.Stops[id]
		if s == nil {
			out[i] = PatternStop{StopID: id, M: m}
			continue
		}
		pr := shape.ProjectFirst(s.XY, m, 40)
		m = pr.M
		out[i] = PatternStop{StopID: id, M: pr.M, Off: pr.Off}
	}
	return out
}

// Headways counts, for a route and direction on date, the trips that start in each
// window [from, to) (seconds after midnight) and returns the mean headway in each, in
// minutes. A window with no trips gets +Inf. Trip start is its first departure.
func (f *Feed) Headways(route string, dir int, date time.Time, windows [][2]int) []float64 {
	counts := make([]int, len(windows))
	for _, t := range f.Trips {
		if t.RouteID != route || t.Dir != dir || !f.Active(t.ServiceID, date) {
			continue
		}
		st := f.StopTimes[t.ID]
		if len(st) == 0 || st[0].Dep < 0 {
			continue
		}
		for i, w := range windows {
			if st[0].Dep >= w[0] && st[0].Dep < w[1] {
				counts[i]++
			}
		}
	}
	out := make([]float64, len(windows))
	for i, w := range windows {
		out[i] = float64(w[1]-w[0]) / 60 / float64(counts[i])
	}
	return out
}
