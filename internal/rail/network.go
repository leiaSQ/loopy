package rail

import (
	"fmt"
	"math"
	"slices"
	"sort"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Svc is a service made concrete: stations resolved, headways and running times set.
type Svc struct {
	Name, Class string
	Ring        bool
	Express     bool   // runs on other services' track past some of their stations
	TPHWith     string // runs as many trains an hour as this service
	Stops       []*Station
	Pos         []geo.XY  // the platform each stop boards at
	Head        []float64 // headway at each stop, min
	Run         []float64 // s from stop i to stop i+1 (on a ring, the last entry closes it)
	How         []string  // how each Run was priced: timetable | drawn | straight
	TPH         float64   // trains an hour each way, when params.capacity sets them
	Limit       string    // what stops TPH going higher
	Ends        []string  // how it turns at each end, "pocket track at Mt Vernon Sq"
}

// Net is one scenario's network.
type Net struct {
	Name, Note string
	Svcs       []*Svc
	Used       []bool // by station ID: some service calls there
	Common     int    // the last Common services are combined-frequency stretches (addCommon)
}

// Builder turns scenarios into networks. It holds what every scenario shares: the
// stations, today's timetable and the drawn track lines.
type Builder struct {
	Reg    *Registry
	P      Params
	feed   *gtfs.Feed
	byGTFS map[string]*Station // parent stop_id
	parent map[string]string   // platform stop_id -> parent stop_id
	times  map[[2]int][]float64
	tracks []track
	day    time.Time
	lo, hi int // peak window, s after midnight
}

type track struct {
	line *geo.Line
	ring bool
	name string
}

// NewBuilder reads today's timetable for running times and keeps the drawn lines (plan
// segments and circle lines) for pricing new track.
func NewBuilder(reg *Registry, p Params, feed *gtfs.Feed, lines []Feature, rings []Feature) (*Builder, error) {
	b := &Builder{Reg: reg, P: p, feed: feed, byGTFS: map[string]*Station{}, parent: map[string]string{}, times: map[[2]int][]float64{}}
	var err error
	if b.lo, err = gtfs.ParseTime(p.Peak[0] + ":00"); err == nil {
		b.hi, err = gtfs.ParseTime(p.Peak[1] + ":00")
	}
	if err != nil || b.hi <= b.lo {
		return nil, fmt.Errorf("rail config: peak %v: want [\"HH:MM\", \"HH:MM\"]", p.Peak)
	}
	for _, s := range reg.St {
		if s.GTFS != "" {
			b.byGTFS[s.GTFS] = s
		}
	}
	for id, st := range feed.Stops {
		if st.Parent != "" {
			b.parent[id] = st.Parent
		} else {
			b.parent[id] = id
		}
	}
	b.day = feed.TypicalDay(feed.Start(), time.Tuesday)
	for _, t := range feed.Trips {
		if !feed.Active(t.ServiceID, b.day) {
			continue
		}
		st := feed.StopTimes[t.ID]
		for i := 1; i < len(st); i++ {
			if st[i-1].Dep < b.lo || st[i-1].Dep >= b.hi {
				continue
			}
			a, z := b.byGTFS[b.parent[st[i-1].StopID]], b.byGTFS[b.parent[st[i].StopID]]
			if a == nil || z == nil || a == z {
				continue
			}
			b.times[pairKey(a, z)] = append(b.times[pairKey(a, z)], float64(st[i].Arr-st[i-1].Dep))
		}
	}
	for _, f := range lines {
		for _, l := range f.Lines {
			b.tracks = append(b.tracks, track{geo.NewLine(l), false, f.Str("NAME")})
		}
	}
	for _, f := range rings {
		for _, l := range f.Lines {
			b.tracks = append(b.tracks, track{geo.NewLine(l), true, f.Str("NAME")})
		}
	}
	for _, sh := range feed.Shapes {
		b.tracks = append(b.tracks, track{sh, false, "today"})
	}
	return b, nil
}

func pairKey(a, z *Station) [2]int {
	if a.ID > z.ID {
		a, z = z, a
	}
	return [2]int{a.ID, z.ID}
}

// Today builds the current network from the timetable: per route, its longest
// stopping pattern, with each station's peak headway from the trains that call there.
func (b *Builder) Today(name, note string) (*Net, error) {
	n := &Net{Name: name, Note: note, Used: make([]bool, len(b.Reg.St))}
	calls := map[string]map[*Station][2]int{} // route -> station -> trains per direction
	for _, t := range b.feed.Trips {
		if !b.feed.Active(t.ServiceID, b.day) {
			continue
		}
		for _, st := range b.feed.StopTimes[t.ID] {
			if st.Dep < b.lo || st.Dep >= b.hi {
				continue
			}
			s := b.byGTFS[b.parent[st.StopID]]
			if s == nil {
				continue
			}
			if calls[t.RouteID] == nil {
				calls[t.RouteID] = map[*Station][2]int{}
			}
			c := calls[t.RouteID][s]
			c[min(t.Dir, 1)]++
			calls[t.RouteID][s] = c
		}
	}
	window := float64(b.hi-b.lo) / 60
	byRoute := map[string]*gtfs.Pattern{}
	for _, p := range b.feed.Patterns() {
		if p.Dir != 0 {
			continue
		}
		if q := byRoute[p.RouteID]; q == nil || len(p.Stops) > len(q.Stops) {
			byRoute[p.RouteID] = p
		}
	}
	routes := make([]string, 0, len(byRoute))
	for r := range byRoute {
		routes = append(routes, r)
	}
	sort.Strings(routes)
	for _, r := range routes {
		p := byRoute[r]
		name := r
		if rt := b.feed.Routes[r]; rt != nil && rt.Long != "" {
			name = rt.Long
		}
		sv := &Svc{Name: name, Class: "heavy"}
		for _, ps := range p.Stops {
			s := b.byGTFS[b.parent[ps.StopID]]
			if s == nil || (len(sv.Stops) > 0 && sv.Stops[len(sv.Stops)-1] == s) {
				continue
			}
			c := calls[r][s]
			trains := float64(c[0]+c[1]) / 2
			h := window // a station the route barely serves in the peak still gets one train
			if trains > 1 {
				h = window / trains
			}
			sv.Stops = append(sv.Stops, s)
			sv.Pos = append(sv.Pos, s.Pt)
			sv.Head = append(sv.Head, h)
		}
		if err := b.price(sv); err != nil {
			return nil, err
		}
		n.Svcs = append(n.Svcs, sv)
	}
	if err := b.addCommon(n); err != nil {
		return nil, err
	}
	n.mark()
	return n, nil
}

// Plan builds a scenario from its service list. Every station name must resolve.
func (b *Builder) Plan(sc Scenario) (*Net, error) {
	n := &Net{Name: sc.Name, Note: sc.Note, Used: make([]bool, len(b.Reg.St))}
	var missing []string
	for _, c := range sc.Services {
		sv := &Svc{Name: c.Name, Class: c.Class, Ring: c.Ring, Express: c.Express, TPHWith: c.TPHWith}
		for _, name := range c.Stations {
			s := b.Reg.Find(name)
			if s == nil {
				missing = append(missing, fmt.Sprintf("%s: %q", c.Name, name))
				continue
			}
			sv.Stops = append(sv.Stops, s)
			sv.Pos = append(sv.Pos, s.PtFor(name))
			sv.Head = append(sv.Head, c.Headway)
		}
		if len(missing) > 0 {
			continue
		}
		if err := b.price(sv); err != nil {
			return nil, fmt.Errorf("scenario %s: %w", sc.Name, err)
		}
		n.Svcs = append(n.Svcs, sv)
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("scenario %s: no station named %v (names must match the GTFS, the plan's stations or the loop CSV; see loopy rail stations)", sc.Name, missing)
	}
	if b.P.Capacity != nil {
		if err := b.allocate(n.Svcs); err != nil {
			return nil, fmt.Errorf("scenario %s: %w", sc.Name, err)
		}
	}
	if err := b.addCommon(n); err != nil {
		return nil, err
	}
	n.mark()
	return n, nil
}

func (n *Net) mark() {
	for _, sv := range n.Svcs {
		for _, s := range sv.Stops {
			n.Used[s.ID] = true
		}
	}
}

// price sets Run and How for every leg.
func (b *Builder) price(sv *Svc) error {
	legs := len(sv.Stops) - 1
	if sv.Ring {
		legs++
	}
	cl, ok := b.P.Classes[sv.Class]
	if !ok {
		return fmt.Errorf("service %s: unknown class %q", sv.Name, sv.Class)
	}
	sv.Run, sv.How = make([]float64, legs), make([]string, legs)
	for i := range legs {
		j := (i + 1) % len(sv.Stops)
		a, z := sv.Stops[i], sv.Stops[j]
		if ts := b.times[pairKey(a, z)]; len(ts) > 0 {
			sv.Run[i], sv.How[i] = median(ts), "timetable"
			continue
		}
		d, how := b.trackDist(sv.Pos[i], sv.Pos[j])
		sv.Run[i], sv.How[i] = cl.runTime(d), how
	}
	return nil
}

// trackDist is the distance along the shortest drawn line both points lie on, or the
// straight line times Detour when none joins them.
func (b *Builder) trackDist(p, q geo.XY) (float64, string) {
	best := math.Inf(1)
	for _, t := range b.tracks {
		a, z := t.line.Project(p), t.line.Project(q)
		if a.Off > b.P.OnLine || z.Off > b.P.OnLine {
			continue
		}
		d := math.Abs(z.M - a.M)
		if t.ring {
			d = math.Min(d, t.line.Length()-d)
		}
		// A drawn line much longer than the straight distance is the wrong line (two
		// stations both near a line that loops away between them).
		if d < best && d < 3*geo.Dist(p, q)+200 {
			best = d
		}
	}
	if !math.IsInf(best, 1) && best > 0 {
		return best, "drawn"
	}
	return geo.Dist(p, q) * b.P.Detour, "straight"
}

// runTime: accelerate, cruise if the spacing allows, brake, dwell.
func (c Class) runTime(d float64) float64 {
	v := c.MaxKmh / 3.6
	if d >= v*v/c.Accel {
		return d/v + v/c.Accel + c.Dwell
	}
	return 2*math.Sqrt(d/c.Accel) + c.Dwell
}

func median(xs []float64) float64 {
	s := slices.Clone(xs)
	slices.Sort(s)
	if len(s)%2 == 1 {
		return s[len(s)/2]
	}
	return (s[len(s)/2-1] + s[len(s)/2]) / 2
}

// Calibration compares the heavy-rail class against today's timetable on every timed
// pair a drawn GTFS shape joins: the median of model / timetable, and how many pairs.
func (b *Builder) Calibration(class string) (float64, int) {
	cl, ok := b.P.Classes[class]
	if !ok {
		return math.NaN(), 0
	}
	var ratios []float64
	for k, ts := range b.times {
		a, z := b.Reg.St[k[0]], b.Reg.St[k[1]]
		best := math.Inf(1)
		for _, t := range b.tracks {
			if t.name != "today" {
				continue
			}
			pa, pz := t.line.Project(a.Pt), t.line.Project(z.Pt)
			if pa.Off < 150 && pz.Off < 150 {
				best = math.Min(best, math.Abs(pz.M-pa.M))
			}
		}
		if tt := median(ts); !math.IsInf(best, 1) && tt > 0 {
			ratios = append(ratios, cl.runTime(best)/tt)
		}
	}
	if len(ratios) == 0 {
		return math.NaN(), 0
	}
	return median(ratios), len(ratios)
}

// addCommon handles common lines: where several services call at the same consecutive
// stations, a rider travelling only within that stretch boards whichever comes first.
// Each such set of services gets an extra service over each stretch they all run,
// at their combined frequency (1/h = Σ 1/h_i); the router then takes the combined
// service for trips inside the stretch and a member's own for trips beyond it.
func (b *Builder) addCommon(n *Net) error {
	n.Common = 0
	uses := map[[2]int][]int{} // station pair -> services running it
	for k, sv := range n.Svcs {
		for i := range len(sv.Run) {
			e := pairKey(sv.Stops[i], sv.Stops[(i+1)%len(sv.Stops)])
			if !slices.Contains(uses[e], k) {
				uses[e] = append(uses[e], k)
			}
		}
	}
	sets := map[string][]int{}
	for _, ks := range uses {
		if len(ks) < 2 {
			continue
		}
		slices.Sort(ks)
		for mask := 1; mask < 1<<len(ks); mask++ {
			var sub []int
			for i, k := range ks {
				if mask&(1<<i) != 0 {
					sub = append(sub, k)
				}
			}
			if len(sub) >= 2 {
				sets[fmt.Sprint(sub)] = sub
			}
		}
	}
	keys := make([]string, 0, len(sets))
	for k := range sets {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var extra []*Svc
	for _, key := range keys {
		sub := sets[key]
		lead := n.Svcs[sub[0]]
		all := func(e [2]int) bool {
			for _, k := range sub {
				if !slices.Contains(uses[e], k) {
					return false
				}
			}
			return true
		}
		// Maximal stretches along the first member where every member runs each leg.
		var run []int
		flush := func() {
			if len(run) >= 2 {
				sv := &Svc{Name: "common:", Class: lead.Class}
				for _, k := range sub {
					sv.Name += " " + n.Svcs[k].Name
				}
				for _, i := range run {
					s := lead.Stops[i]
					freq := 0.0
					for _, k := range sub {
						if j := slices.Index(n.Svcs[k].Stops, s); j >= 0 {
							freq += 1 / n.Svcs[k].Head[j]
						}
					}
					sv.Stops = append(sv.Stops, s)
					sv.Pos = append(sv.Pos, lead.Pos[i])
					sv.Head = append(sv.Head, 1/freq)
				}
				// Same track, same running times as the first member.
				sv.Run = slices.Clone(lead.Run[run[0]:run[len(run)-1]])
				sv.How = slices.Clone(lead.How[run[0]:run[len(run)-1]])
				extra = append(extra, sv)
			}
			run = run[:0]
		}
		for i := range len(lead.Stops) - 1 {
			if all(pairKey(lead.Stops[i], lead.Stops[i+1])) {
				if len(run) == 0 {
					run = append(run, i)
				}
				run = append(run, i+1)
			} else {
				flush()
			}
		}
		flush()
	}
	n.Common = len(extra)
	n.Svcs = append(n.Svcs, extra...)
	return nil
}
