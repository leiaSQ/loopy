package stage

import (
	"math"
	"strings"
	"testing"
)

// sumEval scores a set as the sum of its projects' weights.
type sumEval []float64

func (e sumEval) Pairs(mask uint32, year int) (float64, error) {
	v := 1.0
	for i, w := range e {
		if mask&(1<<i) != 0 {
			v += w
		}
	}
	return v, nil
}

func near(t *testing.T, what string, got, want float64) {
	t.Helper()
	if math.Abs(got-want) > 1e-6 {
		t.Errorf("%s = %.4f, want %.4f", what, got, want)
	}
}

func planner(t *testing.T, p Params, ps []Project, costs *Costs) *Planner {
	t.Helper()
	pl, err := New(p, ps, costs, sumEval(make([]float64, len(ps))))
	if err != nil {
		t.Fatal(err)
	}
	return pl
}

func TestSimulateOneTeamNoDesign(t *testing.T) {
	pl := planner(t, Params{KmPerYear: 5, Years: 20, Teams: 1},
		[]Project{{Name: "a", Km: 5}, {Name: "b", Km: 10}, {Name: "c", Km: 2.5}}, nil)
	s := pl.Simulate([]int{0, 1, 2})
	near(t, "a opens", s[0].Open, 1)
	near(t, "b opens", s[1].Open, 3)
	near(t, "c opens", s[2].Open, 3.5)
}

func TestSimulatePausesForMoney(t *testing.T) {
	costs := &Costs{PerKm: map[string]float64{"x": 100}}
	pl := planner(t, Params{KmPerYear: 5, Years: 20, Teams: 1, Budget: &Budget{PerCycle: 500, CycleYears: 6}},
		[]Project{{Name: "a", Km: 10, Build: []Build{{Type: "x", Km: 10}}}}, costs)
	s := pl.Simulate([]int{0})
	near(t, "opens", s[0].Open, 7) // 5 km in year one, nothing left until year 6
	near(t, "waited", s[0].Waited, 5)
	if len(s[0].Paused) != 1 {
		t.Fatalf("paused spans %v", s[0].Paused)
	}
	near(t, "pause from", s[0].Paused[0].From, 1)
	near(t, "pause to", s[0].Paused[0].To, 6)
}

func TestSimulateTwoTeamsDesignWhileBuilding(t *testing.T) {
	pl := planner(t, Params{KmPerYear: 5, Years: 20, Teams: 2, DesignYears: 2},
		[]Project{{Name: "a", Km: 5}, {Name: "b", Km: 5}, {Name: "c", Km: 5}}, nil)
	s := pl.Simulate([]int{0, 1, 2})
	if s[0].Team != 0 || s[1].Team != 1 || s[2].Team != 0 {
		t.Fatalf("teams %d %d %d, want A B A", s[0].Team, s[1].Team, s[2].Team)
	}
	near(t, "b designed alongside a", s[1].DesignStart, 0)
	near(t, "b waits for the track crew", s[1].BuildStart, 3)
	near(t, "b opens", s[1].Open, 4)
	near(t, "team A designs c once a opens", s[2].DesignStart, 3)
	near(t, "c opens", s[2].Open, 6)
}

func TestSimulateNoTrackBuildsBesideTrack(t *testing.T) {
	pl := planner(t, Params{KmPerYear: 5, Years: 20, Teams: 2},
		[]Project{{Name: "infill", BuildYears: 3}, {Name: "line", Km: 10}}, nil)
	s := pl.Simulate([]int{0, 1})
	near(t, "infill opens", s[0].Open, 3)
	near(t, "line not held up", s[1].Open, 2)
}

func TestSimulateWaitsForPrerequisite(t *testing.T) {
	pl := planner(t, Params{KmPerYear: 5, Years: 20, Teams: 2},
		[]Project{{Name: "a", Km: 10}, {Name: "b", Km: 1, After: []string{"a"}}}, nil)
	s := pl.Simulate([]int{0, 1})
	near(t, "b builds once a opens", s[1].BuildStart, 2)
}

func TestBestPlansDifferInOpening(t *testing.T) {
	ps := []Project{{Name: "a", Km: 5}, {Name: "b", Km: 5}, {Name: "c", Km: 5}, {Name: "d", Km: 5}}
	pl, err := New(Params{KmPerYear: 5, Years: 10, Teams: 1}, ps, nil, sumEval{4, 3, 2, 1})
	if err != nil {
		t.Fatal(err)
	}
	plans, err := pl.Best(Search{Plans: 3, Prefix: 2, Starts: 4, Seed: 1})
	if err != nil {
		t.Fatal(err)
	}
	if len(plans) != 3 {
		t.Fatalf("%d plans", len(plans))
	}
	if got := plans[0].Order; got[0] != 0 || got[1] != 1 {
		t.Errorf("best plan starts %v, want a b", got)
	}
	seen := map[[2]int]bool{}
	for _, p := range plans {
		k := [2]int{p.Order[0], p.Order[1]}
		if seen[k] {
			t.Errorf("two plans open with %v", k)
		}
		seen[k] = true
	}
	if plans[1].Value > plans[0].Value || plans[2].Value > plans[1].Value {
		t.Errorf("plans not in order of value: %v %v %v", plans[0].Value, plans[1].Value, plans[2].Value)
	}
	svg := pl.SVG(plans[0], Chart{ID: "t", Title: "Plan 1"})
	if !strings.HasPrefix(svg, "<svg") || !strings.Contains(svg, ">a<") {
		t.Errorf("chart lacks a project label")
	}
}

func TestTableInterpolates(t *testing.T) {
	tb := &Table{Knots: []int{2020, 2025}, Unit: 1}
	tb.Put(3, []float64{100, 150})
	if err := tb.index(); err != nil {
		t.Fatal(err)
	}
	v, _ := tb.Pairs(3, 2022)
	near(t, "2022", v, 120)
	v, _ = tb.Pairs(3, 2030)
	near(t, "2030 extrapolated", v, 200)
	tb.NoGrowth = true
	v, _ = tb.Pairs(3, 2030)
	near(t, "no growth", v, 100)
	if got := len(Masks([][]int{nil, {0}, nil})); got != 6 {
		t.Errorf("%d buildable sets of a, b-after-a, c; want 6", got)
	}
}
