package access

import (
	"context"
	"math"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

var day = time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)

func quiet(string, ...any) {}

// street is one straight walkable street along y=0 with a junction every 100 m.
func street(km int) *walkshed.Graph {
	w := osm.Way{ID: 1, Walk: true}
	n := &osm.Network{}
	for i := range km*10 + 1 {
		w.Nodes = append(w.Nodes, int64(i))
		w.Pts = append(w.Pts, geo.XY{X: float64(i) * 100})
		n.Ways = append(n.Ways, osm.Way{ID: int64(100 + i), Walk: true, Nodes: []int64{int64(i), int64(100000 + i)}, Pts: []geo.XY{{X: float64(i) * 100}, {X: float64(i) * 100, Y: 10}}})
	}
	n.Ways = append(n.Ways, w)
	return walkshed.Build(n)
}

func network(xs []float64, trips []Trip) *Network {
	n := NewNetwork()
	for _, x := range xs {
		n.Stops = append(n.Stops, Stop{Pts: []geo.XY{{X: x}}, Change: 60})
	}
	n.Days[day.Format(time.DateOnly)] = &Day{Date: day, Trips: trips}
	return n
}

// One bus from x=0 to x=10 km at 08:10, 20 minutes: a job at the far stop is reached
// within 60 minutes only by departures from 07:30.
func TestRunByHand(t *testing.T) {
	net := network([]float64{0, 10000}, []Trip{{Route: "A", Calls: []Call{{0, 29400, 29400}, {1, 30600, 30600}}}})
	p := DefaultParams
	p.Step = 60
	win := []Window{{"am", day, 7 * 3600, 9 * 3600}}
	dests := []Dest{{Pt: geo.XY{X: 10000}, Kind: Jobs, N: 100}, {Pt: geo.XY{X: 400}, Kind: Schools, N: 1}, {Pt: geo.XY{X: 3200}, Kind: Hospitals, N: 1}}
	res, err := Run(context.Background(), net, street(11), []Origin{{Pt: geo.XY{}, Pop: 1, Block: "110010000000000"}}, dests, win, []Scenario{{Name: "base"}}, p, quiet)
	if err != nil {
		t.Fatal(err)
	}
	got := res.N[0][0][0]
	// Departures at 07:30..08:10 (41 of 120) make it.
	want := Counts{Jobs: 100 * 41 / 120.0, Schools: 1, Hospitals: 1}
	for k := range want {
		if math.Abs(float64(got[k]-want[k])) > 1e-4 {
			t.Errorf("%s: got %v, want %v", Kinds[k], got[k], want[k])
		}
	}
}

// TestRunAgainstBruteForce compares the scan with a plain relax-until-stable search that
// treats each departure on its own, on random timetables with transfers.
func TestRunAgainstBruteForce(t *testing.T) {
	g := street(20)
	p := DefaultParams
	reused := 0.0
	for seed := range uint64(30) {
		rng := rand.New(rand.NewPCG(seed, 1))
		p.MaxWalk = DefaultParams.MaxWalk
		if seed%2 == 0 {
			p.MaxWalk = 800 // short enough that some scenarios are out of reach and reused
		}
		xs := make([]float64, 25)
		for i := range xs {
			xs[i] = float64(rng.IntN(2000)) * 10
		}
		var trips []Trip
		for range 80 {
			tr := Trip{Route: []string{"A", "B", "C"}[rng.IntN(3)]}
			at := int32(7*3600 + rng.IntN(2*3600))
			for range 2 + rng.IntN(6) {
				tr.Calls = append(tr.Calls, Call{int32(rng.IntN(len(xs))), at, at + int32(rng.IntN(2)*20)})
				at += 20 + int32(rng.IntN(600))
			}
			trips = append(trips, tr)
		}
		net := network(xs, trips)
		var dests []Dest
		for range 40 {
			dests = append(dests, Dest{Pt: geo.XY{X: float64(rng.IntN(20000))}, Kind: rng.IntN(NKinds), N: float64(1 + rng.IntN(9))})
		}
		var origins []Origin
		for range 25 {
			origins = append(origins, Origin{geo.XY{X: float64(rng.IntN(6000))}, float64(1 + rng.IntN(50)), "110010000000000"})
		}
		win := Window{"am", day, 7 * 3600, 8 * 3600}
		// Scenarios re-time each route a little or a lot, or drop some of its trips, so
		// the shortcut that reuses the base's results is checked too.
		key := day.Format(time.DateOnly)
		scen := []Scenario{{Name: "base"}}
		for _, r := range []string{"A", "B", "C"} {
			for _, by := range []int32{-300, -30, 40, 0} {
				alt := &Day{Date: day}
				for i, tr := range trips {
					if tr.Route == r {
						if by == 0 && i%3 > 0 {
							continue
						}
						tr.Calls = slices.Clone(tr.Calls)
						for j := range tr.Calls {
							tr.Calls[j].Arr += by
							tr.Calls[j].Dep += by
						}
					}
					alt.Trips = append(alt.Trips, tr)
				}
				scen = append(scen, Scenario{Name: r, Days: map[string]*Day{key: alt}, Routes: []string{r}})
			}
		}
		res, err := Run(context.Background(), net, g, origins, dests, []Window{win}, scen, p, quiet)
		if err != nil {
			t.Fatal(err)
		}
		reused += res.Reused / 30
		back, err := Served(context.Background(), net, g, origins, dests, []Window{win}, scen, p, quiet)
		if err != nil {
			t.Fatal(err)
		}
		for s := range scen {
			d := scen[s].Days[key]
			if d == nil {
				d = net.Days[key]
			}
			reach := make([][]float64, len(origins)) // [origin][place]
			for i, o := range origins {
				reach[i] = brute(xs, d.Trips, dests, o.Pt.X, win, p)
			}
			for j := range dests {
				want := 0.0
				for i, o := range origins {
					want += o.Pop * reach[i][j]
				}
				if got := float64(back.N[s][0][j][Residents]); math.Abs(got-want) > 1e-3 {
					t.Fatalf("seed %d scenario %d place %d: %v residents reach it, want %v", seed, s, j, got, want)
				}
			}
			for i := range origins {
				var want [NKinds]float64
				for j, x := range dests {
					want[x.Kind] += x.N * reach[i][j]
				}
				got := res.N[s][0][i]
				for k := range want {
					if math.Abs(float64(got[k])-want[k]) > 1e-3 {
						t.Fatalf("seed %d scenario %d origin %d %s: got %v, want %v", seed, s, i, Kinds[k], got[k], want[k])
					}
				}
			}
		}
	}
	if reused < 0.05 {
		t.Errorf("only %.0f%% of runs reused: the shortcut is not being tested", 100*reused)
	}
	t.Logf("%.0f%% of scenario runs reused", 100*reused)
}

// brute is the share of departures that reach each destination in time.
func brute(xs []float64, trips []Trip, dests []Dest, from float64, win Window, p Params) []float64 {
	secs := func(a, b float64) float64 { return math.Floor(math.Abs(a-b)/p.WalkSpeed + 0.5) }
	out := make([]float64, len(dests))
	n := 0
	for t := win.From; t < win.To; t += int32(p.Step) {
		n++
		board, arrive := make([]float64, len(xs)), make([]float64, len(xs))
		for i, x := range xs {
			board[i], arrive[i] = math.Inf(1), math.Inf(1)
			if math.Abs(x-from) <= p.MaxWalk {
				board[i] = float64(t) + secs(x, from)
			}
		}
		for again := true; again; {
			again = false
			for _, tr := range trips {
				on := false
				for i, c := range tr.Calls {
					if on && float64(c.Arr) < arrive[c.Stop] {
						arrive[c.Stop] = float64(c.Arr)
						again = true
						for j, x := range xs {
							if math.Abs(x-xs[c.Stop]) <= p.MaxWalk {
								board[j] = min(board[j], float64(c.Arr)+secs(x, xs[c.Stop])+p.StopChange)
							}
						}
					}
					if i+1 < len(tr.Calls) && board[c.Stop] <= float64(c.Dep) {
						on = true
					}
				}
			}
		}
		for j, d := range dests {
			took := secs(d.Pt.X, from)
			for i, x := range xs {
				if math.Abs(x-d.Pt.X) <= p.MaxWalk {
					took = min(took, arrive[i]+secs(x, d.Pt.X)-float64(t))
				}
			}
			if took <= p.Budget {
				out[j]++
			}
		}
	}
	for k := range out {
		out[k] /= float64(n)
	}
	return out
}

func TestApplyAndReinvest(t *testing.T) {
	// Every 10 minutes, 40 minutes long, with a loop at stops 2 and 3 taking 10.
	var trips []Trip
	for k := range int32(60) {
		s := 6*3600 + k*600
		trips = append(trips, Trip{Route: "A", Calls: []Call{{0, s, s}, {1, s + 600, s + 600}, {2, s + 800, s + 800}, {3, s + 1000, s + 1000}, {4, s + 1200, s + 1200}, {5, s + 2400, s + 2400}}})
	}
	trips = append(trips, Trip{Route: "B", Calls: []Call{{1, 0, 0}, {4, 60, 60}}})
	before := &Day{Date: day, Trips: trips}
	cut := Cut{Route: "A", Entry: 1, Exit: 4, Saved: func(time.Weekday, int32) float64 { return 480 }, Floor: 60}
	after, st := Apply(before, []Cut{cut})
	want := []Call{{0, 21600, 21600}, {1, 22200, 22200}, {4, 22320, 22320}, {5, 23520, 23520}}
	if !slices.Equal(after.Trips[0].Calls, want) {
		t.Errorf("cut trip = %v, want %v", after.Trips[0].Calls, want)
	}
	if len(before.Trips[0].Calls) != 6 || before.Trips[0].Calls[4].Arr != 21600+1200 {
		t.Error("Apply changed the original day")
	}
	if len(after.Trips[60].Calls) != 2 || st.Trips != 60 || math.Abs(st.SavedHrs-8) > 1e-9 || math.Abs(st.RouteHrs-40) > 1e-9 {
		t.Errorf("stats %+v", st)
	}
	// 40 hours at 32 minutes a trip is 75 trips, 8 minutes apart.
	more, added := Reinvest(before, after, []string{"A"}, nil)
	if added != 15 || len(more.Trips) != 76 {
		t.Fatalf("added %d trips, %d in all", added, len(more.Trips))
	}
	a := more.Trips[1:]
	for i := 5; i < 70; i++ {
		if d := a[i+1].Calls[0].Dep - a[i].Calls[0].Dep; d < 479 || d > 481 {
			t.Errorf("headway %d s after trip %d, want 480", d, i)
		}
	}

	cut.Floor = 300
	after, st = Apply(before, []Cut{cut})
	if st.Floored != 60 || after.Trips[0].Calls[2].Arr != 22500 {
		t.Errorf("floor not kept: %+v %v", st, after.Trips[0].Calls)
	}
}

// Someone 1.5 km from the only stop walks to it rather than having no transit.
func TestWalksToADistantStop(t *testing.T) {
	net := network([]float64{1500, 11000}, []Trip{{Route: "A", Calls: []Call{{0, 29400, 29400}, {1, 30300, 30300}}}})
	win := []Window{{"am", day, 7*3600 + 50*60, 7*3600 + 51*60}}
	res, err := Run(context.Background(), net, street(12), []Origin{{Pt: geo.XY{}, Pop: 1, Block: "110010000000000"}},
		[]Dest{{Pt: geo.XY{X: 11000}, Kind: Jobs, N: 1}}, win, []Scenario{{Name: "base"}}, DefaultParams, quiet)
	if err != nil {
		t.Fatal(err)
	}
	if got := res.N[0][0][0][Jobs]; got != 1 {
		t.Errorf("reached %v jobs, want 1", got)
	}
}
