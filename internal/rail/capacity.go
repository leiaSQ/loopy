package rail

import (
	"fmt"
	"math"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Capacity runs every planned service as often as its track allows, instead of at a
// configured headway: a stretch of track carries TrunkTph trains an hour each way, a
// terminus turns TerminalTph and a pocket track (a turn on a line other trains run
// through, as Yellow at Mt Vernon Sq) PocketTph. Services sharing a limit split it.
type Capacity struct {
	TrunkTph    float64 `json:"trunk_tph"`
	TerminalTph float64 `json:"terminal_tph"`
	PocketTph   float64 `json:"pocket_tph"`
	// Turns sets a station's turning rate by name, whatever the rule would say.
	Turns map[string]float64 `json:"turns,omitempty"`
}

func (c *Capacity) check() error {
	if c.TrunkTph <= 0 || c.TerminalTph <= 0 || c.PocketTph <= 0 {
		return fmt.Errorf("rail config: capacity needs trunk_tph, terminal_tph and pocket_tph above zero")
	}
	for n, t := range c.Turns {
		if t <= 0 {
			return fmt.Errorf("rail config: capacity.turns %q: want trains an hour above zero", n)
		}
	}
	return nil
}

type limit struct {
	what string
	cap  float64
	svcs []int // a service turning at both ends of one station is here twice
}

// allocate sets each service's trains an hour by progressive filling: every service's
// rate rises together until a limit is full; the services through it stay there and
// the rest keep rising. The fullest service the track allows, shared evenly where
// services meet.
func (b *Builder) allocate(svcs []*Svc) error {
	c := b.P.Capacity
	turns := map[int]float64{}
	for name, t := range c.Turns {
		s := b.Reg.Find(name)
		if s == nil {
			return fmt.Errorf("rail config: capacity.turns: no station named %q", name)
		}
		turns[s.ID] = t
	}
	links := make([][]link, len(svcs))
	uses := make([]map[link]bool, len(svcs))
	for k := range svcs {
		links[k] = trackLinks(svcs, k)
		uses[k] = map[link]bool{}
		for _, e := range links[k] {
			uses[k][e] = true
		}
	}
	var lims []*limit
	byKey := map[string]*limit{}
	add := func(key, what string, cap float64, k int, once bool) {
		l := byKey[key]
		if l == nil {
			l = &limit{what: what, cap: cap}
			byKey[key] = l
			lims = append(lims, l)
		}
		if !once || !slices.Contains(l.svcs, k) {
			l.svcs = append(l.svcs, k)
		}
	}
	for k := range svcs {
		for _, e := range links[k] {
			add(fmt.Sprint(e), fmt.Sprintf("track %s – %s", b.Reg.St[e.st[0]].Name, b.Reg.St[e.st[1]].Name), c.TrunkTph, k, true)
		}
	}
	for k, sv := range svcs {
		if sv.Ring {
			continue
		}
		sv.Ends = nil
		ends := [2]*Station{sv.Stops[0], sv.Stops[len(sv.Stops)-1]}
		approach := [2]link{links[k][0], links[k][len(links[k])-1]}
		for i, s := range ends {
			kind, cap := "terminal", c.TerminalTph
			if t, ok := turns[s.ID]; ok {
				kind, cap = "turn", t
			} else if pocket(svcs, uses, k, s, approach[i]) {
				kind, cap = "pocket track", c.PocketTph
			}
			what := fmt.Sprintf("%s at %s", kind, s.Name)
			sv.Ends = append(sv.Ends, what)
			add(fmt.Sprint(s.ID, kind), what, cap, k, false)
		}
	}

	rate := make([]float64, len(svcs))
	fixed := make([]bool, len(svcs))
	why := make([]string, len(svcs))
	room := func(l *limit) (float64, bool) {
		used, active := 0.0, 0
		for _, k := range l.svcs {
			if fixed[k] {
				used += rate[k]
			} else {
				active++
			}
		}
		return (l.cap - used) / float64(active), active > 0
	}
	for {
		level := math.Inf(1)
		for _, l := range lims {
			if t, ok := room(l); ok {
				level = math.Min(level, t)
			}
		}
		if math.IsInf(level, 1) {
			break
		}
		var full []*limit
		for _, l := range lims {
			if t, ok := room(l); ok && t <= level+1e-9 {
				full = append(full, l)
			}
		}
		for k := range svcs {
			if !fixed[k] {
				rate[k] = level
			}
		}
		for _, l := range full {
			for _, k := range l.svcs {
				if !fixed[k] {
					fixed[k], why[k] = true, l.what
				}
			}
		}
		// Tied services stop together, at the same rate.
		for k, sv := range svcs {
			if fixed[k] {
				continue
			}
			for j, o := range svcs {
				if fixed[j] && j != k && ((sv.TPHWith != "" && sv.TPHWith == o.Name) || (o.TPHWith != "" && o.TPHWith == sv.Name)) {
					fixed[k], why[k] = true, why[j]+", with "+o.Name
					break
				}
			}
		}
	}
	for k, sv := range svcs {
		if rate[k] <= 0 {
			return fmt.Errorf("service %s: no capacity left (%s)", sv.Name, why[k])
		}
		sv.TPH, sv.Limit = rate[k], why[k]
		for i := range sv.Head {
			sv.Head[i] = 60 / rate[k]
		}
	}
	return nil
}

// pocket: a service turning at s on approach e uses a pocket track when another
// service runs over e and on through s.
func pocket(svcs []*Svc, uses []map[link]bool, k int, s *Station, e link) bool {
	for j, o := range svcs {
		if j == k || !uses[j][e] {
			continue
		}
		if i := slices.Index(o.Stops, s); o.Ring || (i > 0 && i < len(o.Stops)-1) {
			return true
		}
	}
	return false
}

// link is a stretch of track between two stations. Classes never share track (the
// light metro has its own, though it meets heavy lines at shared stations).
type link struct {
	class string
	st    [2]int
}

// trackLinks is the stretches of track service k runs over, in order: its legs, with an
// express service's legs that pass stations another service stops at, along much the
// same line, split into that service's legs, so the express shares the locals' track.
func trackLinks(svcs []*Svc, k int) []link {
	sv := svcs[k]
	legs := len(sv.Stops) - 1
	if sv.Ring {
		legs++
	}
	var out []link
	for i := range legs {
		u, v := sv.Stops[i], sv.Stops[(i+1)%len(sv.Stops)]
		path := []*Station{u, v}
		for j, o := range svcs {
			if j == k || !sv.Express || o.Class != sv.Class {
				continue
			}
			a, z := slices.Index(o.Stops, u), slices.Index(o.Stops, v)
			if a < 0 || z < 0 || max(a-z, z-a) < len(path) {
				continue
			}
			p := slices.Clone(o.Stops[min(a, z) : max(a, z)+1])
			if a > z {
				slices.Reverse(p)
			}
			d := 0.0
			for m := 1; m < len(p); m++ {
				d += geo.Dist(p[m-1].Pt, p[m].Pt)
			}
			if d <= 1.25*geo.Dist(u.Pt, v.Pt) {
				path = p
			}
		}
		for m := 1; m < len(path); m++ {
			out = append(out, link{sv.Class, pairKey(path[m-1], path[m])})
		}
	}
	return out
}
