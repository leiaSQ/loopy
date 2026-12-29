package access

import (
	"context"
	"errors"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Shed is everywhere that can be reached from one place: the time it takes, or less, on
// at least half of a window's departures. Never is out of the budget.
type Shed struct {
	Nodes []int32 // s, by node of the pedestrian graph
	Dests []int32 // s, by destination
}

// Never is the travel time to somewhere out of reach.
const Never = never

// Sheds finds the shed of pin in every scenario, by the rules Run counts by.
func Sheds(ctx context.Context, net *Network, g *walkshed.Graph, pin geo.XY, dests []Dest, win Window, scenarios []Scenario, p Params) ([]Shed, error) {
	e := &engine{p: p, net: net, dests: dests, w: newWalker(g), horizon: int32(p.Budget)}
	for i, s := range net.Stops {
		for _, pt := range s.Pts {
			e.w.hang(pt, int32(i), -1, s.Extra*p.WalkSpeed)
		}
		e.change = append(e.change, int32(s.Change))
	}
	for i, d := range dests {
		e.w.hang(d.Pt, -1, int32(i), 0)
	}
	if err := e.links(ctx); err != nil {
		return nil, err
	}
	q := e.newQuery(0, 0)
	onFoot := map[int32]int32{}
	q.ws.visit = func(n int32, d float32) { onFoot[n] = e.sec(d) }
	from, _, ok := q.start(pin)
	if !ok {
		return nil, errors.New("access: the pin is not near any street")
	}

	// When each stop is reached, by scenario and departure.
	n, step := q.departures(win)
	at := make([][][]int32, len(scenarios))
	used := map[int32]bool{}
	key := win.Date.Format(time.DateOnly)
	for s, sc := range scenarios {
		d := sc.Days[key]
		if d == nil {
			d = net.Days[key]
		}
		if d == nil {
			return nil, errors.New("access: no timetable for " + key)
		}
		cs := connections(d.Trips, win.From, win.To+e.horizon)
		for k := range n {
			arr := e.arrivals(from, cs, win.From+k*step, len(d.Trips))
			for i, a := range arr {
				if a != never {
					used[int32(i)] = true
				}
			}
			at[s] = append(at[s], arr)
		}
	}
	around, err := e.around(ctx, used)
	if err != nil {
		return nil, err
	}

	out := make([]Shed, len(scenarios))
	var wg sync.WaitGroup
	for s := range scenarios {
		wg.Go(func() {
			nodes, places := newTimes(len(g.Nodes), int(n)), newTimes(len(dests), int(n))
			for k, arr := range at[s] {
				for i, d := range onFoot {
					nodes.set(i, k, d)
				}
				for _, d := range from.walked {
					places.set(d.dest, k, d.s)
				}
				for i, a := range arr {
					if a == never {
						continue
					}
					for _, x := range around[int32(i)] {
						if a+x.s > e.horizon {
							break
						}
						nodes.set(x.dest, k, a+x.s)
					}
					for _, x := range e.egress[i] {
						if a+x.s > e.horizon {
							break
						}
						places.set(x.dest, k, a+x.s)
					}
				}
			}
			out[s] = Shed{Nodes: nodes.half(), Dests: places.half()}
		})
	}
	wg.Wait()
	return out, ctx.Err()
}

// times holds a time per thing and departure, never by default.
type times struct {
	n int
	t []int32
}

func newTimes(things, n int) times {
	t := times{n, make([]int32, things*n)}
	for i := range t.t {
		t.t[i] = never
	}
	return t
}

func (t times) set(i int32, k int, s int32) {
	if x := &t.t[int(i)*t.n+k]; s < *x {
		*x = s
	}
}

// half is, for each thing, the time that at least half the departures take or beat.
func (t times) half() []int32 {
	out := make([]int32, len(t.t)/t.n)
	for i := range out {
		row := t.t[i*t.n : (i+1)*t.n]
		slices.Sort(row)
		out[i] = row[(t.n-1)/2]
	}
	return out
}

// arrivals is the time from leaving at t to stepping off a vehicle at each stop.
func (e *engine) arrivals(o origin, cs []conn, t int32, trips int) []int32 {
	n := len(e.net.Stops)
	board, arrive, on := make([]int32, n), make([]int32, n), make([]int32, trips)
	for i := range board {
		board[i], arrive[i] = never, never
	}
	for i := range on {
		on[i] = never
	}
	for _, a := range o.access {
		board[a.dest] = min(board[a.dest], t+a.s)
	}
	end := t + e.horizon
	for i := from(cs, t); i < len(cs) && cs[i].dep < end; i++ {
		c := &cs[i]
		if c.seq < on[c.trip] {
			if board[c.from] > c.dep {
				continue
			}
			on[c.trip] = c.seq
		}
		if c.arr >= arrive[c.to] || c.arr > end {
			continue
		}
		arrive[c.to] = c.arr
		board[c.to] = min(board[c.to], c.arr+e.change[c.to])
		for _, f := range e.foot[c.to] {
			board[f.dest] = min(board[f.dest], c.arr+f.s)
		}
	}
	for i := range arrive {
		if arrive[i] != never {
			arrive[i] -= t
		}
	}
	return arrive
}

// around lists the junctions within the longest walk of each of the stops, nearest first.
func (e *engine) around(ctx context.Context, stops map[int32]bool) ([][]reachDest, error) {
	var list []int32
	for s := range stops {
		list = append(list, s)
	}
	out := make([][]reachDest, len(e.net.Stops))
	var next atomic.Int64
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Go(func() {
			ws := e.w.search()
			for ctx.Err() == nil {
				i := int(next.Add(1)) - 1
				if i >= len(list) {
					return
				}
				st := &e.net.Stops[list[i]]
				var src []walkSource
				for _, p := range st.Pts {
					if sn, ok := e.w.g.Nearest(p, e.w.maxSnap); ok {
						src = append(src, walkSource{snap: sn})
					}
				}
				var got []reachDest
				ws.visit = func(n int32, d float32) { got = append(got, reachDest{n, e.sec(d) + int32(st.Extra)}) }
				ws.from(src, e.p.MaxWalk)
				out[list[i]] = got // visited in order of distance
			}
		})
	}
	wg.Wait()
	return out, ctx.Err()
}

// Streets are the stretches of street the shed reaches within limit seconds. A street
// is followed from a junction for as long as the time allows, so one that begins within
// the longest walk of a stop may be drawn past it, up to its next junction.
func (s *Shed) Streets(g *walkshed.Graph, limit float64, p Params) [][]geo.XY {
	dist := map[int]float64{}
	for i, t := range s.Nodes {
		if float64(t) <= limit {
			dist[i] = float64(t) * p.WalkSpeed
		}
	}
	var out [][]geo.XY
	for _, l := range g.Within(dist, limit*p.WalkSpeed).Reached() {
		out = append(out, l.Pts)
	}
	return out
}
