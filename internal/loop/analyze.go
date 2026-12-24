package loop

import (
	"fmt"
	"math"
	"slices"
	"time"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/ridership"
	"github.com/leiaSQ/loopy/internal/speed"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Inputs for one loop's report. Runs, Roads, Blocks and Ridership may be nil; the report
// then leaves out what needs them.
type Inputs struct {
	Feed *gtfs.Feed
	Loop *config.Loop
	// Siblings are the route's other configured loops; see addTwins.
	Siblings []*config.Loop
	Runs     []*speed.Run
	Periods  []config.Period
	Walk     *walkshed.Graph
	Net      *osm.Network // for routing the bypass
	Blocks   []census.Block
	Stations []gtfs.Station // Metrorail; nil skips the rail check
	WalkDist float64        // walkshed radius, m
	Compare  string         // "route" | "system": which other stops count as alternatives
	Approach float64        // corridor length either side of the loop used for corridor speed, m
	Day      time.Time

	Ridership *ridership.Data // must cover the loop's route
}

// Report is everything `loopy loop` prints and `loopy map -loop` draws.
type Report struct {
	Loop    *config.Loop
	Pattern *gtfs.Pattern
	A, B    float64 // entry and exit stop measures on Pattern
	Path    *geo.Line
	Bypass  *geo.Line
	// BypassLen is the routed road distance entry -> exit avoiding the loop; BypassHow
	// says how it was obtained.
	BypassLen float64
	BypassHow string

	// LoopStops are the stops only the loop serves, in both directions: this loop's
	// own plus those of any sibling that runs the same streets the other way.
	LoopStops, RestStops []string
	Twins                []string // names of those same-path sibling loops
	TripsPerDay          int      // weekday trips that run the loop, this direction
	// TwinTimes are the twins' own loop times against their own bypasses, so the cost
	// of cutting the loop can be totalled over both directions.
	TwinTimes    []TwinCost
	TwinPatterns []*gtfs.Pattern // the patterns the twins run on, for drawing

	Periods []PeriodTimes

	// Walkshed coverage of blocks, counts of residents and jobs.
	LoopShed, RestShed *walkshed.Result
	near               geo.BBox
	walk               *walkshed.Graph
	walkDist           float64

	Served       Coverage        // within WalkDist of a loop stop
	Unique       Coverage        // ... and not within WalkDist of any alternative stop
	Stranded     Coverage        // ... and not within 2*WalkDist of one either
	UniqueBlocks map[string]bool // GEOIDs of the blocks counted in Unique

	// Rail lists Metrorail stations the loop matters for: an entrance within RailReach
	// of a loop stop, and either none of the route's other stops within RailReach (Only)
	// or the loop stop at least 100 m closer (a shorter transfer walk, e.g. into the
	// station's bus bays). A loop like that exists for the transfer, which no
	// residents-and-jobs count sees.
	Rail []RailAccess

	Riders *Riders // nil without ridership data
}

// RailReach is how close a stop must be to a station entrance to count as serving it:
// about what separates a station's bus bays from its far entrance.
const RailReach = 250.0

type RailAccess struct {
	Station   *gtfs.Station
	LoopDist  float64 // nearest loop stop to an entrance, m
	OtherDist float64 // nearest other stop of the route, m
	Only      bool    // the route reaches the station only via the loop
}

type TwinCost struct {
	Name        string
	TripsPerDay int
	Periods     []PeriodTimes
}

// DailyBusMinutes is the added time per weekday over this loop and its twins, using
// each direction's median added time in period pi. ok=false if any direction has no
// observations in that period.
func (r *Report) DailyBusMinutes(pi int) (float64, bool) {
	p := r.Periods[pi]
	if p.N == 0 {
		return 0, false
	}
	total := p.AddedP50 / 60 * float64(r.TripsPerDay)
	for _, t := range r.TwinTimes {
		if t.Periods[pi].N == 0 {
			return 0, false
		}
		total += t.Periods[pi].AddedP50 / 60 * float64(t.TripsPerDay)
	}
	return total, true
}

type Coverage struct{ Pop, Jobs, Stud, Blocks int }

func (c Coverage) Total() int { return c.Pop + c.Jobs }

// PeriodTimes is the time cost of the loop in one period, from the runs observed in it.
type PeriodTimes struct {
	Name               string
	N                  int
	LoopP15, LoopP50   float64 // s, entry stop to exit stop
	LoopP85            float64
	CorridorP50        float64 // m/s, the same buses on the corridor either side
	BypassP50          float64 // s, BypassLen at each run's own corridor speed
	AddedP50, AddedP85 float64 // s, loop time minus bypass time, per run
}

// Analyze builds a loop's report.
func Analyze(in Inputs) (*Report, error) {
	l := in.Loop
	pat, ai, bi := findPattern(in.Feed, l)
	if pat == nil {
		return nil, fmt.Errorf("loop %s: no pattern of route %s runs stop %s then stop %s", l.Name, l.Route, l.EntryStop, l.ExitStop)
	}
	r := &Report{Loop: l, Pattern: pat, A: pat.Stops[ai].M, B: pat.Stops[bi].M}
	r.Path = pat.Shape.Slice(r.A, r.B)
	for _, s := range pat.Stops[ai+1 : bi] {
		r.LoopStops = append(r.LoopStops, s.StopID)
	}
	r.addTwins(in)
	r.TripsPerDay = tripsPerDay(in.Feed, l, in.Day)

	r.bypass(in, pat)
	r.railAccess(in)
	r.times(in)
	if in.Ridership != nil {
		r.riders(in.Ridership)
	}
	for _, name := range r.Twins {
		for _, sib := range in.Siblings {
			if sib.Name != name {
				continue
			}
			tp, a, b := findPattern(in.Feed, sib)
			r.TwinPatterns = append(r.TwinPatterns, tp)
			// The twin's entry and exit stops are its own, so is its bypass.
			t := &Report{Loop: sib, Pattern: tp, A: tp.Stops[a].M, B: tp.Stops[b].M}
			tin := in
			tin.Loop = sib
			t.bypass(tin, tp)
			t.times(tin)
			r.TwinTimes = append(r.TwinTimes, TwinCost{Name: name, TripsPerDay: tripsPerDay(in.Feed, sib, in.Day), Periods: t.Periods})
		}
	}
	if in.Walk != nil && in.Blocks != nil {
		r.coverage(in)
	}
	return r, nil
}

// findPattern returns the busiest pattern of the loop's route and direction that serves
// the entry stop and then the exit stop.
func findPattern(f *gtfs.Feed, l *config.Loop) (best *gtfs.Pattern, ai, bi int) {
	for _, p := range f.Patterns() {
		if p.RouteID != l.Route || (l.Direction != nil && p.Dir != *l.Direction) {
			continue
		}
		a := slices.IndexFunc(p.Stops, func(s gtfs.PatternStop) bool { return s.StopID == l.EntryStop })
		if a < 0 {
			continue
		}
		b := slices.IndexFunc(p.Stops[a+1:], func(s gtfs.PatternStop) bool { return s.StopID == l.ExitStop })
		if b < 0 {
			continue
		}
		if best == nil || len(p.Trips) > len(best.Trips) {
			best, ai, bi = p, a, a+1+b
		}
	}
	return best, ai, bi
}

func tripsPerDay(f *gtfs.Feed, l *config.Loop, day time.Time) int {
	n := 0
	for _, p := range f.Patterns() {
		if p.RouteID != l.Route || (l.Direction != nil && p.Dir != *l.Direction) {
			continue
		}
		if !slices.ContainsFunc(p.Stops, func(s gtfs.PatternStop) bool { return s.StopID == l.EntryStop }) ||
			!slices.ContainsFunc(p.Stops, func(s gtfs.PatternStop) bool { return s.StopID == l.ExitStop }) {
			continue
		}
		for _, t := range p.Trips {
			if f.Active(f.Trips[t].ServiceID, day) {
				n++
			}
		}
	}
	return n
}

// bypass routes entry -> waypoints -> exit: the path the bus would drive if it skipped
// the loop. It is the cheapest drivable path with residential streets costed at 1.3x
// and service roads at 3x their length, which keeps it on the arterials a bus would use
// without forbidding the side street an entry stop may sit on. Excluding the loop's own
// streets instead fails on lollipop loops, whose stem is the corridor itself.
func (r *Report) bypass(in Inputs, pat *gtfs.Pattern) {
	from, to := pat.Shape.At(r.A), pat.Shape.At(r.B)
	r.BypassLen, r.BypassHow = geo.Dist(from, to), "straight line (no OSM streets loaded)"
	r.Bypass = geo.NewLine([]geo.XY{from, to})
	if in.Net == nil {
		return
	}
	roads := walkshed.BuildWeighted(in.Net, func(w *osm.Way) float64 {
		switch {
		case !w.Drive:
			return 0
		case w.Class == "service":
			return 3
		case w.Class == "residential" || w.Class == "living_street" || w.Class == "unclassified":
			return 1.3
		}
		return 1
	})

	pts := []geo.XY{from}
	for _, w := range in.Loop.Bypass {
		pts = append(pts, geo.ToUTM(w[0], w[1]))
	}
	pts = append(pts, to)
	var all []geo.XY
	total := 0.0
	for i := 0; i+1 < len(pts); i++ {
		s, ok1 := roads.Nearest(pts[i], 150)
		e, ok2 := roads.Nearest(pts[i+1], 150)
		if !ok1 || !ok2 {
			r.BypassHow = "straight line (no drivable street near the entry or exit stop)"
			return
		}
		l, line, ok := roads.Path(s, e)
		if !ok {
			r.BypassHow = "straight line (entry and exit not connected in the street network)"
			return
		}
		total += l + s.Off + e.Off
		all = append(all, line.Pts...)
	}
	// A bypass no shorter than the loop means the loop is the only way through;
	// report the straight line instead.
	if total >= r.B-r.A {
		r.BypassHow = fmt.Sprintf("straight line (routed bypass %.0f m was no shorter than the loop)", total)
		return
	}
	r.BypassLen, r.Bypass = total, geo.NewLine(all)
	r.BypassHow = "routed over streets, preferring arterials"
	if len(in.Loop.Bypass) > 0 {
		r.BypassHow += fmt.Sprintf(", via %d waypoints", len(in.Loop.Bypass))
	}
}

// times measures, for every run of the pattern, the loop time and the run's own speed on
// the corridor just before and after it, and prices the bypass at that speed. Using
// each run's own corridor speed, rather than a period average, keeps a bus stuck in
// traffic on both the loop and the corridor from inflating the loop's apparent cost.
func (r *Report) times(in Inputs) {
	type obs struct{ loop, corr, bypass, added float64 }
	per := make([][]obs, len(in.Periods))
	for _, run := range in.Runs {
		if run.Pattern.Key != r.Pattern.Key {
			continue
		}
		ta, ok1 := run.TimeAt(r.A)
		tb, ok2 := run.TimeAt(r.B)
		if !ok1 || !ok2 || tb <= ta {
			continue
		}
		var cd, ct float64
		if t0, ok := run.TimeAt(math.Max(0, r.A-in.Approach)); ok && ta > t0 {
			cd += r.A - math.Max(0, r.A-in.Approach)
			ct += ta - t0
		}
		if t1, ok := run.TimeAt(math.Min(r.Pattern.Shape.Length(), r.B+in.Approach)); ok && t1 > tb {
			cd += math.Min(r.Pattern.Shape.Length(), r.B+in.Approach) - r.B
			ct += t1 - tb
		}
		if cd < 200 || ct <= 0 {
			continue // no usable corridor on either side
		}
		v := cd / ct
		o := obs{loop: tb - ta, corr: v, bypass: r.BypassLen / v}
		o.added = o.loop - o.bypass
		for i, p := range in.Periods {
			if p.Contains(run.Service.Weekday(), run.MinuteOfService(ta)) {
				per[i] = append(per[i], o)
			}
		}
	}
	for i, p := range in.Periods {
		os := per[i]
		pt := PeriodTimes{Name: p.Name, N: len(os)}
		if len(os) > 0 {
			q := func(f func(obs) float64, p float64) float64 {
				v := make([]float64, len(os))
				for i, o := range os {
					v[i] = f(o)
				}
				slices.Sort(v)
				return v[int(math.Round(p*float64(len(v)-1)))]
			}
			loop := func(o obs) float64 { return o.loop }
			added := func(o obs) float64 { return o.added }
			pt.LoopP15, pt.LoopP50, pt.LoopP85 = q(loop, .15), q(loop, .5), q(loop, .85)
			pt.CorridorP50 = q(func(o obs) float64 { return o.corr }, .5)
			pt.BypassP50 = q(func(o obs) float64 { return o.bypass }, .5)
			pt.AddedP50, pt.AddedP85 = q(added, .5), q(added, .85)
		}
		r.Periods = append(r.Periods, pt)
	}
}

// addTwins finds siblings that run the same streets as this loop, the opposite curb of
// it, and adds their stops to LoopStops. Two loops are twins when at least half of each
// one's loop stops lie within 120 m of the other's path. Checking both ways keeps the
// relation symmetric, and keeps a short loop from taking in the stops of a longer one of
// the same route that runs its streets and then carries on elsewhere (M52-d0-1 and
// M52-d0-2).
// Twins on this loop's own pattern are the same buses and left out; of several on one
// other pattern only the one closest to this loop's length counts, so no run's time is
// added twice (P20-d1-4 and P20-d1-6). A loop is cut in both directions or not at all,
// so its benefit is everyone either direction's loop stops reach, and the opposite curb
// is no alternative. A different loop of the same route keeps its stops as alternatives.
func (r *Report) addTwins(in Inputs) {
	mostlyOn := func(stops []gtfs.PatternStop, path *geo.Line) bool {
		near := 0
		for _, st := range stops {
			if s := in.Feed.Stops[st.StopID]; s != nil && path.Project(s.XY).Off < 120 {
				near++
			}
		}
		return len(stops) > 0 && 2*near >= len(stops)
	}
	pa, a0, b0 := findPattern(in.Feed, r.Loop)
	own := pa.Stops[a0+1 : b0]
	type twin struct {
		name  string
		inner []gtfs.PatternStop
		diff  float64 // |length - this loop's length|, m
	}
	best := map[*gtfs.Pattern]twin{}
	var order []*gtfs.Pattern
	for _, sib := range in.Siblings {
		p, a, b := findPattern(in.Feed, sib)
		if p == nil || p == pa || b-a < 2 {
			continue
		}
		inner := p.Stops[a+1 : b]
		if !mostlyOn(inner, r.Path) || !mostlyOn(own, p.Shape.Slice(p.Stops[a].M, p.Stops[b].M)) {
			continue
		}
		t := twin{sib.Name, inner, math.Abs(p.Stops[b].M - p.Stops[a].M - (r.B - r.A))}
		if cur, ok := best[p]; !ok {
			order = append(order, p)
			best[p] = t
		} else if t.diff < cur.diff {
			best[p] = t
		}
	}
	for _, p := range order {
		t := best[p]
		r.Twins = append(r.Twins, t.name)
		for _, st := range t.inner {
			if !slices.Contains(r.LoopStops, st.StopID) {
				r.LoopStops = append(r.LoopStops, st.StopID)
			}
		}
	}
}

// railAccess finds stations only the loop brings the route to. The comparison is with
// the route's own other stops whatever -compare says: the question is whether this
// route would still reach the station without the loop.
func (r *Report) railAccess(in Inputs) {
	loopSet := map[string]bool{}
	for _, s := range r.LoopStops {
		loopSet[s] = true
	}
	var loopXY, otherXY []geo.XY
	for _, p := range in.Feed.Patterns() {
		if p.RouteID != r.Loop.Route {
			continue
		}
		for _, st := range p.Stops {
			s := in.Feed.Stops[st.StopID]
			if s == nil {
				continue
			}
			if loopSet[st.StopID] {
				loopXY = append(loopXY, s.XY)
			} else {
				otherXY = append(otherXY, s.XY)
			}
		}
	}
	nearest := func(st *gtfs.Station, pts []geo.XY) float64 {
		d := math.Inf(1)
		for _, p := range pts {
			d = math.Min(d, st.Dist(p))
		}
		return d
	}
	for i := range in.Stations {
		st := &in.Stations[i]
		ld := nearest(st, loopXY)
		if ld > RailReach {
			continue
		}
		if od := nearest(st, otherXY); od > RailReach || od-ld >= 100 {
			r.Rail = append(r.Rail, RailAccess{Station: st, LoopDist: ld, OtherDist: od, Only: od > RailReach})
		}
	}
}

// coverage counts the residents and jobs within walking distance of the loop's stops,
// and how many of them have no alternative. "Alternative" is any other stop of the same
// route (Compare "route") or any bus stop at all (Compare "system").
func (r *Report) coverage(in Inputs) {
	loopSet := map[string]bool{}
	for _, s := range r.LoopStops {
		loopSet[s] = true
	}
	alt := map[string]bool{}
	if in.Compare == "system" {
		for id := range in.Feed.Stops {
			alt[id] = true
		}
	} else {
		for _, p := range in.Feed.Patterns() {
			if p.RouteID == r.Loop.Route {
				for _, s := range p.Stops {
					alt[s.StopID] = true
				}
			}
		}
	}
	for s := range loopSet {
		delete(alt, s)
	}
	for s := range alt {
		r.RestStops = append(r.RestStops, s)
	}
	slices.Sort(r.RestStops)

	snaps := func(ids []string) []walkshed.Snap {
		var out []walkshed.Snap
		for _, id := range ids {
			if st := in.Feed.Stops[id]; st != nil {
				if s, ok := in.Walk.Nearest(st.XY, 150); ok {
					out = append(out, s)
				}
			}
		}
		return out
	}
	// Only alternatives near the loop matter, and the system has ~7,000 stops.
	near := geo.EmptyBBox()
	for _, p := range r.Path.Pts {
		near.Extend(p)
	}
	near = near.Pad(3 * in.WalkDist)
	var restNear []string
	for _, id := range r.RestStops {
		if st := in.Feed.Stops[id]; st != nil && near.Contains(st.XY) {
			restNear = append(restNear, id)
		}
	}

	r.LoopShed = in.Walk.Search(snaps(r.LoopStops), in.WalkDist)
	r.RestShed = in.Walk.Search(snaps(restNear), 2*in.WalkDist)
	r.near, r.walk, r.walkDist = near, in.Walk, in.WalkDist
	c := r.Count(in.Blocks)
	r.Served, r.Unique, r.Stranded, r.UniqueBlocks = c.Served, c.Unique, c.Stranded, c.UniqueBlocks
}

// WalkGraph is the pedestrian graph the walksheds were searched on.
func (r *Report) WalkGraph() *walkshed.Graph { return r.walk }

// Counts are a block set's coverage by the report's walksheds.
type Counts struct {
	Served, Unique, Stranded Coverage
	UniqueBlocks             map[string]bool
	ServedBlocks             map[string]bool
}

// Count measures blocks against the loop's walksheds, so the same loop can be counted
// with different people layers (raw and corrected). A block's people are counted
// where they are: at its internal point, or point by point when the corrected layer
// splits a large block over its buildings. A block counts toward Blocks when any of
// its points does.
func (r *Report) Count(blocks []census.Block) Counts {
	c := Counts{UniqueBlocks: map[string]bool{}, ServedBlocks: map[string]bool{}}
	if r.LoopShed == nil {
		return c
	}
	for i := range blocks {
		b := &blocks[i]
		// Empty blocks (parks, medians) add nothing to the counts but still belong to
		// the area, or they would show as holes in the outlined exclusive walkshed.
		if !r.near.Contains(b.Pt) {
			continue
		}
		var served, unique, stranded bool
		for _, p := range b.Points() {
			s, ok := r.walk.Nearest(p.Pt, 300)
			if !ok || math.IsInf(r.LoopShed.DistAt(s), 1) {
				continue
			}
			add := func(cv *Coverage) { cv.Pop += p.Pop; cv.Jobs += p.Jobs; cv.Stud += p.Stud }
			add(&c.Served)
			served = true
			d := r.RestShed.DistAt(s)
			if d > r.walkDist {
				add(&c.Unique)
				unique = true
			}
			if math.IsInf(d, 1) {
				add(&c.Stranded)
				stranded = true
			}
		}
		if served {
			c.Served.Blocks++
			c.ServedBlocks[b.GEOID] = true
		}
		if unique {
			c.Unique.Blocks++
			c.UniqueBlocks[b.GEOID] = true
		}
		if stranded {
			c.Stranded.Blocks++
		}
	}
	return c
}
