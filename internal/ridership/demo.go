package ridership

import (
	"math"
	"math/rand/v2"
	"slices"

	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Demo invents a table for every route and stop in the feed, the same one every time.
// The numbers mean nothing: they are only spread like ridership, a few busy stops and
// many quiet ones, with about one stop in 25 left out as a real table might.
func Demo(f *gtfs.Feed) *Table {
	t := &Table{Source: DemoNotice, Demo: true}
	seen := map[[2]string]bool{}
	var keys [][2]string
	for _, p := range f.Patterns() {
		for _, s := range p.Stops {
			k := [2]string{p.RouteID, s.StopID}
			if st := f.Stops[s.StopID]; st != nil && st.Code != "" && !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	slices.SortFunc(keys, func(a, b [2]string) int { return slices.Compare(a[:], b[:]) })
	r := rand.New(rand.NewPCG(2026, 12))
	round := func(v float64) float64 { return math.Round(v*10) / 10 }
	for _, k := range keys {
		busy := 15 * math.Exp(1.1*r.NormFloat64())
		share, drop := r.Float64(), r.Float64()
		if drop < 0.04 {
			continue
		}
		t.Rows = append(t.Rows, Row{Stop: f.Stops[k[1]].Code, Route: k[0],
			Count: Count{Ons: round(2 * busy * share), Offs: round(2 * busy * (1 - share))}})
	}
	return t
}
