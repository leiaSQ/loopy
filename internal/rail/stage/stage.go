// Package stage orders a rail plan's construction. It knows projects, money, teams and
// track rates but nothing of networks: an Evaluator says how many resident-job pairs a
// set of open projects serves in a year. The rail package evaluates networks live; a
// Table of precomputed sets lets the same search run in a browser (cmd/loopyweb), so
// this package imports nothing heavier than the standard library.
package stage

import (
	"fmt"
	"math"
	"math/rand/v2"
	"slices"
)

// Params are the schedule and money assumptions.
type Params struct {
	KmPerYear float64 `json:"km_per_year"` // track laid a year, all teams together (3 mi = 4.83 km)
	Years     int     `json:"years"`
	StartYear int     `json:"start_year"`
	Discount  float64 `json:"discount"` // per year; 0 weighs every year alike
	// Teams take projects in turn: a team designs its project for DesignYears (paying
	// DesignShare of the cost when it starts), then builds it when the track crew is
	// free. With two teams one designs while the other builds.
	Teams       int     `json:"teams"`
	DesignYears float64 `json:"design_years"`
	DesignShare float64 `json:"design_share"`
	// Budget, when set, adds a money limit: capital released at the start of each
	// cycle (WMATA plans capital in six-year programs), unspent money carrying over.
	Budget *Budget `json:"budget,omitempty"`
}

type Budget struct {
	PerCycle   float64 `json:"per_cycle_musd"` // millions of dollars for expansion per cycle
	CycleYears float64 `json:"cycle_years"`
	Note       string  `json:"note,omitempty"`
}

// Project is one buildable piece of the plan.
type Project struct {
	Name  string   `json:"name"`
	Km    float64  `json:"km"`
	After []string `json:"after,omitempty"` // projects that must be open before it is built
	// Build prices the project with Costs.
	Build []Build `json:"build,omitempty"`
	Color string  `json:"color,omitempty"` // the service's colour on the chart
	// DesignYears overrides Params.DesignYears for this project.
	DesignYears *float64 `json:"design_years,omitempty"`
	// BuildYears is how long a project with no track (an infill station) takes to
	// build; it does not hold up the track crew. 0 opens it as soon as it is paid for.
	BuildYears float64 `json:"build_years,omitempty"`
	Note       string  `json:"note,omitempty"`
}

// Evaluator gives the headline pairs a set of open projects (bit i = Projects[i])
// serves in a calendar year.
type Evaluator interface {
	Pairs(mask uint32, year int) (float64, error)
}

// Planner simulates and searches schedules.
type Planner struct {
	P        Params
	Projects []Project
	Cost     []float64 // millions, by project
	Eval     Evaluator
	after    [][]int
}

// MaxProjects is the most a mask holds.
const MaxProjects = 32

func New(p Params, projects []Project, costs *Costs, ev Evaluator) (*Planner, error) {
	if p.KmPerYear <= 0 || p.Years <= 0 {
		return nil, fmt.Errorf("staging: km_per_year and years must be positive")
	}
	if len(projects) > MaxProjects {
		return nil, fmt.Errorf("staging: at most %d projects", MaxProjects)
	}
	if b := p.Budget; b != nil && (b.PerCycle <= 0 || b.CycleYears <= 0) {
		return nil, fmt.Errorf("staging: budget per_cycle_musd and cycle_years must be positive")
	}
	pl := &Planner{P: p, Projects: projects, Cost: make([]float64, len(projects)), Eval: ev, after: make([][]int, len(projects))}
	idx := map[string]int{}
	for i, pr := range projects {
		for _, a := range pr.After {
			j, ok := idx[a]
			if !ok {
				return nil, fmt.Errorf("staging: %s comes after %q, which is not listed before it", pr.Name, a)
			}
			pl.after[i] = append(pl.after[i], j)
		}
		idx[pr.Name] = i
		if costs != nil {
			c, ok := costs.Cost(pr.Build)
			if !ok {
				return nil, fmt.Errorf("staging: %s: a build type has no unit cost", pr.Name)
			}
			pl.Cost[i] = c
		}
	}
	return pl, nil
}

// Span is a stretch of years from the start.
type Span struct{ From, To float64 }

// Step is one project in a schedule. Times are years from the start; one that does
// not happen within the horizon is +Inf.
type Step struct {
	Project     string
	Index       int // in Planner.Projects
	Team        int // 0 = A
	Km, Cost    float64
	DesignStart float64
	DesignEnd   float64
	BuildStart  float64
	Open        float64
	Paused      []Span  // construction standing still for money
	Waited      float64 // their total
	Pairs, Gain float64 // headline pairs in its opening year with it, and what it added
}

func (pl *Planner) design(p int) float64 {
	if d := pl.Projects[p].DesignYears; d != nil {
		return *d
	}
	return pl.P.DesignYears
}

const eps = 1e-9

// Simulate runs the schedule that starts projects in this order, event by event up to
// the horizon. Teams take the next project in the order when free and money for its
// design is in hand. One track crew lays KmPerYear; it takes the earliest project in
// the order that is designed and whose prerequisites are open, and keeps it until it
// opens. Money arrives at the start of each cycle; when it runs out, construction
// stands still until the next.
func (pl *Planner) Simulate(order []int) []Step {
	P := pl.P
	n := len(order)
	inf := math.Inf(1)
	steps := make([]Step, n)
	for i, p := range order {
		pr := pl.Projects[p]
		steps[i] = Step{Project: pr.Name, Index: p, Team: -1, Km: pr.Km, Cost: pl.Cost[p],
			DesignStart: inf, DesignEnd: inf, BuildStart: inf, Open: inf}
	}
	const (
		queued = iota
		designing
		designed
		building
		opened
	)
	state := make([]int8, n)
	rem := make([]float64, n) // km left, or years left for a project with no track
	team := make([]int, max(P.Teams, 1))
	for k := range team {
		team[k] = -1
	}
	open := make([]bool, len(pl.Projects))
	budget := P.Budget
	funds, next := 0.0, inf
	if budget != nil {
		next = 0
	}
	share := math.Min(math.Max(P.DesignShare, 0), 1)
	q, slot := 0, -1
	now, horizon := 0.0, float64(P.Years)
	ready := func(i int) bool {
		for _, a := range pl.after[order[i]] {
			if !open[a] {
				return false
			}
		}
		return true
	}
	finish := func(i int) {
		state[i] = opened
		steps[i].Open = now
		open[order[i]] = true
		team[steps[i].Team] = -1
		if slot == i {
			slot = -1
		}
	}
	afford := func(c float64) bool { return budget == nil || funds >= c-1e-6 }
	pay := func(c float64) {
		if budget != nil {
			funds -= c
		}
	}
	for {
		for budget != nil && now >= next-eps {
			funds += budget.PerCycle
			next += budget.CycleYears
		}
		for changed := true; changed; {
			changed = false
			for k := range team {
				if team[k] >= 0 || q >= n {
					continue
				}
				ds := share * steps[q].Cost
				if !afford(ds) {
					break // the order is kept: no team skips ahead for want of money
				}
				pay(ds)
				team[k], steps[q].Team = q, k
				steps[q].DesignStart, steps[q].DesignEnd = now, now+pl.design(order[q])
				state[q] = designing
				q++
				changed = true
			}
			for i := range n {
				switch {
				case state[i] == designing && steps[i].DesignEnd <= now+eps:
					state[i] = designed
					changed = true
				case state[i] == designed && steps[i].Km == 0 && ready(i):
					if by := pl.Projects[order[i]].BuildYears; by > 0 {
						state[i], rem[i], steps[i].BuildStart = building, by, now
						changed = true
					} else if c := (1 - share) * steps[i].Cost; afford(c) {
						pay(c)
						steps[i].BuildStart = now
						finish(i)
						changed = true
					}
				}
			}
			if slot < 0 {
				for i := range n {
					if state[i] == designed && steps[i].Km > 0 && ready(i) {
						slot, state[i], rem[i], steps[i].BuildStart = i, building, steps[i].Km, now
						changed = true
						break
					}
				}
			}
		}
		if now >= horizon-eps {
			break
		}
		// Spending, millions a year, of everything under construction.
		var active []int
		var burn float64
		pending := q < n
		for i := range n {
			switch state[i] {
			case designing, designed:
				pending = true
			case building:
				pending = true
				active = append(active, i)
				if steps[i].Km > 0 {
					burn += (1 - share) * steps[i].Cost / steps[i].Km * P.KmPerYear
				} else {
					burn += (1 - share) * steps[i].Cost / pl.Projects[order[i]].BuildYears
				}
			}
		}
		if !pending {
			break
		}
		dt := math.Min(horizon-now, next-now)
		for i := range n {
			if state[i] == designing {
				dt = math.Min(dt, steps[i].DesignEnd-now)
			}
		}
		stalled := budget != nil && burn > 0 && funds <= 1e-6
		if !stalled {
			for _, i := range active {
				if steps[i].Km > 0 {
					dt = math.Min(dt, rem[i]/P.KmPerYear)
				} else {
					dt = math.Min(dt, rem[i])
				}
			}
			if budget != nil && burn > 0 {
				dt = math.Min(dt, funds/burn)
			}
		}
		dt = math.Max(dt, eps)
		if stalled {
			for _, i := range active {
				s := &steps[i]
				if l := len(s.Paused); l > 0 && math.Abs(s.Paused[l-1].To-now) < 1e-6 {
					s.Paused[l-1].To = now + dt
				} else {
					s.Paused = append(s.Paused, Span{now, now + dt})
				}
				s.Waited += dt
			}
		} else {
			for _, i := range active {
				if steps[i].Km > 0 {
					rem[i] -= P.KmPerYear * dt
				} else {
					rem[i] -= dt
				}
			}
			pay(burn * dt)
		}
		now += dt
		for _, i := range active {
			if !stalled && rem[i] <= 1e-7 {
				finish(i)
			}
		}
	}
	return steps
}

// Value is a schedule's objective: headline pairs summed over the horizon's years,
// discounted, with each year's network the projects open by mid-year. It fills each
// step's opening-year pairs and gain.
func (pl *Planner) Value(order []int) (float64, []Step, error) {
	steps := pl.Simulate(order)
	var total float64
	for k := range pl.P.Years {
		mid := float64(k) + 0.5
		var mask uint32
		for _, s := range steps {
			if s.Open <= mid {
				mask |= 1 << s.Index
			}
		}
		v, err := pl.Eval.Pairs(mask, pl.P.StartYear+k)
		if err != nil {
			return 0, nil, err
		}
		total += v / math.Pow(1+pl.P.Discount, float64(k))
	}
	for i := range steps {
		s := &steps[i]
		if math.IsInf(s.Open, 1) {
			continue
		}
		var before uint32
		for j, o := range steps {
			if o.Open < s.Open || (o.Open == s.Open && j < i) {
				before |= 1 << o.Index
			}
		}
		y := pl.P.StartYear + min(int(s.Open), pl.P.Years-1)
		a, err := pl.Eval.Pairs(before|1<<s.Index, y)
		if err != nil {
			return 0, nil, err
		}
		b, err := pl.Eval.Pairs(before, y)
		if err != nil {
			return 0, nil, err
		}
		s.Pairs, s.Gain = a, a-b
	}
	return total, steps, nil
}

// Feasible says whether every project comes after its prerequisites.
func (pl *Planner) Feasible(order []int) bool {
	seen := make([]bool, len(pl.Projects))
	for _, p := range order {
		for _, a := range pl.after[p] {
			if !seen[a] {
				return false
			}
		}
		seen[p] = true
	}
	return true
}

// Listed is the order as the projects are listed.
func (pl *Planner) Listed() []int {
	o := make([]int, len(pl.Projects))
	for i := range o {
		o[i] = i
	}
	return o
}

// Greedy starts next whichever ready project adds the most pairs, in the year it would
// open, per year it adds to the schedule.
func (pl *Planner) Greedy() ([]int, error) {
	n := len(pl.Projects)
	var order []int
	used := make([]bool, n)
	for len(order) < n {
		steps := pl.Simulate(order)
		var base uint32
		t0 := 0.0
		for _, s := range steps {
			base |= 1 << s.Index
			if !math.IsInf(s.Open, 1) {
				t0 = math.Max(t0, s.Open)
			}
		}
		best, bestRate := -1, math.Inf(-1)
		for p := range n {
			if used[p] || !pl.Feasible(append(slices.Clone(order), p)) {
				continue
			}
			try := pl.Simulate(append(slices.Clone(order), p))
			open := try[len(try)-1].Open
			y := pl.P.StartYear + int(math.Min(open, float64(pl.P.Years-1)))
			a, err := pl.Eval.Pairs(base|1<<p, y)
			if err != nil {
				return nil, err
			}
			b, err := pl.Eval.Pairs(base, y)
			if err != nil {
				return nil, err
			}
			rate := (a - b) / math.Max(open-t0, 0.01)
			if math.IsInf(open, 1) {
				rate = 0
			}
			if rate > bestRate {
				best, bestRate = p, rate
			}
		}
		used[best] = true
		order = append(order, best)
	}
	return order, nil
}

// Improve swaps neighbours, then moves each project to every other place, keeping any
// change that raises the objective, until none does. allowed, when set, restricts the
// orders it may move to.
func (pl *Planner) Improve(order []int, allowed func([]int) bool) ([]int, float64, error) {
	ok := func(c []int) bool { return pl.Feasible(c) && (allowed == nil || allowed(c)) }
	best, _, err := pl.Value(order)
	if err != nil {
		return nil, 0, err
	}
	order = slices.Clone(order)
	for improved := true; improved; {
		improved = false
		for i := 0; i+1 < len(order); i++ {
			c := slices.Clone(order)
			c[i], c[i+1] = c[i+1], c[i]
			if !ok(c) {
				continue
			}
			v, _, err := pl.Value(c)
			if err != nil {
				return nil, 0, err
			}
			if v > best*(1+1e-9) {
				order, best, improved = c, v, true
			}
		}
		if improved {
			continue
		}
	moves:
		for i := range order {
			for j := range order {
				if i == j || j == i+1 || j == i-1 {
					continue
				}
				c := move(order, i, j)
				if !ok(c) {
					continue
				}
				v, _, err := pl.Value(c)
				if err != nil {
					return nil, 0, err
				}
				if v > best*(1+1e-9) {
					order, best, improved = c, v, true
					break moves
				}
			}
		}
	}
	return order, best, nil
}

func move(order []int, i, j int) []int {
	c := slices.Clone(order)
	x := c[i]
	c = slices.Delete(c, i, i+1)
	return slices.Insert(c, min(j, len(c)), x)
}

// randomOrder is a random order that respects prerequisites.
func (pl *Planner) randomOrder(r *rand.Rand) []int {
	n := len(pl.Projects)
	used := make([]bool, n)
	var order []int
	for len(order) < n {
		var ready []int
		for p := range n {
			if !used[p] && pl.Feasible(append(slices.Clone(order), p)) {
				ready = append(ready, p)
			}
		}
		p := ready[r.IntN(len(ready))]
		used[p] = true
		order = append(order, p)
	}
	return order
}

// Plan is a schedule found by the search.
type Plan struct {
	Order []int
	Value float64
	Steps []Step
}

// Search sets how hard Best looks.
type Search struct {
	Plans  int   // how many plans (3)
	Prefix int   // later plans must start with a different sequence of this many projects
	Starts int   // random starting orders, besides the greedy and the listed one
	Seed   int64 // for the random starts
	Logf   func(string, ...any)
}

// Best returns the best schedule and then, in turn, the best whose first Prefix
// projects differ from every plan already chosen: real alternatives, not the same plan
// with two late projects swapped. Each plan is a local search from several starts.
func (pl *Planner) Best(s Search) ([]Plan, error) {
	logf := s.Logf
	if logf == nil {
		logf = func(string, ...any) {}
	}
	pre := min(max(s.Prefix, 1), len(pl.Projects))
	head := func(o []int) string { return fmt.Sprint(o[:pre]) }
	r := rand.New(rand.NewPCG(uint64(s.Seed), 0x10095))
	greedy, err := pl.Greedy()
	if err != nil {
		return nil, err
	}
	starts := [][]int{greedy, pl.Listed()}
	for range s.Starts {
		starts = append(starts, pl.randomOrder(r))
	}
	var plans []Plan
	var found [][]int // every local optimum reached
	taken := map[string]bool{}
	for k := range max(s.Plans, 1) {
		allowed := func(o []int) bool { return !taken[head(o)] }
		var cands [][]int
		if k == 0 {
			cands = starts
		} else {
			// The earlier optima that are still allowed, and the best plan with one
			// project brought forward into the opening sequence.
			for _, o := range found {
				if allowed(o) {
					cands = append(cands, o)
				}
			}
			type sc struct {
				o []int
				v float64
			}
			var moved []sc
			for i := range plans[0].Order {
				for j := range pre {
					if i == j {
						continue
					}
					c := move(plans[0].Order, i, j)
					if pl.Feasible(c) && allowed(c) {
						v, _, err := pl.Value(c)
						if err != nil {
							return nil, err
						}
						moved = append(moved, sc{c, v})
					}
				}
			}
			slices.SortFunc(moved, func(a, b sc) int { return -cmpF(a.v, b.v) })
			for _, m := range moved[:min(len(moved), 6)] {
				cands = append(cands, m.o)
			}
		}
		var best Plan
		best.Value = math.Inf(-1)
		for _, c := range cands {
			if !allowed(c) {
				continue
			}
			o, v, err := pl.Improve(c, allowed)
			if err != nil {
				return nil, err
			}
			found = append(found, o)
			if v > best.Value {
				best = Plan{Order: o, Value: v}
			}
		}
		if best.Order == nil {
			break
		}
		_, best.Steps, err = pl.Value(best.Order)
		if err != nil {
			return nil, err
		}
		taken[head(best.Order)] = true
		plans = append(plans, best)
		logf("staging: plan %d found", k+1)
	}
	return plans, nil
}

func cmpF(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

// Spent is the money a schedule commits within the horizon, millions.
func (pl *Planner) Spent(steps []Step) float64 {
	var m float64
	for _, s := range steps {
		if !math.IsInf(s.Open, 1) {
			m += s.Cost
		}
	}
	return m
}
