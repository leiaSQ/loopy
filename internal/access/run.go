package access

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Params are the rules of the trip.
type Params struct {
	WalkSpeed     float64 // m/s
	MaxWalk       float64 // m, longest walk to, between or from stops; walking all the way is limited only by the time budget
	StopChange    float64 // s to change buses at one stop, and on top of the walk between two
	StationExtra  float64 // s between a station's entrance and its platform
	StationChange float64 // s to change trains
	Step          float64 // s between sampled departures
	Budget        float64 // s, door to door
}

// DefaultParams: the walk speed makes the loop report's 400 m the usual five minutes,
// and departures seven minutes apart fall on every phase of the usual headways. Nobody
// may walk all the way to a destination and yet not to a bus, so MaxWalk is set where it
// no longer binds: beyond 30 minutes on foot to or from a vehicle, a longer limit changes
// nothing within the hour. At 800 m, cutting a loop left people past it no transit at all.
var DefaultParams = Params{
	WalkSpeed: 400.0 / 300, MaxWalk: 2400, StopChange: 60, StationExtra: 90, StationChange: 120,
	Step: 7 * 60, Budget: 60 * 60,
}

// Window is a stretch of departure times on one day.
type Window struct {
	Name     string
	Date     time.Time
	From, To int32 // s after midnight
}

func (w Window) Weekday() bool {
	return w.Date.Weekday() != time.Saturday && w.Date.Weekday() != time.Sunday
}

// Kinds are the destinations counted, in the order results are indexed.
var Kinds = []string{"Jobs", "Schools", "Hospitals", "Grocery stores", "Universities"}

const (
	Jobs = iota
	Schools
	Hospitals
	Groceries
	Universities
	NKinds
)

// Dest is a destination, or several jobs at one place.
type Dest struct {
	Pt   geo.XY
	Kind int
	N    float64
	Name string
}

// Origin is residents at one place.
type Origin struct {
	Pt    geo.XY
	Pop   float64
	Block string // GEOID, whose first five digits are the county
}

// Scenario is a timetable for each day; days it lacks are as in the base.
type Scenario struct {
	Name   string
	Days   map[string]*Day
	Routes []string // the routes it changes
}

// Counts is destinations of each kind reached within the budget, averaged over departures.
type Counts [NKinds]float32

// Result holds every origin's counts in every window and scenario.
type Result struct {
	Origins   []Origin
	Windows   []Window
	Scenarios []Scenario
	Params    Params
	// N[scenario][window][origin]; scenario 0 is the first given, the base.
	N [][][]Counts
	// Near[stop] is not kept; NearStops[i] lists the bus stops within MaxWalk of
	// origin i on foot, for grouping origins by what they live near.
	NearStops [][]StopWalk
	OffStreet []bool // origins too far from any street in the network; all their counts are 0
	Unplaced  int    // destinations likewise
	Places    []Dest // what the origins are, in a Served result
	Reused    float64
}

type StopWalk struct {
	Stop int32
	D    float32 // m
}

type reachDest struct {
	dest int32
	s    int32 // walk, s
}

type engine struct {
	p       Params
	net     *Network
	dests   []Dest
	w       *walker
	foot    [][]reachDest // stop -> stops, s including StopChange, nearest first
	egress  [][]reachDest // stop -> destinations, nearest first
	change  []int32
	horizon int32
}

// Run measures every scenario. scenarios[0] is the base the others are compared with:
// a place that cannot reach a changed route within the budget is not computed
// again, because nothing it can do has changed.
func Run(ctx context.Context, net *Network, g *walkshed.Graph, origins []Origin, dests []Dest, windows []Window, scenarios []Scenario, p Params, logf func(string, ...any)) (*Result, error) {
	e := &engine{p: p, net: net, dests: dests, w: newWalker(g), horizon: int32(p.Budget)}
	res := &Result{Origins: origins, Windows: windows, Scenarios: scenarios, Params: p,
		NearStops: make([][]StopWalk, len(origins)), OffStreet: make([]bool, len(origins))}
	for i, s := range net.Stops {
		for _, pt := range s.Pts {
			e.w.hang(pt, int32(i), -1, s.Extra*p.WalkSpeed)
		}
		e.change = append(e.change, int32(s.Change))
	}
	for i, d := range dests {
		if !e.w.hang(d.Pt, -1, int32(i), 0) {
			res.Unplaced++
		}
	}
	if err := e.links(ctx); err != nil {
		return nil, err
	}
	logf("access: %d stops, %d destinations, %d places to start from", len(net.Stops), len(dests), len(origins))

	pl, err := e.plan(windows, scenarios)
	if err != nil {
		return nil, err
	}
	res.N = make([][][]Counts, len(scenarios))
	for s := range scenarios {
		res.N[s] = make([][]Counts, len(windows))
		for w := range windows {
			res.N[s][w] = make([]Counts, len(origins))
		}
	}
	batches := neighbours(origins)
	var next, done, reused atomic.Int64
	var wg sync.WaitGroup
	t0 := time.Now()
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			q := e.newQuery(pl.maxTrips, len(scenarios))
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(batches) {
					return
				}
				reused.Add(q.batch(res, pl, batches[i]))
				n := done.Add(int64(len(batches[i])))
				if n/10000 != (n-int64(len(batches[i])))/10000 {
					logf("access: %d of %d places, %s", n, len(origins), time.Since(t0).Round(time.Second))
				}
			}
		})
	}
	wg.Wait()
	if k := (len(scenarios) - 1) * len(windows) * len(origins); k > 0 {
		res.Reused = float64(reused.Load()) / float64(k)
	}
	return res, ctx.Err()
}

// plan is the timetables made ready to scan, by scenario and window.
type plan struct {
	conns    [][][]conn
	maxTrips int
	// mask[w][trip] has a bit for each scenario whose routes the base trip belongs to.
	mask [][]uint64
	// own[s][w] is the scenario's trips on the routes it changes, numbered from 0.
	own      [][][]conn
	ownTrips int
}

func (e *engine) plan(windows []Window, scenarios []Scenario) (*plan, error) {
	if len(scenarios) > 64 {
		return nil, fmt.Errorf("access: %d scenarios; at most 64 at once", len(scenarios))
	}
	pl := &plan{conns: make([][][]conn, len(scenarios)), own: make([][][]conn, len(scenarios)), mask: make([][]uint64, len(windows))}
	type tw struct {
		d  *Day
		lo int32
	}
	made := map[tw][]conn{} // scenarios often share a day
	for s, sc := range scenarios {
		pl.conns[s], pl.own[s] = make([][]conn, len(windows)), make([][]conn, len(windows))
		for w, win := range windows {
			key := win.Date.Format(time.DateOnly)
			base := e.net.Days[key]
			d := sc.Days[key]
			if d == nil {
				d = base
			}
			if d == nil || base == nil {
				return nil, fmt.Errorf("access: no timetable for %s", key)
			}
			k := tw{d, win.From}
			if made[k] == nil {
				made[k] = connections(d.Trips, win.From, win.To+e.horizon)
			}
			pl.conns[s][w] = made[k]
			pl.maxTrips = max(pl.maxTrips, len(d.Trips))
			if s == 0 {
				pl.mask[w] = make([]uint64, len(d.Trips))
				continue
			}
			for t := range base.Trips {
				if slices.Contains(sc.Routes, base.Trips[t].Route) {
					pl.mask[w][t] |= 1 << s
				}
			}
			var own []Trip
			for _, t := range d.Trips {
				if slices.Contains(sc.Routes, t.Route) {
					own = append(own, t)
				}
			}
			pl.own[s][w] = connections(own, win.From, win.To+e.horizon)
			pl.ownTrips = max(pl.ownTrips, len(own))
		}
	}
	return pl, nil
}

// neighbours batches origins that live close together, at most batchSize of them.
func neighbours(origins []Origin) [][]int {
	const cell, batchSize = 1000.0, 64
	key := func(i int) [2]int {
		return [2]int{int(origins[i].Pt.X / cell), int(origins[i].Pt.Y / cell)}
	}
	order := make([]int, len(origins))
	for i := range order {
		order[i] = i
	}
	slices.SortStableFunc(order, func(a, b int) int {
		ka, kb := key(a), key(b)
		if ka[0] != kb[0] {
			return ka[0] - kb[0]
		}
		return ka[1] - kb[1]
	})
	var out [][]int
	for i, o := range order {
		if i == 0 || key(o) != key(order[i-1]) || len(out[len(out)-1]) == batchSize {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], o)
	}
	return out
}

// links searches the streets from every stop once: stops and destinations in reach.
func (e *engine) links(ctx context.Context) error {
	n := len(e.net.Stops)
	e.foot, e.egress = make([][]reachDest, n), make([][]reachDest, n)
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			s := e.w.search()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= n {
					return
				}
				st := &e.net.Stops[i]
				var src []walkSource
				for _, p := range st.Pts {
					if sn, ok := e.w.g.Nearest(p, e.w.maxSnap); ok {
						src = append(src, walkSource{sn, st.Extra * e.p.WalkSpeed})
					}
				}
				// The extra at each end is time inside a station, not part of the walk
				// the limit is about.
				s.from(src, e.p.MaxWalk+2*e.p.StationExtra*e.p.WalkSpeed)
				best := map[int32]int32{}
				for _, k := range s.reached {
					t := &e.w.things[k]
					walk := float64(s.tDist[k]) - st.Extra*e.p.WalkSpeed
					if t.stop >= 0 {
						walk -= e.net.Stops[t.stop].Extra * e.p.WalkSpeed
					}
					if walk > e.p.MaxWalk || t.stop == int32(i) {
						continue
					}
					sec := e.sec(s.tDist[k])
					if t.dest >= 0 {
						e.egress[i] = append(e.egress[i], reachDest{t.dest, sec})
					} else if b, ok := best[t.stop]; !ok || sec < b {
						best[t.stop] = sec
					}
				}
				for to, sec := range best {
					e.foot[i] = append(e.foot[i], reachDest{to, sec + int32(e.p.StopChange)})
				}
				for _, l := range [][]reachDest{e.foot[i], e.egress[i]} {
					slices.SortFunc(l, func(a, b reachDest) int {
						if a.s != b.s {
							return int(a.s - b.s)
						}
						return int(a.dest - b.dest)
					})
				}
			}
		})
	}
	wg.Wait()
	return ctx.Err()
}

func (e *engine) sec(m float32) int32 { return int32(float64(m)/e.p.WalkSpeed + 0.5) }

// query is one worker's state.
type query struct {
	e  *engine
	ws *walkSearch
	origin

	board  []int32 // stop -> earliest time ready to board
	arrive []int32 // stop -> earliest arrival by vehicle
	on     []int32 // trip -> first hop that can be ridden, never if none
	at     []int32 // dest -> earliest arrival by transit
	usedS  []int32 // stops, trips and dests to reset
	usedT  []int32
	usedD  []int32
	better []int32 // stops whose arrival this departure improved
	isBet  []bool

	// The journeys behind the base's labels: a bit per scenario whose routes they ride.
	boardBy, arriveBy, onBy, atBy []uint64

	ownOn  [][]int32 // scenario -> like on, for its own trips
	walk   []int32   // dest -> s on foot all the way, never if out of budget
	picked []conn
}

// origin is where one search starts.
type origin struct {
	access []reachDest // stops in walking reach, s
	walked []reachDest // destinations within the budget on foot, s
}

func (e *engine) newQuery(trips, scenarios int) *query {
	fill := func(n int) []int32 {
		s := make([]int32, n)
		for i := range s {
			s[i] = never
		}
		return s
	}
	n := len(e.net.Stops)
	return &query{e: e, ws: e.w.search(), walk: fill(len(e.dests)), board: fill(n), arrive: fill(n), on: fill(trips), at: fill(len(e.dests)),
		isBet: make([]bool, n), boardBy: make([]uint64, n), arriveBy: make([]uint64, n), onBy: make([]uint64, trips), atBy: make([]uint64, len(e.dests)),
		ownOn: make([][]int32, scenarios)}
}

// start walks from an origin; ok=false when it is not near any street.
func (q *query) start(p geo.XY) (o origin, near []StopWalk, ok bool) {
	sn, ok := q.e.w.g.Nearest(p, q.e.w.maxSnap)
	if !ok {
		return o, nil, false
	}
	q.ws.from([]walkSource{{snap: sn}}, float64(q.e.horizon)*q.e.p.WalkSpeed)
	best := map[int32]float32{}
	for _, k := range q.ws.reached {
		t, d := &q.e.w.things[k], q.ws.tDist[k]
		if t.dest >= 0 {
			o.walked = append(o.walked, reachDest{t.dest, q.e.sec(d)})
			continue
		}
		m := d - float32(q.e.net.Stops[t.stop].Extra*q.e.p.WalkSpeed)
		if float64(m) > q.e.p.MaxWalk {
			continue
		}
		if old, ok := best[t.stop]; !ok || m < old {
			best[t.stop] = m
		}
	}
	for s, m := range best {
		near = append(near, StopWalk{s, m})
	}
	slices.SortFunc(near, func(a, b StopWalk) int { return int(a.Stop - b.Stop) })
	for _, x := range near {
		o.access = append(o.access, reachDest{x.Stop, q.e.sec(x.D) + int32(q.e.net.Stops[x.Stop].Extra)})
	}
	return o, near, true
}

// batch measures a neighbourhood's origins in every window and scenario, and returns
// how many scenario runs it could skip. For each timetable it first finds the hops that
// somebody starting from the best-placed door for every stop could ride; no one in the
// batch can ride any other, so the searches proper scan only those.
func (q *query) batch(res *Result, pl *plan, batch []int) (skipped int64) {
	starts := make([]origin, len(batch))
	all := map[int32]int32{}
	for k, i := range batch {
		o, near, ok := q.start(res.Origins[i].Pt)
		starts[k], res.NearStops[i], res.OffStreet[i] = o, near, !ok
		for _, a := range o.access {
			if old, ok := all[a.dest]; !ok || a.s < old {
				all[a.dest] = a.s
			}
		}
	}
	var anyone origin
	for s, t := range all {
		anyone.access = append(anyone.access, reachDest{s, t})
	}
	for w, win := range res.Windows {
		var redo []uint64 // by origin: scenarios that need their own run
		for s := range res.Scenarios {
			picked := false
			for k, i := range batch {
				if res.OffStreet[i] {
					redo = append(redo, 0)
					continue
				}
				if s > 0 && redo[k]&(1<<s) == 0 {
					res.N[s][w][i] = res.N[0][w][i]
					skipped++
					continue
				}
				if !picked {
					q.pick(anyone, pl.conns[s][w], win)
					picked = true
				}
				if s == 0 {
					n, differs := q.run(starts[k], q.picked, win, pl, w)
					res.N[0][w][i] = n
					redo = append(redo, differs)
				} else {
					res.N[s][w][i], _ = q.run(starts[k], q.picked, win, nil, w)
				}
			}
		}
	}
	return skipped
}

func (q *query) reset() {
	for _, s := range q.usedS {
		q.board[s], q.arrive[s], q.boardBy[s], q.arriveBy[s] = never, never, 0, 0
	}
	for _, t := range q.usedT {
		q.on[t], q.onBy[t] = never, 0
	}
	for _, d := range q.usedD {
		q.at[d], q.atBy[d] = never, 0
	}
	q.usedS, q.usedT, q.usedD = q.usedS[:0], q.usedT[:0], q.usedD[:0]
}

func (q *query) ready(s, t int32) bool {
	if t >= q.board[s] {
		return false
	}
	if q.board[s] == never && q.arrive[s] == never {
		q.usedS = append(q.usedS, s)
	}
	q.board[s] = t
	return true
}

func from(cs []conn, t int32) int {
	i, _ := slices.BinarySearchFunc(cs, t, func(c conn, t int32) int { return int(c.dep - t) })
	return i
}

func (q *query) departures(win Window) (n, step int32) {
	step = int32(q.e.p.Step)
	return (win.To - win.From + step - 1) / step, step
}

// pick sets q.picked to the hops o could ride on some departure in the window.
func (q *query) pick(o origin, cs []conn, win Window) {
	q.reset()
	e := q.e
	use := make([]bool, len(cs))
	n, step := q.departures(win)
	for k := n - 1; k >= 0; k-- {
		t := win.From + k*step
		end := t + e.horizon
		for _, a := range o.access {
			q.ready(a.dest, t+a.s)
		}
		for i := from(cs, t); i < len(cs) && cs[i].dep < end; i++ {
			c := &cs[i]
			if c.seq < q.on[c.trip] {
				if q.board[c.from] > c.dep {
					continue
				}
				if q.on[c.trip] == never {
					q.usedT = append(q.usedT, c.trip)
				}
				q.on[c.trip] = c.seq
			}
			use[i] = true
			if c.arr >= q.arrive[c.to] || c.arr > end {
				continue
			}
			if q.board[c.to] == never && q.arrive[c.to] == never {
				q.usedS = append(q.usedS, c.to)
			}
			q.arrive[c.to] = c.arr
			q.ready(c.to, c.arr+e.change[c.to])
			for _, f := range e.foot[c.to] {
				if c.arr+f.s > end {
					break
				}
				q.ready(f.dest, c.arr+f.s)
			}
		}
	}
	q.picked = q.picked[:0]
	for i, u := range use {
		if u {
			q.picked = append(q.picked, cs[i])
		}
	}
}

// run averages the destinations reached over a window's departures. Departures are
// taken latest first and labels kept between them: arriving somewhere by T is still
// possible for someone who sets out earlier, so each scan only adds improvements.
//
// With pl it is the base run, and also reports which scenarios could differ. One cannot
// when (a) no destination counted here is reached by riding a route it changes, so
// taking those trips away loses nothing, and (b) none of its own versions of them gets
// anywhere sooner than the base does, so putting them back gains nothing.
func (q *query) run(o origin, cs []conn, win Window, pl *plan, w int) (out Counts, differs uint64) {
	e := q.e
	q.reset()
	for _, d := range o.walked {
		q.walk[d.dest] = d.s
	}
	if pl != nil {
		for s := range q.ownOn {
			if q.ownOn[s] == nil {
				q.ownOn[s] = make([]int32, pl.ownTrips)
			}
			for i := range q.ownOn[s] {
				q.ownOn[s][i] = never
			}
		}
	}

	var sum [NKinds]float64
	n, step := q.departures(win)
	for k := n - 1; k >= 0; k-- {
		t := win.From + k*step
		end := t + e.horizon
		for _, a := range o.access {
			if q.ready(a.dest, t+a.s) {
				q.boardBy[a.dest] = 0
			}
		}
		for i := from(cs, t); i < len(cs) && cs[i].dep < end; i++ {
			c := &cs[i]
			if c.seq < q.on[c.trip] {
				if q.board[c.from] > c.dep {
					continue
				}
				if q.on[c.trip] == never {
					q.usedT = append(q.usedT, c.trip)
				}
				q.on[c.trip] = c.seq
				if pl != nil {
					q.onBy[c.trip] = q.boardBy[c.from] | pl.mask[w][c.trip]
				}
			}
			if c.arr >= q.arrive[c.to] || c.arr > end {
				continue
			}
			if q.board[c.to] == never && q.arrive[c.to] == never {
				q.usedS = append(q.usedS, c.to)
			}
			by := q.onBy[c.trip]
			q.arrive[c.to], q.arriveBy[c.to] = c.arr, by
			if !q.isBet[c.to] {
				q.isBet[c.to] = true
				q.better = append(q.better, c.to)
			}
			if q.ready(c.to, c.arr+e.change[c.to]) {
				q.boardBy[c.to] = by
			}
			for _, f := range e.foot[c.to] {
				if c.arr+f.s > end {
					break
				}
				if q.ready(f.dest, c.arr+f.s) {
					q.boardBy[f.dest] = by
				}
			}
		}
		for _, s := range q.better {
			q.isBet[s] = false
			arr, by := q.arrive[s], q.arriveBy[s]
			for _, f := range e.egress[s] {
				a := arr + f.s
				if a > end {
					break
				}
				if a < q.at[f.dest] {
					if q.at[f.dest] == never {
						q.usedD = append(q.usedD, f.dest)
					}
					q.at[f.dest], q.atBy[f.dest] = a, by
				}
			}
		}
		q.better = q.better[:0]

		count := func(d, took int32) {
			if took <= e.horizon {
				sum[e.dests[d].Kind] += e.dests[d].N
			}
		}
		for _, d := range o.walked {
			count(d.dest, min(d.s, q.at[d.dest]-t))
		}
		for _, d := range q.usedD {
			took := q.at[d] - t
			if q.walk[d] == never {
				count(d, took)
			}
			if took <= e.horizon && took < q.walk[d] {
				differs |= q.atBy[d]
			}
		}
		if pl != nil {
			for s := 1; s < len(pl.own); s++ {
				if differs&(1<<s) == 0 && q.gains(pl.own[s][w], q.ownOn[s], t, end) {
					differs |= 1 << s
				}
			}
		}
	}
	for _, d := range o.walked {
		q.walk[d.dest] = never
	}
	for k := range sum {
		out[k] = float32(sum[k] / float64(n))
	}
	return out, differs
}

// gains reports whether riding any of cs, boarded as early as the labels allow, beats
// an arrival the labels have.
func (q *query) gains(cs []conn, on []int32, t, end int32) bool {
	for i := from(cs, t); i < len(cs) && cs[i].dep < end; i++ {
		c := &cs[i]
		if c.seq < on[c.trip] {
			if q.board[c.from] > c.dep {
				continue
			}
			on[c.trip] = c.seq
		}
		if c.arr < q.arrive[c.to] && c.arr <= end {
			return true
		}
	}
	return false
}
