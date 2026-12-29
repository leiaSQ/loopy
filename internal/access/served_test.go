package access

import (
	"context"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
)

// TestServedMirrorsRun counts every resident-place pair from both ends, with stations
// (time to the platform and to change), dwells and a window the step does not divide.
func TestServedMirrorsRun(t *testing.T) {
	g := street(20)
	p := DefaultParams
	for seed := range uint64(20) {
		rng := rand.New(rand.NewPCG(seed, 2))
		xs := make([]float64, 25)
		for i := range xs {
			xs[i] = float64(rng.IntN(2000)) * 10
		}
		var trips []Trip
		for range 80 {
			tr := Trip{Route: []string{"A", "B"}[rng.IntN(2)]}
			at := int32(7*3600 + rng.IntN(3*3600))
			for range 2 + rng.IntN(6) {
				dep := at + int32(rng.IntN(60))
				tr.Calls = append(tr.Calls, Call{int32(rng.IntN(len(xs))), at, dep})
				at = dep + int32(rng.IntN(600))
			}
			trips = append(trips, tr)
		}
		net := network(xs, trips)
		for i := range net.Stops {
			if i%4 == 0 {
				net.Stops[i].Extra, net.Stops[i].Change = p.StationExtra, p.StationChange
			}
		}
		var people []Origin
		for range 40 {
			people = append(people, Origin{geo.XY{X: float64(rng.IntN(2000)) * 10}, float64(1 + rng.IntN(50)), "110010000000000"})
		}
		var places []Dest
		for range 30 {
			places = append(places, Dest{Pt: geo.XY{X: float64(rng.IntN(2000)) * 10}, Kind: Jobs, N: float64(1 + rng.IntN(9))})
		}
		win := []Window{{"am", day, 7 * 3600, 8*3600 + 100}, {"later", day, 8 * 3600, 9 * 3600}}
		base := net.Days[day.Format(time.DateOnly)]
		scen := []Scenario{{Name: "base"}, {Name: "A", Routes: []string{"A"}, Days: map[string]*Day{day.Format(time.DateOnly): Shift(base, "A", 200)}}}
		there, err := Run(context.Background(), net, g, people, places, win, scen, p, quiet)
		if err != nil {
			t.Fatal(err)
		}
		back, err := Served(context.Background(), net, g, people, places, win, scen, p, quiet)
		if err != nil {
			t.Fatal(err)
		}
		for s := range scen {
			for w := range win {
				var a, b float64
				for i := range people {
					a += people[i].Pop * float64(there.N[s][w][i][Jobs])
				}
				for j := range places {
					b += places[j].N * float64(back.N[s][w][j][Residents])
				}
				if a == 0 || math.Abs(a-b) > 1e-5*a {
					t.Errorf("seed %d scenario %d window %d: %v pairs from home, %v from the places", seed, s, w, a, b)
				}
			}
		}
	}
}
