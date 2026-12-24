package loop

import (
	"cmp"
	"slices"

	"github.com/leiaSQ/loopy/internal/ridership"
)

// Riders is who gets on and off at the loop's stops on an average weekday, on the
// loop's route only: another route's riders there keep their stop if the loop is cut.
type Riders struct {
	Stops   []StopRiders // busiest first
	Missing []string     // loop stops the ridership table has no figure for
	Loop    ridership.Count
	Route   ridership.Count // the whole route, both directions
}

type StopRiders struct {
	StopID string
	ridership.Count
}

// riders sums ridership over the loop's stops. Those cover both directions when the
// loop has a twin, as the route total does.
func (r *Report) riders(d *ridership.Data) {
	out := &Riders{Route: d.Route(r.Loop.Route)}
	seen := map[string]bool{}
	for _, id := range r.LoopStops {
		if seen[id] {
			continue // a stop the loop passes twice
		}
		seen[id] = true
		c, ok := d.At(id, r.Loop.Route)
		if !ok {
			out.Missing = append(out.Missing, id)
			continue
		}
		out.Loop = out.Loop.Plus(c)
		out.Stops = append(out.Stops, StopRiders{id, c})
	}
	slices.SortStableFunc(out.Stops, func(a, b StopRiders) int { return cmp.Compare(b.Total(), a.Total()) })
	r.Riders = out
}
