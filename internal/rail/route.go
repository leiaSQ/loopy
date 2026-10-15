package rail

import (
	"container/heap"
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Times is a network's station-to-station travel time: from walking into the origin
// station to stepping off at the destination. It counts the first wait (half the
// headway), riding, and per transfer the next wait, the penalty and the walk between
// platforms. Unreachable or unserved pairs are +Inf.
type Times struct {
	Sec       [][]float64 // [origin ID][destination ID]
	Transfers [][]int8
}

type edge struct {
	to   int
	cost float64
	xfer bool
}

// Route computes Times for every pair of stations the network serves.
func (n *Net) Route(p Params, nst int) *Times {
	type plat struct {
		sv, i int
		st    *Station
		pos   geo.XY
		wait  float64 // s
	}
	var plats []plat
	base := make([]int, len(n.Svcs))
	atStation := map[int][]int{}
	for k, sv := range n.Svcs {
		base[k] = len(plats)
		for i, s := range sv.Stops {
			atStation[s.ID] = append(atStation[s.ID], len(plats))
			plats = append(plats, plat{k, i, s, sv.Pos[i], sv.Head[i] * 60 / 2})
		}
	}
	adj := make([][]edge, len(plats))
	link := func(a, b int, c float64, x bool) { adj[a] = append(adj[a], edge{b, c, x}) }
	for k, sv := range n.Svcs {
		for i, r := range sv.Run {
			a, b := base[k]+i, base[k]+(i+1)%len(sv.Stops)
			link(a, b, r, false)
			link(b, a, r, false)
		}
	}
	walk := func(d float64) float64 { return d / p.WalkSpeed }
	pen := p.TransferPenalty * 60
	for _, ps := range atStation {
		for _, a := range ps {
			for _, b := range ps {
				if plats[a].sv != plats[b].sv {
					link(a, b, walk(geo.Dist(plats[a].pos, plats[b].pos))+plats[b].wait+pen, true)
				}
			}
		}
	}
	// Out-of-station transfers between stations a short walk apart.
	var used []*Station
	for _, ps := range atStation {
		used = append(used, plats[ps[0]].st)
	}
	slices.SortFunc(used, func(a, b *Station) int { return a.ID - b.ID })
	type near struct {
		to *Station
		d  float64
	}
	walkTo := map[int][]near{} // for finishing a trip on foot at a neighbouring station
	for _, s := range used {
		for _, t := range used {
			if s == t {
				continue
			}
			d := geo.Dist(s.Pt, t.Pt)
			if d > p.TransferWalk {
				continue
			}
			walkTo[s.ID] = append(walkTo[s.ID], near{t, d})
			for _, a := range atStation[s.ID] {
				for _, b := range atStation[t.ID] {
					link(a, b, walk(d*p.Detour)+plats[b].wait+pen, true)
				}
			}
		}
	}

	T := &Times{Sec: make([][]float64, nst), Transfers: make([][]int8, nst)}
	dist := make([]float64, len(plats))
	xf := make([]int8, len(plats))
	for o := range nst {
		T.Sec[o] = make([]float64, nst)
		T.Transfers[o] = make([]int8, nst)
		for d := range nst {
			T.Sec[o][d] = math.Inf(1)
		}
		starts := atStation[o]
		if len(starts) == 0 {
			continue
		}
		for i := range dist {
			dist[i] = math.Inf(1)
		}
		pq := &pqueue{}
		for _, a := range starts {
			dist[a], xf[a] = plats[a].wait, 0
			heap.Push(pq, pitem{a, dist[a]})
		}
		for pq.Len() > 0 {
			it := heap.Pop(pq).(pitem)
			if it.d > dist[it.n] {
				continue
			}
			for _, e := range adj[it.n] {
				nd := it.d + e.cost
				if nd < dist[e.to] {
					dist[e.to] = nd
					xf[e.to] = xf[it.n]
					if e.xfer {
						xf[e.to]++
					}
					heap.Push(pq, pitem{e.to, nd})
				}
			}
		}
		for i, pl := range plats {
			if d := pl.st.ID; dist[i] < T.Sec[o][d] {
				T.Sec[o][d], T.Transfers[o][d] = dist[i], xf[i]
			}
		}
		// Stepping off at a station and walking to its neighbour needs no wait.
		for _, s := range used {
			for _, w := range walkTo[s.ID] {
				if t := T.Sec[o][s.ID] + walk(w.d*p.Detour); t < T.Sec[o][w.to.ID] {
					T.Sec[o][w.to.ID], T.Transfers[o][w.to.ID] = t, T.Transfers[o][s.ID]
				}
			}
		}
		T.Sec[o][o] = 0
	}
	return T
}

type pitem struct {
	n int
	d float64
}
type pqueue []pitem

func (q pqueue) Len() int           { return len(q) }
func (q pqueue) Less(i, j int) bool { return q[i].d < q[j].d }
func (q pqueue) Swap(i, j int)      { q[i], q[j] = q[j], q[i] }
func (q *pqueue) Push(x any)        { *q = append(*q, x.(pitem)) }
func (q *pqueue) Pop() any          { o := *q; it := o[len(o)-1]; *q = o[:len(o)-1]; return it }
