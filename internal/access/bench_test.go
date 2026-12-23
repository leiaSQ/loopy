package access

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// BenchmarkRun is a made-up metro on a street grid: 160 lines, 6-20 min headways.
func BenchmarkRun(b *testing.B) {
	const nx, ny = 160, 160 // junctions 200 m apart
	net := &osm.Network{}
	id := func(x, y int) int64 { return int64(y*nx + x) }
	for y := range ny {
		h := osm.Way{ID: int64(y), Walk: true}
		for x := range nx {
			h.Nodes = append(h.Nodes, id(x, y))
			h.Pts = append(h.Pts, geo.XY{X: float64(x) * 200, Y: float64(y) * 200})
		}
		net.Ways = append(net.Ways, h)
	}
	for x := range nx {
		v := osm.Way{ID: int64(1000 + x), Walk: true}
		for y := range ny {
			v.Nodes = append(v.Nodes, id(x, y))
			v.Pts = append(v.Pts, geo.XY{X: float64(x) * 200, Y: float64(y) * 200})
		}
		net.Ways = append(net.Ways, v)
	}
	rng := rand.New(rand.NewPCG(1, 1))
	tt := NewNetwork()
	at := map[[2]int]int32{}
	stop := func(x, y int) int32 {
		k := [2]int{x, y}
		if s, ok := at[k]; ok {
			return s
		}
		at[k] = int32(len(tt.Stops))
		tt.Stops = append(tt.Stops, Stop{Pts: []geo.XY{{X: float64(x) * 200, Y: float64(y) * 200}}, Change: 60})
		return at[k]
	}
	var trips []Trip
	for l := range 160 {
		fix, head, off := (l/2)*2, int32(360+rng.IntN(840)), int32(rng.IntN(600))
		for dir := range 2 {
			for s := 6*3600 + off; s < 10*3600; s += head {
				t := Trip{Route: string(rune('A' + l)), Dir: dir}
				for i := range nx {
					p := i
					if dir == 1 {
						p = nx - 1 - i
					}
					x, y := p, fix
					if l%2 == 1 {
						x, y = fix, p
					}
					t.Calls = append(t.Calls, Call{stop(x, y), s + int32(i)*45, s + int32(i)*45})
				}
				trips = append(trips, t)
			}
		}
	}
	tt.Days[day.Format(time.DateOnly)] = &Day{Date: day, Trips: trips}
	var origins []Origin
	var dests []Dest
	for range 300 {
		origins = append(origins, Origin{geo.XY{X: rng.Float64() * 31000, Y: rng.Float64() * 31000}, 1, "110010000000000"})
	}
	for range 20000 {
		dests = append(dests, Dest{Pt: geo.XY{X: rng.Float64() * 31000, Y: rng.Float64() * 31000}, N: 1})
	}
	g := walkshed.Build(net)
	b.ResetTimer()
	for range b.N {
		if _, err := Run(context.Background(), tt, g, origins, dests, []Window{{"am", day, 7 * 3600, 9 * 3600}}, []Scenario{{Name: "base"}}, DefaultParams, quiet); err != nil {
			b.Fatal(err)
		}
	}
}
