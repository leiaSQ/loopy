// Package speed turns archived vehicle positions into speeds along route shapes.
//
// Pipeline: positions are grouped into runs (one vehicle on one trip on one service
// day), each run's pings are placed on its pattern's shape as distance-along-shape
// over time, and the time between consecutive pings is spread across fixed-length bins.
// A bin's speed for one run is the length it covered over the time it spent there,
// stopped time included, so a stop with long dwells shows up as slow — which is what
// riders on board experience and what a loop costs them.
package speed

import (
	"math"
	"slices"
	"sort"
	"time"

	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/rt"
)

// Match tuning.
const (
	maxOff     = 60.0  // a ping further than this from the shape is off-route (detour, GPS fault)
	backSlack  = 30.0  // allowed apparent backward movement: GPS jitter at a stop
	maxSpeed   = 30.0  // m/s; anything faster between pings is a bad fix
	maxGap     = 120.0 // s; a longer gap is a data hole, not a slow bus
	moveThresh = 20.0  // m of progress that counts as having left the first stop
	closeTol   = 25.0  // m; a pass this close to a fix is taken as where the bus is
)

// TM is one matched ping: unix time and measure along the pattern's shape.
type TM struct {
	T int64
	M float64
}

// Run is one vehicle's pass along one trip.
type Run struct {
	Pattern  *gtfs.Pattern
	TripID   string
	Vehicle  string
	Service  time.Time // service day, local midnight
	Pts      []TM
	Rejected int // pings dropped mid-run as off-route or implausible
	// Layover counts off-shape pings before the run reached its shape or after it left:
	// WMATA assigns a bus its next trip while it is still at a layover spot or
	// finishing the last one, often a few hundred metres from the first stop.
	Layover int
}

// TimeAt interpolates when the run passed measure m. ok=false if m is outside the
// matched span or the pings around it are more than maxGap apart.
func (r *Run) TimeAt(m float64) (float64, bool) {
	i := sort.Search(len(r.Pts), func(i int) bool { return r.Pts[i].M >= m })
	switch {
	case i == len(r.Pts):
		return 0, false
	case i == 0:
		if r.Pts[0].M == m {
			return float64(r.Pts[0].T), true
		}
		return 0, false
	}
	a, b := r.Pts[i-1], r.Pts[i]
	if float64(b.T-a.T) > maxGap || b.M == a.M {
		return 0, false
	}
	return float64(a.T) + (m-a.M)/(b.M-a.M)*float64(b.T-a.T), true
}

// MinuteOfService is minutes from service-day midnight to unix time t.
func (r *Run) MinuteOfService(t float64) int {
	return int((t - float64(r.Service.Unix())) / 60)
}

// Collect groups positions into runs and matches them. feedFor returns the static feed
// for a service day (the one in force that day), so a month spanning a schedule change
// matches each day against its own trip_ids.
func Collect(positions []rt.Position, feedFor func(day time.Time) *gtfs.Feed) []*Run {
	type key struct{ veh, trip, start string }
	groups := map[key][]rt.Position{}
	var order []key
	for _, p := range positions {
		k := key{p.VehicleID, p.TripID, p.StartDate}
		if _, ok := groups[k]; !ok {
			order = append(order, k)
		}
		groups[k] = append(groups[k], p)
	}

	var runs []*Run
	for _, k := range order {
		ps := groups[k]
		slices.SortFunc(ps, func(a, b rt.Position) int { return int(a.Timestamp - b.Timestamp) })
		svc := serviceDay(k.start, ps[0].Timestamp)
		f := feedFor(svc)
		if f == nil {
			continue
		}
		pat := f.PatternOf(k.trip)
		if pat == nil {
			continue // trip_id not in this GTFS: a schedule-change mismatch or an added trip
		}
		r := &Run{Pattern: pat, TripID: k.trip, Vehicle: k.veh, Service: svc}
		match(r, ps)
		if len(r.Pts) >= 2 {
			runs = append(runs, r)
		}
	}
	return runs
}

// serviceDay is the local date the trip belongs to: GTFS-RT start_date when present,
// otherwise the ping's local date, rolled back before 03:00 since a 1 am bus is still
// running the previous day's schedule.
func serviceDay(start string, ts int64) time.Time {
	if d, err := time.ParseInLocation("20060102", start, rt.Local); err == nil {
		return d
	}
	t := time.Unix(ts, 0).In(rt.Local)
	if t.Hour() < 3 {
		t = t.AddDate(0, 0, -1)
	}
	return time.Date(t.Year(), t.Month(), t.Day(), 0, 0, 0, 0, rt.Local)
}

// match places pings on the shape monotonically. The first ping takes the earliest
// close pass (trips start at the start); each later one searches just behind to well
// ahead of the last, so a shape that revisits a street is never matched to the wrong
// pass. Leading pings before the bus leaves its first stop and trailing pings after it
// reaches the end are terminal layover, not travel, and are trimmed.
func match(r *Run, ps []rt.Position) {
	shape := r.Pattern.Shape
	end := shape.Length()
	var pts []TM
	pending := 0 // rejections since the last accepted ping
	reject := func() {
		if len(pts) == 0 {
			r.Layover++
		} else {
			pending++
		}
	}
	for _, p := range ps {
		xy := geo.ToUTM(p.Lon, p.Lat)
		var pr geo.Projection
		if len(pts) == 0 {
			pr = shape.ProjectFirst(xy, 0, maxOff)
		} else {
			last := pts[len(pts)-1]
			dt := float64(p.Timestamp - last.T)
			if dt <= 0 {
				continue
			}
			lo, hi := last.M-backSlack, last.M+math.Max(300, dt*maxSpeed)
			// Earliest close pass, not nearest: after a long dwell the window reaches
			// far ahead, and on a loop it can reach the return leg of the same street,
			// which may be nearer to the fix than the stretch the bus is standing on.
			pr = shape.ProjectFirst(xy, lo, closeTol)
			if pr.M > hi || pr.Off > closeTol {
				pr = shape.ProjectWindow(xy, lo, hi)
			}
			if pr.Off <= maxOff && (pr.M-last.M)/dt > maxSpeed {
				reject()
				continue
			}
		}
		if pr.Off > maxOff || math.IsNaN(pr.M) {
			reject()
			continue
		}
		r.Rejected += pending
		pending = 0
		m := pr.M
		if n := len(pts); n > 0 && m < pts[n-1].M {
			m = pts[n-1].M // jitter within backSlack: the bus did not reverse
		}
		pts = append(pts, TM{p.Timestamp, m})
	}

	r.Layover += pending

	// Trim the layovers.
	lo := 0
	for lo+1 < len(pts) && pts[lo+1].M-pts[0].M < moveThresh {
		lo++
	}
	hi := len(pts)
	for hi-1 > lo && pts[hi-2].M >= end-moveThresh {
		hi--
	}
	r.Pts = pts[lo:hi]
}

// Stats summarize one bin in one period. Speeds in m/s.
type Stats struct {
	N             int
	P15, P50, P85 float64
}

// Profile is a pattern's binned speeds.
type Profile struct {
	Pattern *gtfs.Pattern
	BinLen  float64
	// Bins[i][period] for the bin [i*BinLen, (i+1)*BinLen).
	Bins    [][]Stats
	Periods []string
	Runs    int
}

// Bin aggregates runs into per-pattern profiles. Runs are grouped by Pattern.Key, so the
// same shape and stops from two GTFS versions pool into one profile.
func Bin(runs []*Run, binLen float64, periods []config.Period) []*Profile {
	type acc struct {
		prof    *Profile
		samples [][][]float64 // [bin][period] speeds
	}
	byKey := map[string]*acc{}
	var keys []string
	names := make([]string, len(periods))
	for i, p := range periods {
		names[i] = p.Name
	}

	for _, r := range runs {
		a := byKey[r.Pattern.Key]
		if a == nil {
			n := int(math.Ceil(r.Pattern.Shape.Length() / binLen))
			a = &acc{prof: &Profile{Pattern: r.Pattern, BinLen: binLen, Periods: names}, samples: make([][][]float64, n)}
			for i := range a.samples {
				a.samples[i] = make([][]float64, len(periods))
			}
			byKey[r.Pattern.Key] = a
			keys = append(keys, r.Pattern.Key)
		}
		a.prof.Runs++
		for b, sp := range traverse(r, binLen, len(a.samples)) {
			if sp.ok {
				wd := r.Service.Weekday()
				for pi := range periods {
					if periods[pi].Contains(wd, r.MinuteOfService(sp.enter)) {
						a.samples[b][pi] = append(a.samples[b][pi], sp.v)
					}
				}
			}
		}
	}

	out := make([]*Profile, 0, len(keys))
	for _, k := range keys {
		a := byKey[k]
		a.prof.Bins = make([][]Stats, len(a.samples))
		for b, per := range a.samples {
			a.prof.Bins[b] = make([]Stats, len(per))
			for pi, s := range per {
				a.prof.Bins[b][pi] = summarize(s)
			}
		}
		out = append(out, a.prof)
	}
	return out
}

type binSpeed struct {
	v     float64 // m/s
	enter float64 // unix time the run entered the bin
	ok    bool
}

// traverse computes one run's speed in every bin it fully crossed. Each inter-ping
// interval is assumed uniform in speed, so its time divides among bins in proportion to
// distance; an interval with no movement (a dwell) charges its whole time to the bin
// the bus is standing in.
func traverse(r *Run, binLen float64, nBins int) []binSpeed {
	timeIn := make([]float64, nBins)
	lenIn := make([]float64, nBins)
	enter := make([]float64, nBins)
	for i := range enter {
		enter[i] = math.NaN()
	}
	binOf := func(m float64) int { return min(nBins-1, max(0, int(m/binLen))) }

	for i := 1; i < len(r.Pts); i++ {
		a, b := r.Pts[i-1], r.Pts[i]
		dt := float64(b.T - a.T)
		if dt > maxGap {
			continue // a hole; the bins it spans will fail the coverage test below
		}
		dm := b.M - a.M
		if dm < 1 {
			k := binOf(a.M)
			timeIn[k] += dt
			if math.IsNaN(enter[k]) {
				enter[k] = float64(a.T)
			}
			continue
		}
		for k := binOf(a.M); k <= binOf(b.M); k++ {
			lo := math.Max(a.M, float64(k)*binLen)
			hi := math.Min(b.M, float64(k+1)*binLen)
			if hi <= lo {
				continue
			}
			timeIn[k] += dt * (hi - lo) / dm
			lenIn[k] += hi - lo
			if math.IsNaN(enter[k]) {
				enter[k] = float64(a.T) + dt*(lo-a.M)/dm
			}
		}
	}
	out := make([]binSpeed, nBins)
	for k := range out {
		// Only bins the run crossed nearly end to end; a partial bin's speed is
		// dominated by where in it the pings happened to fall.
		full := math.Min(binLen, r.Pattern.Shape.Length()-float64(k)*binLen)
		if lenIn[k] >= 0.9*full && timeIn[k] > 0 {
			out[k] = binSpeed{v: lenIn[k] / timeIn[k], enter: enter[k], ok: true}
		}
	}
	return out
}

func summarize(s []float64) Stats {
	if len(s) == 0 {
		return Stats{}
	}
	slices.Sort(s)
	q := func(p float64) float64 { return s[int(math.Round(p*float64(len(s)-1)))] }
	return Stats{N: len(s), P15: q(0.15), P50: q(0.5), P85: q(0.85)}
}

// Smooth returns the period's speeds averaged over a centred window of w bins as a
// space-mean speed: the window's length over the time spent crossing it, which for
// equal-length bins is the harmonic mean of their speeds. Unlike a median this keeps a
// stop's dwell in the number, spread over the window, rather than discarding it as an
// outlier; the time a rider loses at a stop is the thing being mapped. Bins with fewer
// than minN runs are skipped. NaN where nothing within reach has data.
func (p *Profile) Smooth(period, minN, w int) []float64 {
	out := make([]float64, len(p.Bins))
	for i := range p.Bins {
		var n int
		var inv float64
		for j := max(0, i-w/2); j <= min(len(p.Bins)-1, i+w/2); j++ {
			if s := p.Bins[j][period]; s.N >= minN && s.P50 > 0 {
				n++
				inv += 1 / s.P50
			}
		}
		if n == 0 {
			out[i] = math.NaN()
			continue
		}
		out[i] = float64(n) / inv
	}
	return out
}
