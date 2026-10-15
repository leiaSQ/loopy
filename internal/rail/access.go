package rail

import (
	"math"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Sheds holds, for every station in the registry, the people points that reach it on
// foot within the walk distance and, with feeders, by bus within the access limit.
// Scenarios share it: which stations are open changes, the streets and buses do not.
type Sheds struct {
	Pts   []census.SubPoint
	reach [][]reach // by station ID, on foot
	bus   [][]reach // by station ID, by bus (AddFeeders)
	walk  float64

	grid  map[[2]int32][]int
	snaps map[int]walkshed.Snap
	zones *Zones
}

// reach is a point's cost to a station in metres of walking: the distance on foot,
// or for a bus the whole trip's time times walking speed.
type reach struct {
	pt int
	d  float64
}

// maxSnap is how far a point may be from the nearest walkable way and still count.
const maxSnap = 300.0

const shedCell = 500.0

func cellKey(p geo.XY) [2]int32 {
	return [2]int32{int32(math.Floor(p.X / shedCell)), int32(math.Floor(p.Y / shedCell))}
}

// near lists the points within r metres (straight line) of p.
func (sh *Sheds) near(p geo.XY, r float64) []int {
	var out []int
	k := cellKey(p)
	n := int32(math.Ceil(r/shedCell)) + 1
	for x := k[0] - n; x <= k[0]+n; x++ {
		for y := k[1] - n; y <= k[1]+n; y++ {
			for _, i := range sh.grid[[2]int32{x, y}] {
				if geo.Dist(sh.Pts[i].Pt, p) <= r {
					out = append(out, i)
				}
			}
		}
	}
	return out
}

func (sh *Sheds) snap(g *walkshed.Graph, i int) (walkshed.Snap, bool) {
	if s, ok := sh.snaps[i]; ok {
		return s, s.Edge >= 0
	}
	s, ok := g.Nearest(sh.Pts[i].Pt, maxSnap)
	if !ok {
		s.Edge = -1
	}
	sh.snaps[i] = s
	return s, ok
}

// NewSheds searches the street graph from each station's entrances. Stations whose
// entrances are all off the graph get none, and the report lists them.
func NewSheds(reg *Registry, g *walkshed.Graph, blocks []census.Block, walk float64) (*Sheds, []string) {
	sh := &Sheds{reach: make([][]reach, len(reg.St)), walk: walk, grid: map[[2]int32][]int{}, snaps: map[int]walkshed.Snap{}}
	for _, b := range blocks {
		for _, p := range b.Points() {
			if p.Pop == 0 && p.Jobs == 0 {
				continue
			}
			sh.grid[cellKey(p.Pt)] = append(sh.grid[cellKey(p.Pt)], len(sh.Pts))
			sh.Pts = append(sh.Pts, p)
		}
	}
	var off []string
	for _, st := range reg.St {
		var src []walkshed.Snap
		for _, a := range st.Access {
			if s, ok := g.Nearest(a, maxSnap); ok {
				src = append(src, s)
			}
		}
		if len(src) == 0 {
			off = append(off, st.Name)
			continue
		}
		res := g.Search(src, walk)
		seen := map[int]bool{}
		for _, a := range st.Access {
			for _, i := range sh.near(a, walk) {
				if seen[i] {
					continue
				}
				seen[i] = true
				s, ok := sh.snap(g, i)
				if !ok {
					continue
				}
				if d := res.DistAt(s) + s.Off; d <= walk {
					sh.reach[st.ID] = append(sh.reach[st.ID], reach{i, d})
				}
			}
		}
	}
	return sh, off
}

// Catch is one scenario's catchments: every people point goes to the open station it
// reaches soonest, on foot or by bus, so a resident counts once however many stations
// are in reach.
type Catch struct {
	Pop, Jobs             []float64 // by station ID
	Acc, Egr              []float64 // people-weighted mean access, s: residents to, jobs from the station
	PopServed, JobsServed float64
	PopBus, JobsBus       float64 // of those, reaching their station by bus
	// PopMin[s][k] is the residents of s whose access takes k to k+1 minutes;
	// JobsCum[s][k] the jobs of s whose egress takes under k+1 minutes. Pair counts use
	// these, not the means: one long bus access must not push a station's walkers over
	// a threshold.
	PopMin, JobsCum [][]float64
}

func (sh *Sheds) Assign(used []bool, speed float64) *Catch {
	n := len(used)
	c := &Catch{Pop: make([]float64, n), Jobs: make([]float64, n), Acc: make([]float64, n), Egr: make([]float64, n)}
	best := make([]float64, len(sh.Pts))
	who := make([]int, len(sh.Pts))
	byBus := make([]bool, len(sh.Pts))
	for i := range best {
		best[i], who[i] = math.Inf(1), -1
	}
	take := func(rs [][]reach, bus bool) {
		for id, list := range rs {
			if !used[id] {
				continue
			}
			for _, r := range list {
				if r.d < best[r.pt] || (r.d == best[r.pt] && id < who[r.pt]) {
					best[r.pt], who[r.pt], byBus[r.pt] = r.d, id, bus
				}
			}
		}
	}
	take(sh.reach, false)
	if sh.bus != nil {
		take(sh.bus, true)
	}
	maxMin := 0
	for i := range sh.Pts {
		if who[i] >= 0 {
			maxMin = max(maxMin, int(best[i]/speed/60))
		}
	}
	c.PopMin, c.JobsCum = make([][]float64, n), make([][]float64, n)
	for s := range n {
		c.PopMin[s], c.JobsCum[s] = make([]float64, maxMin+1), make([]float64, maxMin+1)
	}
	for i, p := range sh.Pts {
		s := who[i]
		if s < 0 {
			continue
		}
		t := best[i] / speed
		c.PopMin[s][int(t/60)] += float64(p.Pop)
		c.JobsCum[s][int(t/60)] += float64(p.Jobs)
		c.Pop[s] += float64(p.Pop)
		c.Jobs[s] += float64(p.Jobs)
		c.Acc[s] += float64(p.Pop) * t
		c.Egr[s] += float64(p.Jobs) * t
		c.PopServed += float64(p.Pop)
		c.JobsServed += float64(p.Jobs)
		if byBus[i] {
			c.PopBus += float64(p.Pop)
			c.JobsBus += float64(p.Jobs)
		}
	}
	for s := range n {
		for k := 1; k <= maxMin; k++ {
			c.JobsCum[s][k] += c.JobsCum[s][k-1]
		}
		if c.Pop[s] > 0 {
			c.Acc[s] /= c.Pop[s]
		}
		if c.Jobs[s] > 0 {
			c.Egr[s] /= c.Jobs[s]
		}
	}
	return c
}

// PairsWithin is Σ residents of s × jobs of t whose door-to-door time, walking or
// riding the bus in and out plus ride (s), is within th minutes. Access minutes are
// taken at the middle of their minute.
func (c *Catch) PairsWithin(s, t int, ride, th float64) float64 {
	left := th - ride/60 // minutes left for access + egress
	if left < 0 {
		return 0
	}
	var sum float64
	jc := c.JobsCum[t]
	for k, pop := range c.PopMin[s] {
		if pop == 0 {
			continue
		}
		e := left - (float64(k) + 0.5) // egress allowed
		if e < 0.5 {
			break
		}
		// jobs with egress midpoint ≤ e: minutes k' with k'+0.5 ≤ e
		kk := min(int(e-0.5), len(jc)-1)
		sum += pop * jc[kk]
	}
	return sum
}
