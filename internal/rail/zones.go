package rail

import (
	"math"

	"runtime"
	"sync"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Zones count station pairs the way riders choose them: from home, any station they
// can walk or take one bus to; to work, any station they can leave on foot or by one
// bus. Every origin-destination pair takes its quickest combination, so a trip can
// board on one line and alight wherever its last bus is shortest. People are grouped
// by cell and quickest station so the count stays tractable; a zone's time to a
// station is the mean over the people in it who reach that station.
type Zones struct {
	Pop, Jobs []float64
	At        []geo.XY // each zone's cell centre
	pop, jobs [][]zopt // per zone, every station reachable (all scenarios' stations)
}

type zopt struct {
	st    int
	t     float64 // s, people-weighted mean access (or egress)
	share float64 // of the zone's residents (or jobs) who reach the station at all
}

// ZoneCell is the cell size: small against a walkshed, large enough to keep the
// zone-pair loop to seconds.
const ZoneCell = 400.0

// minShare: a station counts for a zone when at least this share of its people reach it.
const minShare = 0.5

// Zones builds the zones from the walksheds and feeder searches. speed turns walking
// metres (and the bus searches' equivalent metres) into seconds.
func (sh *Sheds) Zones(speed float64) *Zones {
	if sh.zones != nil {
		return sh.zones
	}
	best := make([]map[int]float64, len(sh.Pts))
	add := func(rs [][]reach) {
		for st, list := range rs {
			for _, r := range list {
				if best[r.pt] == nil {
					best[r.pt] = map[int]float64{}
				}
				if old, ok := best[r.pt][st]; !ok || r.d < old {
					best[r.pt][st] = r.d
				}
			}
		}
	}
	add(sh.reach)
	if sh.bus != nil {
		add(sh.bus)
	}
	type acc struct{ pw, pt, jw, jt float64 }
	// A zone is a cell's people who share their quickest station: they reach the same
	// stations at similar times, which a whole cell straddling a walkshed edge does not.
	idx := map[[3]int32]int{}
	var cells []map[int]*acc
	z := &Zones{}
	for i, p := range sh.Pts {
		if best[i] == nil {
			continue
		}
		first, fd := -1, math.Inf(1)
		for st, d := range best[i] {
			if d < fd || (d == fd && st < first) {
				first, fd = st, d
			}
		}
		k := [3]int32{int32(math.Floor(p.Pt.X / ZoneCell)), int32(math.Floor(p.Pt.Y / ZoneCell)), int32(first)}
		c, ok := idx[k]
		if !ok {
			c = len(cells)
			idx[k] = c
			cells = append(cells, map[int]*acc{})
			z.Pop = append(z.Pop, 0)
			z.Jobs = append(z.Jobs, 0)
			z.At = append(z.At, geo.XY{X: (float64(k[0]) + 0.5) * ZoneCell, Y: (float64(k[1]) + 0.5) * ZoneCell})
		}
		z.Pop[c] += float64(p.Pop)
		z.Jobs[c] += float64(p.Jobs)
		for st, d := range best[i] {
			a := cells[c][st]
			if a == nil {
				a = &acc{}
				cells[c][st] = a
			}
			t := d / speed
			a.pw += float64(p.Pop)
			a.pt += float64(p.Pop) * t
			a.jw += float64(p.Jobs)
			a.jt += float64(p.Jobs) * t
		}
	}
	z.pop, z.jobs = make([][]zopt, len(cells)), make([][]zopt, len(cells))
	for c, m := range cells {
		for st, a := range m {
			if a.pw > 0 {
				z.pop[c] = append(z.pop[c], zopt{st, a.pt / a.pw, a.pw / z.Pop[c]})
			}
			if a.jw > 0 {
				z.jobs[c] = append(z.jobs[c], zopt{st, a.jt / a.jw, a.jw / z.Jobs[c]})
			}
		}
	}
	sh.zones = z
	return z
}

// Pairs counts residents × jobs over zone pairs whose quickest door-to-door trip by
// rail is within each threshold (minutes), and the share of the headline pairs that
// need no rail transfer. A trip whose best plan boards and alights at the same station
// is not a rail trip and is left out.
func (z *Zones) Pairs(n *Net, T *Times, thresholds []float64, headline float64) ([]float64, float64) {
	open := func(opts []zopt) []zopt {
		var out []zopt
		for _, o := range opts {
			if n.Used[o.st] && o.share >= minShare {
				out = append(out, o)
			}
		}
		return out
	}
	nz := len(z.Pop)
	orig, dest := make([][]zopt, nz), make([][]zopt, nz)
	for c := range nz {
		if z.Pop[c] > 0 {
			orig[c] = open(z.pop[c])
		}
		if z.Jobs[c] > 0 {
			dest[c] = open(z.jobs[c])
		}
	}
	var used []int
	for id, u := range n.Used {
		if u {
			used = append(used, id)
		}
	}
	maxTh := 0.0
	for _, th := range thresholds {
		maxTh = math.Max(maxTh, th*60)
	}
	type result struct {
		pairs     []float64
		head, one float64
	}
	work := make(chan int, 256)
	out := make(chan result)
	workers := runtime.GOMAXPROCS(0)
	var wg sync.WaitGroup
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res := result{pairs: make([]float64, len(thresholds))}
			nst := len(n.Used)
			A := make([]float64, nst)
			X := make([]int8, nst)
			S := make([]int, nst)
			for o := range work {
				for _, t := range used {
					A[t] = math.Inf(1)
				}
				for _, op := range orig[o] {
					row, xr := T.Sec[op.st], T.Transfers[op.st]
					for _, t := range used {
						if v := op.t + row[t]; v < A[t] {
							A[t], X[t], S[t] = v, xr[t], op.st
						}
					}
				}
				for d := range nz {
					if d == o || len(dest[d]) == 0 {
						continue
					}
					best, bx, same := math.Inf(1), int8(0), false
					for _, e := range dest[d] {
						if v := A[e.st] + e.t; v < best {
							best, bx, same = v, X[e.st], S[e.st] == e.st
						}
					}
					if same || best > maxTh {
						continue
					}
					w := z.Pop[o] * z.Jobs[d]
					for i, th := range thresholds {
						if best <= th*60 {
							res.pairs[i] += w
						}
					}
					if best <= headline*60 {
						res.head += w
						if bx == 0 {
							res.one += w
						}
					}
				}
			}
			out <- res
		}()
	}
	go func() {
		for o := range nz {
			if len(orig[o]) > 0 {
				work <- o
			}
		}
		close(work)
		wg.Wait()
		close(out)
	}()
	pairs := make([]float64, len(thresholds))
	var head, one float64
	for r := range out {
		for i, v := range r.pairs {
			pairs[i] += v
		}
		head += r.head
		one += r.one
	}
	if head == 0 {
		return pairs, 0
	}
	return pairs, one / head
}

// Reach is, for every zone, the jobs reachable by rail within th minutes (the same
// rules as Pairs). Pairs at the headline = Σ Pop × Reach; with residents and jobs
// scaled by growth, a year's pairs are a weighted sum of the same vector.
func (z *Zones) Reach(n *Net, T *Times, th float64) []float64 {
	nz := len(z.Pop)
	out := make([]float64, nz)
	open := func(opts []zopt) []zopt {
		var o []zopt
		for _, x := range opts {
			if n.Used[x.st] && x.share >= minShare {
				o = append(o, x)
			}
		}
		return o
	}
	dest := make([][]zopt, nz)
	for c := range nz {
		if z.Jobs[c] > 0 {
			dest[c] = open(z.jobs[c])
		}
	}
	var used []int
	for id, u := range n.Used {
		if u {
			used = append(used, id)
		}
	}
	limit := th * 60
	work := make(chan int, 256)
	var wg sync.WaitGroup
	for range runtime.GOMAXPROCS(0) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			nst := len(n.Used)
			A := make([]float64, nst)
			S := make([]int, nst)
			for o := range work {
				orig := open(z.pop[o])
				for _, t := range used {
					A[t] = math.Inf(1)
				}
				for _, op := range orig {
					row := T.Sec[op.st]
					for _, t := range used {
						if v := op.t + row[t]; v < A[t] {
							A[t], S[t] = v, op.st
						}
					}
				}
				var j float64
				for d := range nz {
					if d == o || len(dest[d]) == 0 {
						continue
					}
					best, same := math.Inf(1), false
					for _, e := range dest[d] {
						if v := A[e.st] + e.t; v < best {
							best, same = v, S[e.st] == e.st
						}
					}
					if !same && best <= limit {
						j += z.Jobs[d]
					}
				}
				out[o] = j
			}
		}()
	}
	for o := range nz {
		if z.Pop[o] > 0 {
			work <- o
		}
	}
	close(work)
	wg.Wait()
	return out
}
