package rail

import (
	"archive/zip"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/leiaSQ/loopy/internal/download"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Feeder prices reaching a station by bus: walk to a stop, wait, ride one bus to a
// stop at the station, walk in, and pay the bus-to-rail transfer. Jobs are reached the
// same way in reverse (the bus network is taken as symmetric).
type Feeder struct {
	MaxAccess float64 `json:"max_access_min"` // door to station, by bus; longer counts as not served
	StopReach float64 `json:"stop_reach_m"`   // a bus stop this close to an entrance serves the station
	Penalty   float64 `json:"penalty_min"`    // bus-to-rail transfer, on top of walking in
	// Slack: routes from a stop to a station whose ride is within Slack of the fastest
	// share the wait (a rider takes whichever comes first).
	Slack float64 `json:"common_slack_min"`
	// Feeds are the other operators' bus GTFS, beside WMATA's (loopy fetch gtfs).
	// `loopy rail fetch` downloads each from the first of its URLs that works.
	Feeds []FeedSource `json:"feeds,omitempty"`
}

type FeedSource struct {
	Name string   `json:"name"`
	URLs []string `json:"urls"`
}

// FeedPath is where a feeder operator's GTFS is kept.
func FeedPath(data, name string) string {
	return filepath.Join(data, "gtfs", "feeders", name+".zip")
}

// FetchFeeds downloads every feeder feed, one at a time at rate bytes/s, skipping
// those already present unless force.
func FetchFeeds(ctx context.Context, data string, feeds []FeedSource, rate int, force bool, logf func(string, ...any)) error {
	var failed []string
	for _, f := range feeds {
		dst := FeedPath(data, f.Name)
		if _, err := os.Stat(dst); err == nil && !force {
			logf("%s: have %s", f.Name, dst)
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		ok := false
		for _, u := range f.URLs {
			tmp := dst + ".dl"
			_ = os.Remove(tmp)
			if err := download.Get(ctx, u, tmp, rate, logf); err != nil {
				logf("%s: %s: %v", f.Name, u, err)
				continue
			}
			if zr, err := zip.OpenReader(tmp); err != nil {
				logf("%s: %s is not a zip: %v", f.Name, u, err)
				continue
			} else {
				zr.Close()
			}
			if err := os.Rename(tmp, dst); err != nil {
				return err
			}
			logf("%s: %s -> %s", f.Name, u, dst)
			ok = true
			break
		}
		if !ok {
			failed = append(failed, f.Name)
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
	}
	if len(failed) > 0 {
		return fmt.Errorf("no working URL for %v", failed)
	}
	return nil
}

// StopCost is one bus stop's cost to a station: the wait there, the ride, the walk in
// and the transfer penalty, s. Walking to the stop is added per person.
type StopCost struct {
	Pt   geo.XY
	Cost float64
}

// FeederStops finds, for every station, the bus stops one ride away within the access
// limit, from the peak-window trips of a bus GTFS. A stop's wait is half the combined
// headway of the patterns that get to the station within Slack of the fastest.
func FeederStops(feed *gtfs.Feed, reg *Registry, p Params) (map[int][]StopCost, error) {
	f := p.Feeder
	lo, err := gtfs.ParseTime(p.Peak[0] + ":00")
	if err != nil {
		return nil, err
	}
	hi, err := gtfs.ParseTime(p.Peak[1] + ":00")
	if err != nil {
		return nil, err
	}
	window := float64(hi - lo)
	day := feed.TypicalDay(feed.Start(), time.Tuesday)

	// Which stops serve which stations, and the walk in.
	type atSt struct {
		st   int
		walk float64 // s
	}
	at := map[string][]atSt{}
	for id, s := range feed.Stops {
		for _, st := range reg.St {
			best := math.Inf(1)
			for _, a := range st.Access {
				best = math.Min(best, geo.Dist(s.XY, a))
			}
			if best <= f.StopReach {
				at[id] = append(at[id], atSt{st.ID, best * p.Detour / p.WalkSpeed})
			}
		}
	}

	// Per pattern: peak trips, and each stop's median offset from the first stop.
	type opt struct {
		ride, rate float64 // s incl. walk in; departures per s
	}
	opts := map[[2]any][]opt{} // {stop_id, station ID}
	for _, pat := range feed.Patterns() {
		var offs [][]float64
		deps := make([]int, len(pat.Stops))
		for _, tid := range pat.Trips {
			t := feed.Trips[tid]
			if !feed.Active(t.ServiceID, day) {
				continue
			}
			st := feed.StopTimes[tid]
			if len(st) != len(pat.Stops) {
				continue
			}
			in := false
			for i, s := range st {
				if s.Dep >= lo && s.Dep < hi {
					deps[i]++
					in = true
				}
			}
			if in {
				o := make([]float64, len(st))
				for i, s := range st {
					o[i] = float64(s.Arr - st[0].Dep)
				}
				offs = append(offs, o)
			}
		}
		if len(offs) == 0 {
			continue
		}
		off := make([]float64, len(pat.Stops))
		col := make([]float64, len(offs))
		for i := range off {
			for k := range offs {
				col[k] = offs[k][i]
			}
			off[i] = median(col)
		}
		for j, ps := range pat.Stops {
			for _, a := range at[ps.StopID] {
				for i := range j {
					from := pat.Stops[i].StopID
					if deps[i] == 0 || slices.ContainsFunc(at[from], func(x atSt) bool { return x.st == a.st }) {
						continue // no peak bus, or already at the station
					}
					ride := off[j] - off[i] + a.walk
					if ride <= 0 || ride > f.MaxAccess*60 {
						continue
					}
					k := [2]any{from, a.st}
					opts[k] = append(opts[k], opt{ride, float64(deps[i]) / window})
				}
			}
		}
	}

	out := map[int][]StopCost{}
	for k, os := range opts {
		best := math.Inf(1)
		for _, o := range os {
			best = math.Min(best, o.ride)
		}
		var rate float64
		for _, o := range os {
			if o.ride <= best+f.Slack*60 {
				rate += o.rate
			}
		}
		cost := 1/rate/2 + best + f.Penalty*60
		if cost > f.MaxAccess*60 {
			continue
		}
		s := feed.Stops[k[0].(string)]
		out[k[1].(int)] = append(out[k[1].(int)], StopCost{s.XY, cost})
	}
	for _, cs := range out {
		slices.SortFunc(cs, func(a, b StopCost) int {
			if a.Pt.X != b.Pt.X {
				return cmpF(a.Pt.X, b.Pt.X)
			}
			return cmpF(a.Pt.Y, b.Pt.Y)
		})
	}
	return out, nil
}

func cmpF(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// AddFeeders gives every station a second catchment: people who reach it by bus
// within the access limit. The search runs from the station's feeder stops at once,
// each starting with its bus cost turned into equivalent walking metres, so the result
// at a person is the cheapest walk + bus + walk-in for them.
func (sh *Sheds) AddFeeders(g *walkshed.Graph, stops map[int][]StopCost, p Params) error {
	if p.Feeder == nil {
		return fmt.Errorf("no feeder parameters")
	}
	sh.bus = make([][]reach, len(sh.reach))
	budget := p.Feeder.MaxAccess * 60 * p.WalkSpeed // m equivalent
	for id, cs := range stops {
		var src []walkshed.Snap
		var at []StopCost
		for _, c := range cs {
			s, ok := g.Nearest(c.Pt, maxSnap)
			if !ok {
				continue
			}
			s.Off += c.Cost * p.WalkSpeed
			if s.Off < budget {
				src = append(src, s)
				at = append(at, c)
			}
		}
		if len(src) == 0 {
			continue
		}
		res := g.Search(src, budget)
		seen := map[int]bool{}
		for k, c := range at {
			r := budget - src[k].Off // walking left from this stop
			for _, i := range sh.near(c.Pt, r) {
				if seen[i] {
					continue
				}
				seen[i] = true
				s, ok := sh.snap(g, i)
				if !ok {
					continue
				}
				if d := res.DistAt(s) + s.Off; d <= budget {
					sh.bus[id] = append(sh.bus[id], reach{i, d})
				}
			}
		}
	}
	return nil
}
