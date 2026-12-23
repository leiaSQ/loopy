package access

import (
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/geo"
)

// Counties are the jurisdictions of the region the average resident is taken over: the
// ones the corrected people layer covers, by county FIPS.
var Counties = []struct{ FIPS, Name string }{
	{"11001", "District of Columbia"},
	{"24031", "Montgomery"},
	{"24033", "Prince George's"},
	{"51013", "Arlington"},
	{"51510", "Alexandria"},
	{"51059", "Fairfax County"},
	{"51600", "Fairfax City"},
	{"51610", "Falls Church"},
	{"51107", "Loudoun"},
}

func inRegion(geoid string) bool {
	return slices.ContainsFunc(Counties, func(c struct{ FIPS, Name string }) bool { return geoid[:5] == c.FIPS })
}

// People turns blocks into origins (residents of the region) and job destinations
// (everywhere the blocks cover). A block split over its buildings is regrouped into
// squares of cell metres, each standing at the building nearest its people's centre, so
// a door is at most a minute or so from where it is counted.
func People(blocks []census.Block, cell float64) (origins []Origin, jobs []Dest) {
	type sum struct{ x, y, n float64 }
	group := func(b *census.Block, n func(census.SubPoint) int, add func(geo.XY, float64)) {
		pts := b.Points()
		cells := map[[2]int32]*sum{}
		var keys [][2]int32
		key := func(p geo.XY) [2]int32 {
			return [2]int32{int32(math.Floor(p.X / cell)), int32(math.Floor(p.Y / cell))}
		}
		for _, p := range pts {
			k := float64(n(p))
			if k <= 0 {
				continue
			}
			c := cells[key(p.Pt)]
			if c == nil {
				c = &sum{}
				cells[key(p.Pt)] = c
				keys = append(keys, key(p.Pt))
			}
			c.x += k * p.Pt.X
			c.y += k * p.Pt.Y
			c.n += k
		}
		for _, k := range keys {
			c := cells[k]
			mid := geo.XY{X: c.x / c.n, Y: c.y / c.n}
			var at geo.XY
			best := math.Inf(1)
			for _, p := range pts {
				if n(p) > 0 && key(p.Pt) == k {
					if d := geo.Dist(p.Pt, mid); d < best {
						at, best = p.Pt, d
					}
				}
			}
			add(at, c.n)
		}
	}
	for i := range blocks {
		b := &blocks[i]
		if inRegion(b.GEOID) {
			group(b, func(p census.SubPoint) int { return p.Pop }, func(p geo.XY, n float64) {
				origins = append(origins, Origin{p, n, b.GEOID})
			})
		}
		group(b, func(p census.SubPoint) int { return p.Jobs }, func(p geo.XY, n float64) {
			jobs = append(jobs, Dest{Pt: p, Kind: Jobs, N: n})
		})
	}
	return origins, jobs
}
