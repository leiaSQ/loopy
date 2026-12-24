package loop

import (
	"slices"
	"testing"

	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/ridership"
)

func TestRiders(t *testing.T) {
	f := &gtfs.Feed{Stops: map[string]*gtfs.Stop{}}
	for _, id := range []string{"1", "2", "3", "4"} {
		f.Stops[id] = &gtfs.Stop{ID: id}
	}
	c := func(on, off float64) ridership.Count { return ridership.Count{Ons: on, Offs: off} }
	d, err := (&ridership.Table{Rows: []ridership.Row{
		{Stop: "1", Route: "A", Count: c(1, 2)},
		{Stop: "2", Route: "A", Count: c(10, 0)},
		{Stop: "2", Route: "B", Count: c(500, 500)}, // another route at the same stop
		{Stop: "4", Route: "A", Count: c(100, 50)},  // on the route, not in the loop
	}}).Match(f, []string{"A", "B"})
	if err != nil {
		t.Fatal(err)
	}
	r := &Report{Loop: &config.Loop{Route: "A"}, LoopStops: []string{"1", "2", "3", "1"}}
	r.riders(d)
	if got := r.Riders; got.Loop != c(11, 2) || got.Route != c(111, 52) || !slices.Equal(got.Missing, []string{"3"}) ||
		len(got.Stops) != 2 || got.Stops[0].StopID != "2" {
		t.Errorf("got %+v", got)
	}
}
