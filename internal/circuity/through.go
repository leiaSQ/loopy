package circuity

import (
	"fmt"
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Through is the shortest legal drive past every point in order, without turning round
// at any of them. at gives each point's distance along it. A point near a corner is taken
// to be on the bigger street, where stops named for both usually are.
func (n *Net) Through(pts []geo.XY) (line *geo.Line, at []float64, err error) {
	var snaps []snap
	for i, p := range pts {
		best, off := snap{}, 40.0
		n.near(p, func(e int32) {
			if n.shut(e) {
				return
			}
			pr := n.edges[e].line.Project(p)
			if !slices.Contains(mainRoads, n.road(e).Class) {
				pr.Off += 15
			}
			if pr.Off < off {
				best, off = snap{e, pr.M}, pr.Off
			}
		})
		if off == 40 {
			return nil, nil, fmt.Errorf("point %d of the path is not on a street open to buses", i+1)
		}
		snaps = append(snaps, best)
	}
	var all []geo.XY
	at = []float64{0}
	first := int32(-1)
	for i := 0; i+1 < len(snaps); i++ {
		arcs, d, ok := n.search(snaps[i], snaps[i+1], nil, nil, first)
		if !ok {
			return nil, nil, fmt.Errorf("no legal drive from point %d of the path to the next", i+1)
		}
		first = arcs[len(arcs)-1]
		all = append(all, n.trace(arcs, snaps[i], snaps[i+1]).Line.Pts...)
		at = append(at, at[len(at)-1]+d)
	}
	all = slices.CompactFunc(all, func(a, b geo.XY) bool { return math.Hypot(a.X-b.X, a.Y-b.Y) < 0.01 })
	return geo.NewLine(all), at, nil
}

var mainRoads = []string{"trunk", "primary", "secondary", "tertiary"}
