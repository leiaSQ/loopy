package rail

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/rail/stage"
)

// Staging orders a plan's construction (loopy rail stage). The schedule and money
// assumptions and the search live in package stage; this side says what the plan's
// services are while a project is unbuilt, and scores networks.
type Staging struct {
	Plan string `json:"plan"` // the scenario the projects build up to
	stage.Params
	Growth Growth `json:"growth"`
	// Table is where loopy rail table keeps every buildable set's pairs (under -data).
	Table    string    `json:"table,omitempty"`
	Projects []Project `json:"projects"`
}

// Project is one buildable piece. Unbuilt says what the plan's services lose while it
// is not built; Arc instead builds part of a circle line, which runs as an open line
// until all its arcs are built.
type Project struct {
	stage.Project
	Unbuilt Change `json:"unbuilt,omitempty"`
	Arc     *Arc   `json:"arc,omitempty"`
}

type Change struct {
	Replace      []Service           `json:"replace_services,omitempty"` // by name, or added
	DropServices []string            `json:"drop_services,omitempty"`
	DropFrom     map[string][]string `json:"drop_from,omitempty"` // service -> stations
	DropStations []string            `json:"drop_stations,omitempty"`
}

// Arc is the stretch From..To (inclusive, in the ring's order) of a ring service.
type Arc struct {
	Service  string `json:"service"`
	From, To string
}

func (s *Staging) check(names map[string]bool) error {
	if s.KmPerYear <= 0 || s.Years <= 0 {
		return fmt.Errorf("staging: km_per_year and years must be positive")
	}
	if !names[s.Plan] {
		return fmt.Errorf("staging: plan %q is not a scenario", s.Plan)
	}
	_, err := stage.New(s.Params, s.StageProjects(), nil, nil)
	return err
}

// StageProjects is the projects as the scheduler sees them.
func (s *Staging) StageProjects() []stage.Project {
	out := make([]stage.Project, len(s.Projects))
	for i, p := range s.Projects {
		out[i] = p.Project
	}
	return out
}

// Built names the projects in a mask.
func (s *Staging) Built(mask uint32) map[string]bool {
	b := map[string]bool{}
	for i, p := range s.Projects {
		if mask&(1<<i) != 0 {
			b[p.Name] = true
		}
	}
	return b
}

// Scenario is the plan with only the built projects.
func (s *Staging) Scenario(plan Scenario, built map[string]bool) Scenario {
	out := Scenario{Name: "staged", Services: slices.Clone(plan.Services)}
	unbuilt := func(f func(p Project)) {
		for _, p := range s.Projects {
			if !built[p.Name] {
				f(p)
			}
		}
	}
	unbuilt(func(p Project) {
		for _, r := range p.Unbuilt.Replace {
			if i := slices.IndexFunc(out.Services, func(sv Service) bool { return sv.Name == r.Name }); i >= 0 {
				out.Services[i] = r
			} else {
				out.Services = append(out.Services, r)
			}
		}
	})
	// Circle lines: keep the built arcs.
	arcs := map[string][]Project{}
	for _, p := range s.Projects {
		if p.Arc != nil {
			arcs[p.Arc.Service] = append(arcs[p.Arc.Service], p)
		}
	}
	for name, ps := range arcs {
		i := slices.IndexFunc(out.Services, func(sv Service) bool { return sv.Name == name })
		if i < 0 {
			continue
		}
		ring := out.Services[i]
		var have []Project
		for _, p := range ps {
			if built[p.Name] {
				have = append(have, p)
			}
		}
		switch {
		case len(have) == len(ps):
		case len(have) == 0:
			out.Services = slices.Delete(out.Services, i, i+1)
		default:
			// Open line over the built arcs, in ring order from the first built arc.
			var st []string
			for _, p := range have {
				seg := arcStations(ring.Stations, p.Arc.From, p.Arc.To)
				if len(st) > 0 && len(seg) > 0 && Norm(st[len(st)-1]) == Norm(seg[0]) {
					seg = seg[1:]
				}
				st = append(st, seg...)
			}
			ring.Ring, ring.Stations = false, st
			out.Services[i] = ring
		}
	}
	unbuilt(func(p Project) {
		out.Services = slices.DeleteFunc(out.Services, func(sv Service) bool { return slices.Contains(p.Unbuilt.DropServices, sv.Name) })
	})
	drop := func(sv *Service, names []string) {
		sv.Stations = slices.DeleteFunc(slices.Clone(sv.Stations), func(n string) bool {
			return slices.ContainsFunc(names, func(d string) bool { return Norm(d) == Norm(n) })
		})
	}
	unbuilt(func(p Project) {
		for i := range out.Services {
			drop(&out.Services[i], p.Unbuilt.DropFrom[out.Services[i].Name])
			drop(&out.Services[i], p.Unbuilt.DropStations)
		}
	})
	out.Services = slices.DeleteFunc(out.Services, func(sv Service) bool { return len(sv.Stations) < 2 })
	return out
}

func arcStations(ring []string, from, to string) []string {
	i := slices.IndexFunc(ring, func(n string) bool { return Norm(n) == Norm(from) })
	j := slices.IndexFunc(ring, func(n string) bool { return Norm(n) == Norm(to) })
	if i < 0 || j < 0 {
		return nil
	}
	var out []string
	for k := i; ; k = (k + 1) % len(ring) {
		out = append(out, ring[k])
		if k == j {
			return out
		}
	}
}

// Live scores built sets with the network model, caching each set's reach.
type Live struct {
	S     *Staging
	Plan  Scenario
	Build func(Scenario) (*Net, error)
	Zones *Zones
	P     Params
	Evals int
	Logf  func(string, ...any)
	cache map[uint32][]float64
	popW  map[int][]float64 // year -> residents by zone
}

// Reach is the jobs each zone reaches within the headline, for a built set.
func (l *Live) Reach(mask uint32) ([]float64, error) {
	if l.cache == nil {
		l.cache = map[uint32][]float64{}
	}
	if r, ok := l.cache[mask]; ok {
		return r, nil
	}
	n, err := l.Build(l.S.Scenario(l.Plan, l.S.Built(mask)))
	if err != nil {
		return nil, err
	}
	r := l.Zones.Reach(n, n.Route(l.P, len(n.Used)), l.P.Headline)
	l.cache[mask] = r
	l.Evals++
	if l.Logf != nil && l.Evals%25 == 0 {
		l.Logf("staging: %d networks evaluated", l.Evals)
	}
	return r, nil
}

// PairsWith is the headline pairs in a year for a reach vector: residents grown on
// their cell's trend, jobs with the region.
func (l *Live) PairsWith(r []float64, year int) float64 {
	if l.popW == nil {
		l.popW = map[int][]float64{}
	}
	w, ok := l.popW[year]
	if !ok {
		w = make([]float64, len(l.Zones.Pop))
		for z, pop := range l.Zones.Pop {
			w[z] = pop * l.S.Growth.Factor(l.Zones.At[z], year)
		}
		l.popW[year] = w
	}
	var s float64
	for z, x := range w {
		s += x * r[z]
	}
	return s * l.S.Growth.Regional(year)
}

func (l *Live) Pairs(mask uint32, year int) (float64, error) {
	r, err := l.Reach(mask)
	if err != nil {
		return 0, err
	}
	return l.PairsWith(r, year), nil
}

// Fingerprint hashes what decides a table's pairs: the plan, the projects' effect on
// it, the parameters (not costs) and growth. The people source is passed in.
func (s *Staging) Fingerprint(plan Scenario, p Params, people string) string {
	p.Costs = nil
	type proj struct {
		Name    string
		After   []string
		Unbuilt Change
		Arc     *Arc
	}
	var ps []proj
	for _, x := range s.Projects {
		ps = append(ps, proj{x.Name, x.After, x.Unbuilt, x.Arc})
	}
	b, _ := json.Marshal(struct {
		Plan     Scenario
		Params   Params
		Projects []proj
		Growth   Growth
		People   string
	}{plan, p, ps, s.Growth, people})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:12])
}

// TableKnots are the years a table stores: the census base year, then every five.
func TableKnots(base int) []int {
	var k []int
	for y := base; y <= 2100; y += 5 {
		k = append(k, y)
	}
	return k
}

// FillTable evaluates every buildable set missing from t, saving every so often.
func (l *Live) FillTable(t *stage.Table, masks []uint32, today []float64, save func() error) error {
	knots := func(r []float64) []float64 {
		out := make([]float64, len(t.Knots))
		for i, y := range t.Knots {
			out[i] = l.PairsWith(r, y)
		}
		return out
	}
	if today != nil {
		v := knots(today)
		t.Today = make([]int64, len(v))
		for i, x := range v {
			t.Today[i] = int64(math.Round(x / t.Unit))
		}
	}
	todo := slices.DeleteFunc(slices.Clone(masks), t.Has)
	for i, m := range todo {
		r, err := l.Reach(m)
		if err != nil {
			return err
		}
		t.Put(m, knots(r))
		delete(l.cache, m) // the table keeps the sums; reach vectors are large
		if (i+1)%200 == 0 || i+1 == len(todo) {
			if l.Logf != nil {
				l.Logf("staging table: %d of %d sets (%d left)", len(t.Sets), t.Total, len(todo)-i-1)
			}
			if err := save(); err != nil {
				return err
			}
		}
	}
	return nil
}
