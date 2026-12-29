package access

import (
	"context"
	"math"
	"math/rand/v2"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
)

// TestShedMatchesRun: with one departure the shed's places are the ones Run counts, and
// a junction's time agrees with a destination standing on it.
func TestShedMatchesRun(t *testing.T) {
	g := street(20)
	p := DefaultParams
	node := map[geo.XY]int{}
	for i, x := range g.Nodes {
		node[x] = i
	}
	reached := 0
	for seed := range uint64(30) {
		rng := rand.New(rand.NewPCG(seed, 3))
		xs := make([]float64, 25)
		for i := range xs {
			xs[i] = float64(rng.IntN(2000)) * 10
		}
		var trips []Trip
		for range 80 {
			tr := Trip{Route: "A"}
			at := int32(7*3600 + rng.IntN(2*3600))
			for range 2 + rng.IntN(6) {
				tr.Calls = append(tr.Calls, Call{int32(rng.IntN(len(xs))), at, at})
				at += 20 + int32(rng.IntN(600))
			}
			trips = append(trips, tr)
		}
		net := network(xs, trips)
		for i := range net.Stops {
			if i%4 == 0 {
				net.Stops[i].Extra, net.Stops[i].Change = p.StationExtra, p.StationChange
			}
		}
		var dests []Dest
		for range 60 {
			dests = append(dests, Dest{Pt: geo.XY{X: float64(rng.IntN(200)) * 100}, Kind: Jobs, N: float64(1 + rng.IntN(9))})
		}
		pin := geo.XY{X: float64(rng.IntN(20000))}
		win := Window{"one", day, 7*3600 + 600, 7*3600 + 601}
		scen := []Scenario{{Name: "base"}, {Name: "A", Routes: []string{"A"}, Days: map[string]*Day{day.Format(time.DateOnly): Shift(net.Days[day.Format(time.DateOnly)], "A", 200)}}}
		res, err := Run(context.Background(), net, g, []Origin{{pin, 1, "110010000000000"}}, dests, []Window{win}, scen, p, quiet)
		if err != nil {
			t.Fatal(err)
		}
		sheds, err := Sheds(context.Background(), net, g, pin, dests, win, scen, p)
		if err != nil {
			t.Fatal(err)
		}
		for s := range scen {
			got := 0.0
			for i, d := range dests {
				at := sheds[s].Dests[i]
				if at != Never {
					got += d.N
					reached++
				}
				if n := sheds[s].Nodes[node[d.Pt]]; n != at && (n == Never || at == Never || max(n-at, at-n) > 1) {
					t.Errorf("seed %d: place %d at %v s, its junction at %v s", seed, i, at, n)
				}
			}
			if want := float64(res.N[s][0][0][Jobs]); math.Abs(got-want) > 1e-3 {
				t.Errorf("seed %d scenario %d: shed holds %v, Run counts %v", seed, s, got, want)
			}
		}
	}
	if reached < 500 {
		t.Errorf("only %d places reached; the test shows little", reached)
	}
}

// Of three departures two reach the place, so it is in the shed at the slower of the two.
func TestShedTakesHalfTheDepartures(t *testing.T) {
	net := network([]float64{0, 10000}, []Trip{{Route: "A", Calls: []Call{{0, 29400, 29400}, {1, 30600, 30600}}}})
	p := DefaultParams
	p.Step = 600
	win := Window{"am", day, 28200, 30000} // 07:50, 08:00, 08:10 for a bus at 08:10
	sheds, err := Sheds(context.Background(), net, street(11), geo.XY{}, []Dest{{Pt: geo.XY{X: 10000}}}, win, []Scenario{{}}, p)
	if err != nil {
		t.Fatal(err)
	}
	if got := sheds[0].Dests[0]; got != 1800 {
		t.Errorf("reached in %d s, want 1800: 1200, 1800 and 2400 by departure", got)
	}
}

func TestDivert(t *testing.T) {
	trip := func(r string, dir int, at int32) Trip {
		return Trip{Route: r, Dir: dir, Calls: []Call{{0, at, at}, {1, at + 100, at + 110}, {2, at + 200, at + 200}, {3, at + 300, at + 320}, {4, at + 400, at + 400}}}
	}
	d := &Day{Date: day, Trips: []Trip{trip("A", 0, 1000), trip("A", 1, 1000), trip("B", 0, 1000)}}
	det := Detour{Route: "A", Leave: 1, Rejoin: 3, Stops: []int32{7, 8}, At: []float64{1000, 2000}, Len: 3000,
		Speed: func(time.Weekday, int32) float64 { return 10 }}
	out, st := Divert(d, []Detour{det})
	want := []Call{{0, 1000, 1000}, {1, 1100, 1110}, {7, 1210, 1210}, {8, 1310, 1310}, {3, 1410, 1430}, {4, 1510, 1510}}
	if got := out.Trips[0].Calls; len(got) != len(want) {
		t.Fatalf("calls %v, want %v", got, want)
	} else {
		for i := range want {
			if got[i] != want[i] {
				t.Errorf("call %d: %v, want %v", i, got[i], want[i])
			}
		}
	}
	if st.Trips != 1 || math.Abs(st.AddedHrs-110.0/3600) > 1e-9 {
		t.Errorf("stats %+v, want 1 trip and 110 s", st)
	}
	if d.Trips[0].Calls[3].Arr != 1300 || len(out.Trips[1].Calls) != 5 || len(out.Trips[2].Calls) != 5 {
		t.Error("changed a trip it should not have")
	}
	// A budget short by some hours runs fewer trips; one topped up runs more.
	var many Day
	for i := range int32(20) {
		many.Trips = append(many.Trips, trip("A", 0, 1000+600*i))
	}
	h := 20 * 400.0 / 3600
	for _, c := range []struct{ extra, want float64 }{{0, 20}, {-h / 2, 10}, {h / 2, 30}} {
		if got, _ := Reinvest(&many, &many, []string{"A"}, map[string]float64{"A": c.extra}); math.Abs(float64(len(got.Trips))-c.want) > 1 {
			t.Errorf("extra %.1f h: %d trips, want about %v", c.extra, len(got.Trips), c.want)
		}
	}
}
