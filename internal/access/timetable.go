// Package access measures Access to Destinations: how many jobs, schools, hospitals,
// grocery stores and universities the average resident can reach on foot and by transit
// within 60 minutes, how many residents can reach a given place (Served), and how both
// change when a route's timetable does.
//
// It is the calculation Remix's Network Jane runs. For every populated place in the
// region and a spread of departure times it finds the earliest arrival everywhere
// (a connection scan over the day's timetable, walking over the OSM pedestrian graph
// to, between and from stops), counts the destinations inside the time budget, and
// averages over departures, then over residents. Two scenarios measured the same way
// can be subtracted place by place.
package access

import (
	"math"
	"slices"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Stop is somewhere to board: a bus stop, or a whole Metrorail station.
type Stop struct {
	Name   string
	Pts    []geo.XY // where people walk in: the stop itself, or the station's entrances
	Extra  float64  // s between the street and the vehicle's side, each way
	Change float64  // s needed between two vehicles here
}

type Call struct {
	Stop     int32
	Arr, Dep int32 // s after service-day midnight
}

type Trip struct {
	Route string // route_id for WMATA bus; other feeds' are prefixed
	Dir   int
	Calls []Call
}

// Day is every trip of one service day.
type Day struct {
	Date  time.Time
	Trips []Trip
}

// Network is the stops of all feeds and the timetable of each day analysed.
type Network struct {
	Stops []Stop
	Days  map[string]*Day // by YYYY-MM-DD
	index map[string]int32
}

func NewNetwork() *Network {
	return &Network{Days: map[string]*Day{}, index: map[string]int32{}}
}

// StopID is the index of a WMATA bus stop, or -1.
func (n *Network) StopID(id string) int32 {
	if i, ok := n.index["|"+id]; ok {
		return i
	}
	return -1
}

func (n *Network) stop(key string, mk func() Stop) int32 {
	if i, ok := n.index[key]; ok {
		return i
	}
	i := int32(len(n.Stops))
	n.index[key] = i
	n.Stops = append(n.Stops, mk())
	return i
}

// Add puts a feed's trips on each date into the network. prefix keeps feeds' ids apart
// and is "" for WMATA bus. stations, for the rail feed, folds platforms into stations.
// A feed that has nothing on a date (its calendar ended or has not begun) contributes
// its own typical day of that weekday instead; substituted lists those dates.
func (n *Network) Add(f *gtfs.Feed, prefix string, dates []time.Time, stations []gtfs.Station, p Params) (substituted []time.Time) {
	byStation := map[string]*gtfs.Station{}
	for i := range stations {
		byStation[stations[i].ID] = &stations[i]
	}
	ids := make([]string, 0, len(f.Trips))
	for id := range f.Trips {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	stopOf := func(id string) int32 {
		s := f.Stops[id]
		if s == nil {
			return -1
		}
		if st := byStation[s.Parent]; st != nil {
			return n.stop(prefix+"|"+st.ID, func() Stop {
				pts := st.Pts
				if len(pts) > 1 {
					pts = pts[1:] // entrances, not the station's centre
				}
				return Stop{Name: st.Name, Pts: pts, Extra: p.StationExtra, Change: p.StationChange}
			})
		}
		return n.stop(prefix+"|"+id, func() Stop {
			return Stop{Name: s.Name, Pts: []geo.XY{s.XY}, Change: p.StopChange}
		})
	}
	for _, date := range dates {
		key := date.Format(time.DateOnly)
		d := n.Days[key]
		if d == nil {
			d = &Day{Date: date}
			n.Days[key] = d
		}
		on := date
		active := func() bool {
			for _, id := range ids {
				if f.Active(f.Trips[id].ServiceID, on) {
					return true
				}
			}
			return false
		}
		if !active() {
			on = f.TypicalDay(f.Start(), date.Weekday())
			substituted = append(substituted, date)
		}
		for _, id := range ids {
			t := f.Trips[id]
			if !f.Active(t.ServiceID, on) {
				continue
			}
			tr := Trip{Route: prefix + t.RouteID, Dir: t.Dir}
			for _, st := range interpolate(f.StopTimes[id]) {
				if s := stopOf(st.StopID); s >= 0 {
					tr.Calls = append(tr.Calls, Call{s, int32(st.Arr), int32(st.Dep)})
				}
			}
			if len(tr.Calls) > 1 {
				d.Trips = append(d.Trips, tr)
			}
		}
	}
	return substituted
}

// interpolate fills untimed stops evenly between the timepoints either side. Untimed
// stops before the first or after the last timepoint are dropped.
func interpolate(st []gtfs.StopTime) []gtfs.StopTime {
	if !slices.ContainsFunc(st, func(s gtfs.StopTime) bool { return s.Arr < 0 }) {
		return st
	}
	var out []gtfs.StopTime
	last := -1
	for i, s := range st {
		if s.Arr < 0 {
			continue
		}
		if last >= 0 {
			for k := last + 1; k < i; k++ {
				u := st[k]
				u.Arr = st[last].Dep + (s.Arr-st[last].Dep)*(k-last)/(i-last)
				u.Dep = u.Arr
				out = append(out, u)
			}
		}
		out = append(out, s)
		last = i
	}
	return out
}

// conn is a vehicle's hop between two consecutive stops.
type conn struct {
	dep, arr int32
	from, to int32
	trip     int32
	seq      int32
}

// connections lists the hops departing in [lo, hi), in the order a scan needs: by
// departure, and along each trip where times tie.
func connections(trips []Trip, lo, hi int32) []conn {
	var out []conn
	for t := range trips {
		c := trips[t].Calls
		for i := 0; i+1 < len(c); i++ {
			if c[i].Dep >= lo && c[i].Dep < hi {
				out = append(out, conn{c[i].Dep, max(c[i+1].Arr, c[i].Dep), c[i].Stop, c[i+1].Stop, int32(t), int32(i)})
			}
		}
	}
	slices.SortFunc(out, func(a, b conn) int {
		if a.dep != b.dep {
			return int(a.dep - b.dep)
		}
		if a.trip != b.trip {
			return int(a.trip - b.trip)
		}
		return int(a.seq - b.seq)
	})
	return out
}

const never = math.MaxInt32
