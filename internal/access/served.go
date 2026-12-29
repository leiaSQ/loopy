package access

import (
	"context"
	"errors"

	"github.com/leiaSQ/loopy/internal/walkshed"
)

// Residents indexes the one count a Served result has: people, where Run counts Kinds.
const Residents = 0

// flip is the moment, s after midnight, that a reversed day is turned about. It only
// has to be later than any trip runs.
const flip = 3 * 24 * 3600

// Served is Run the other way round: for each place, how many residents can get to it
// within the budget. The trip is still the one from home to the place, leaving home at
// the same departure times. In the result the places are the origins, weighted by their
// N, so groups and means are over jobs (or schools, ...) and what they count is
// residents: Mean(s, g, windows, Residents).
//
// Someone leaving at t arrives in time exactly when a search back from the place,
// starting at t + budget, gets to their door by t. So it is Run on the timetable played
// backwards, which needs one search per place instead of one per home in the region.
func Served(ctx context.Context, net *Network, g *walkshed.Graph, people []Origin, places []Dest, windows []Window, scenarios []Scenario, p Params, logf func(string, ...any)) (*Result, error) {
	if len(scenarios) == 0 {
		return nil, errors.New("access: no scenarios")
	}
	back := reverser{}
	rnet := &Network{Stops: net.Stops, Days: back.days(net.Days)}
	rscen := make([]Scenario, len(scenarios))
	for i, s := range scenarios {
		rscen[i] = Scenario{Name: s.Name, Days: back.days(s.Days), Routes: s.Routes}
	}
	rwin := make([]Window, len(windows))
	for i, w := range windows {
		step := int32(p.Step)
		n := (w.To - w.From + step - 1) / step
		last := w.From + (n-1)*step
		from := flip - (last + int32(p.Budget))
		rwin[i] = Window{Name: w.Name, Date: w.Date, From: from, To: from + n*step}
	}
	origins := make([]Origin, len(places))
	for i, d := range places {
		origins[i] = Origin{Pt: d.Pt, Pop: d.N}
	}
	dests := make([]Dest, len(people))
	for i, o := range people {
		dests[i] = Dest{Pt: o.Pt, Kind: Residents, N: o.Pop}
	}
	res, err := Run(ctx, rnet, g, origins, dests, rwin, rscen, p, logf)
	if err != nil {
		return nil, err
	}
	res.Windows, res.Scenarios, res.Places = windows, scenarios, places
	return res, nil
}

// OfKind is the members of a group that are places of one kind (Served results only).
func (r *Result) OfKind(g Group, kind int) Group {
	out := Group{Name: g.Name, Local: g.Local}
	for _, i := range g.In {
		if r.Places[i].Kind == kind {
			out.In = append(out.In, i)
			out.Pop += r.Origins[i].Pop
		}
	}
	return out
}

// reverser plays days backwards. Scenarios share the calls of the trips they leave
// alone; the map keeps their reversals shared too.
type reverser map[callsKey][]Call

type callsKey struct {
	first *Call
	n     int
}

func (r reverser) days(days map[string]*Day) map[string]*Day {
	out := make(map[string]*Day, len(days))
	for key, d := range days {
		out[key] = r.day(d)
	}
	return out
}

func (r reverser) day(d *Day) *Day {
	out := &Day{Date: d.Date, Trips: make([]Trip, len(d.Trips))}
	for i, t := range d.Trips {
		if len(t.Calls) > 0 {
			k := callsKey{&t.Calls[0], len(t.Calls)}
			if r[k] == nil {
				c := make([]Call, len(t.Calls))
				for j, x := range t.Calls {
					c[len(c)-1-j] = Call{Stop: x.Stop, Arr: flip - x.Dep, Dep: flip - x.Arr}
				}
				r[k] = c
			}
			t.Calls = r[k]
		}
		out.Trips[i] = t
	}
	return out
}
