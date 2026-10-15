package rail

import (
	"math"
	"testing"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/rail/stage"
)

func TestNormIgnoresCaseAndPunctuation(t *testing.T) {
	for _, c := range [][2]string{{"Mt Vernon Sq", "MT VERNON SQ"}, {"Dupont - Farragut", "dupont farragut"}, {"Bailey's Crossroads", "Bailey s Crossroads"}} {
		if Norm(c[0]) != Norm(c[1]) {
			t.Errorf("Norm(%q) = %q, Norm(%q) = %q", c[0], Norm(c[0]), c[1], Norm(c[1]))
		}
	}
	if Norm("Landmark") == Norm("Landmark (2)") {
		t.Error("a numbered duplicate must stay distinct")
	}
}

func TestRunTime(t *testing.T) {
	c := Class{MaxKmh: 90, Accel: 0.8, Dwell: 40}
	v := 25.0
	// Long enough to cruise: d/v + v/a + dwell.
	if got, want := c.runTime(3000), 3000/v+v/0.8+40; math.Abs(got-want) > 1e-9 {
		t.Errorf("3 km: %v, want %v", got, want)
	}
	// Too short to reach top speed: accelerate half way, brake the rest.
	if got, want := c.runTime(400), 2*math.Sqrt(400/0.8)+40; math.Abs(got-want) > 1e-9 {
		t.Errorf("400 m: %v, want %v", got, want)
	}
	if c.runTime(781) > c.runTime(782) {
		t.Error("run time must grow with distance across the cruise threshold")
	}
}

func TestRegistryMerges(t *testing.T) {
	r := NewRegistry(400)
	r.addExisting("STN_A", "Alpha", []geo.XY{{X: 0, Y: 0}})
	r.addExisting("STN_B", "Beta", []geo.XY{{X: 250, Y: 0}}) // existing stations never merge
	if len(r.St) != 2 {
		t.Fatalf("existing stations merged: %d", len(r.St))
	}
	near := r.Add("Alpha Plaza", "plan", geo.XY{X: -100})
	if near.Name != "Alpha" || r.Find("Alpha Plaza") != near {
		t.Errorf("a plan station 100 m away should join Alpha, got %s", near.Name)
	}
	if p := near.PtFor("Alpha Plaza"); p != (geo.XY{X: -100}) {
		t.Errorf("the joining line keeps its own platform point, got %v", p)
	}
	same := r.Add("Beta", "plan", geo.XY{X: 950}) // 700 m, but the same name
	if same.Name != "Beta" {
		t.Errorf("same name within 1 km should join, got %s", same.Name)
	}
	far := r.Add("Alpha", "plan", geo.XY{X: 5000})
	if far.Name != "Alpha (2)" {
		t.Errorf("a far station with a taken name should be renamed, got %q", far.Name)
	}
}

// A two-line network: A-B-C on one line, B-D on another, 1 km apart, both every 10
// min. A trip A->D waits 5 min, rides, transfers at B (5 min wait + penalty).
func TestRouteTransfersAndCommonLines(t *testing.T) {
	p := Params{WalkSpeed: 1.3, TransferPenalty: 5, TransferWalk: 0, Detour: 1.3}
	r := NewRegistry(0)
	for i, n := range []string{"A", "B", "C", "D"} {
		r.addExisting(n, n, []geo.XY{{X: float64(i) * 1000}})
	}
	st := func(n string) *Station { return r.Find(n) }
	svc := func(name string, head float64, stops ...string) *Svc {
		s := &Svc{Name: name, Class: "heavy"}
		for _, n := range stops {
			s.Stops = append(s.Stops, st(n))
			s.Pos = append(s.Pos, st(n).Pt)
			s.Head = append(s.Head, head)
		}
		for range len(stops) - 1 {
			s.Run = append(s.Run, 120)
			s.How = append(s.How, "drawn")
		}
		return s
	}
	n := &Net{Svcs: []*Svc{svc("one", 10, "A", "B", "C"), svc("two", 10, "B", "D")}, Used: make([]bool, 4)}
	n.mark()
	T := n.Route(p, 4)
	a, c, d := st("A").ID, st("C").ID, st("D").ID
	if got, want := T.Sec[a][c], 300.0+240; got != want {
		t.Errorf("A->C one seat: %v s, want %v", got, want)
	}
	if got, want := T.Sec[a][d], 300.0+120+300+300+120; got != want || T.Transfers[a][d] != 1 {
		t.Errorf("A->D: %v s with %d transfers, want %v with 1", got, T.Transfers[a][d], want)
	}

	// Two services over the same A-B-C, each every 10 min: within it a rider takes
	// whichever comes first, so the wait halves.
	b := &Builder{Reg: r, P: p}
	n2 := &Net{Svcs: []*Svc{svc("x", 10, "A", "B", "C"), svc("y", 10, "A", "B", "C")}, Used: make([]bool, 4)}
	if err := b.addCommon(n2); err != nil {
		t.Fatal(err)
	}
	n2.mark()
	if n2.Common != 1 {
		t.Fatalf("want one combined service, got %d", n2.Common)
	}
	if got, want := n2.Route(p, 4).Sec[a][c], 150.0+240; got != want {
		t.Errorf("A->C on common lines: %v s, want %v (2.5 min wait)", got, want)
	}
}

func TestExpandVariants(t *testing.T) {
	c := &Config{
		Params: Params{Walk: 800, WalkSpeed: 1.3, Headline: 45, Classes: map[string]Class{"heavy": {}}},
		Scenarios: []Scenario{{Name: "plan", Services: []Service{
			{Name: "R", Class: "heavy", Headway: 5, Stations: []string{"A", "B", "C"}},
			{Name: "L", Class: "heavy", Headway: 5, Stations: []string{"C", "D"}},
		}}},
		Variants: []Variant{{Name: "no L, no C", From: "plan", DropServices: []string{"L"}, DropStations: []string{"c"}}},
	}
	if err := c.check(); err != nil {
		t.Fatal(err)
	}
	all := c.Expand()
	v := all[len(all)-1]
	if len(v.Services) != 1 || len(v.Services[0].Stations) != 2 || v.Services[0].Stations[1] != "B" {
		t.Errorf("variant services: %+v", v.Services)
	}
	if len(c.Scenarios[0].Services[0].Stations) != 3 {
		t.Error("expanding a variant changed its parent")
	}
}

// Residents and jobs at different access times count pair by pair: adding people who
// arrive by a long bus ride must not push a station's walkers over the threshold.
func TestPairsWithinUsesEachAccessTime(t *testing.T) {
	c := &Catch{
		PopMin:  [][]float64{{0, 0, 0, 0, 0, 10, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 5}, nil}, // 10 at 5 min, 5 at 18 min
		JobsCum: [][]float64{nil, {0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0}},
	}
	jobs := make([]float64, 19)
	for k := 3; k < 19; k++ {
		jobs[k] = 100 // 100 jobs at 3 min egress
	}
	c.JobsCum[1] = jobs
	// 30 min threshold, 20 min ride: 10 min left. Walkers (5.5) + egress (3.5) fit;
	// bus riders (18.5) do not.
	if got := c.PairsWithin(0, 1, 20*60, 30); got != 10*100 {
		t.Errorf("pairs within 30: %v, want 1000", got)
	}
	if got := c.PairsWithin(0, 1, 20*60, 45); got != 15*100 {
		t.Errorf("pairs within 45: %v, want 1500", got)
	}
	if got := c.PairsWithin(0, 1, 31*60, 30); got != 0 {
		t.Errorf("a ride longer than the threshold: %v pairs", got)
	}
}

// A trip chooses where to get off: jobs reached by a short walk from one station and a
// long bus ride from another count through the quicker one, and a pair whose best plan
// never rides the train is not a rail pair.
func TestZonesPairsChooseStations(t *testing.T) {
	T := &Times{
		Sec:       [][]float64{{0, 600, 1200}, {600, 0, 600}, {1200, 600, 0}},
		Transfers: [][]int8{{0, 0, 1}, {0, 0, 0}, {1, 0, 0}},
	}
	n := &Net{Used: []bool{true, true, true}}
	z := &Zones{
		Pop:  []float64{100, 0, 0},
		Jobs: []float64{0, 10, 20},
		pop:  [][]zopt{{{st: 0, t: 300, share: 1}}, nil, nil},
		jobs: [][]zopt{nil,
			{{st: 1, t: 1500, share: 1}, {st: 2, t: 120, share: 1}}, // bus from 1, or walk from 2
			{{st: 0, t: 200, share: 1}}},                            // next to the origin's own station
	}
	pairs, one := z.Pairs(n, T, []float64{30}, 30)
	// Zone 1: via station 2: 300 + 1200 + 120 = 27 min ≤ 30 (via 1 would be 40). Zone 2
	// is reached without riding: not counted.
	if pairs[0] != 100*10 {
		t.Errorf("pairs: %v, want 1000", pairs[0])
	}
	if one != 0 {
		t.Errorf("the only rail pair needs a transfer; one-seat share %v", one)
	}
}

// While a circle line is part built it runs as an open line over its built arcs, and
// a project's stations come off only the services it names.
func TestStagingScenario(t *testing.T) {
	plan := Scenario{Name: "plan", Services: []Service{
		{Name: "Loop", Class: "light", Headway: 4, Ring: true, Stations: []string{"A", "B", "C", "D", "E", "F"}},
		{Name: "Blue", Class: "heavy", Headway: 6, Stations: []string{"X", "B", "Y", "Z"}},
	}}
	s := &Staging{Projects: []Project{
		{Project: stage.Project{Name: "north", Km: 5}, Arc: &Arc{Service: "Loop", From: "B", To: "E"}},
		{Project: stage.Project{Name: "south", Km: 5}, Arc: &Arc{Service: "Loop", From: "E", To: "B"}},
		{Project: stage.Project{Name: "pike", Km: 5}, Unbuilt: Change{DropFrom: map[string][]string{"Blue": {"B", "Y"}}}},
	}}
	got := s.Scenario(plan, map[string]bool{"south": true})
	if len(got.Services) != 2 {
		t.Fatalf("services: %+v", got.Services)
	}
	loop := got.Services[0]
	if loop.Ring || len(loop.Stations) != 4 || loop.Stations[0] != "E" || loop.Stations[3] != "B" {
		t.Errorf("south arc alone should run E F A B as an open line, got %v ring=%v", loop.Stations, loop.Ring)
	}
	if b := got.Services[1].Stations; len(b) != 2 || b[1] != "Z" {
		t.Errorf("unbuilt pike should drop B and Y from Blue only, got %v", b)
	}
	all := s.Scenario(plan, map[string]bool{"north": true, "south": true, "pike": true})
	if !all.Services[0].Ring || len(all.Services[0].Stations) != 6 {
		t.Errorf("both arcs built should restore the ring, got %+v", all.Services[0])
	}
	none := s.Scenario(plan, map[string]bool{})
	if len(none.Services) != 1 || none.Services[0].Name != "Blue" {
		t.Errorf("no arcs built should drop the loop, got %+v", none.Services)
	}
}

// Capacity: services sharing a trunk split it; a turn on a line another runs through
// is a pocket track; an express shares the locals' track; classes never share.
func TestAllocateCapacity(t *testing.T) {
	r := NewRegistry(0)
	for _, s := range []struct {
		n    string
		x, y float64
	}{{"S1", -1000, 0}, {"S2", -1000, 500}, {"S3", -1000, -500}, {"T1", 0, 0}, {"T2", 1000, 0}, {"T3", 2000, 0}, {"E1", 3000, 0}, {"E2", 3000, 500}, {"E3", 3000, -500}} {
		r.addExisting(s.n, s.n, []geo.XY{{X: s.x, Y: s.y}})
	}
	b := &Builder{Reg: r, P: Params{Capacity: &Capacity{TrunkTph: 24, TerminalTph: 15, PocketTph: 7.5}}}
	svc := func(name, class string, express bool, stops ...string) *Svc {
		s := &Svc{Name: name, Class: class, Express: express}
		for _, n := range stops {
			s.Stops = append(s.Stops, r.Find(n))
			s.Head = append(s.Head, 0)
		}
		return s
	}
	tied := func(s *Svc, with string) *Svc { s.TPHWith = with; return s }
	cases := []struct {
		name string
		svcs []*Svc
		want []float64
	}{
		{"three on a trunk", []*Svc{
			svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"),
			svc("y", "heavy", false, "S2", "T1", "T2", "T3", "E2"),
			svc("z", "heavy", false, "S3", "T1", "T2", "T3", "E3")}, []float64{8, 8, 8}},
		{"pocket turn", []*Svc{
			svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"),
			svc("p", "heavy", false, "S2", "T1", "T2")}, []float64{15, 7.5}},
		{"express on the locals' track", []*Svc{
			svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"),
			svc("y", "heavy", false, "S3", "T1", "T2", "T3", "E3"),
			svc("e", "heavy", true, "S2", "T1", "T3", "E2")}, []float64{8, 8, 8}},
		{"not marked express", []*Svc{
			svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"),
			svc("y", "heavy", false, "S3", "T1", "T2", "T3", "E3"),
			svc("e", "heavy", false, "S2", "T1", "T3", "E2")}, []float64{12, 12, 15}},
		// Today's Green and Yellow: two Green branches and half of Yellow turn at S1
		// (Greenbelt), the other half of Yellow on a pocket track at T2 (Mt Vernon Sq).
		{"half a line turning short", []*Svc{
			svc("g1", "heavy", false, "E1", "T3", "T2", "T1", "S1"),
			svc("g2", "heavy", false, "E2", "T3", "T2", "T1", "S1"),
			svc("y", "heavy", false, "E3", "T3", "T2"),
			tied(svc("y on", "heavy", false, "E3", "T3", "T2", "T1", "S1"), "y")}, []float64{5, 5, 5, 5}},
		{"light metro on its own track", []*Svc{
			svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"),
			svc("y", "heavy", false, "S2", "T1", "T2", "T3", "E2"),
			svc("l", "light", false, "S3", "T1", "T2", "T3", "E3")}, []float64{12, 12, 15}},
	}
	for _, c := range cases {
		if err := b.allocate(c.svcs); err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		for i, sv := range c.svcs {
			if math.Abs(sv.TPH-c.want[i]) > 1e-9 || math.Abs(sv.Head[0]-60/c.want[i]) > 1e-9 {
				t.Errorf("%s: %s runs %v tph (%s), want %v", c.name, sv.Name, sv.TPH, sv.Limit, c.want[i])
			}
		}
	}
	if p := svc("p", "heavy", false, "S2", "T1", "T2"); b.allocate([]*Svc{svc("x", "heavy", false, "S1", "T1", "T2", "T3", "E1"), p}) == nil && p.Ends[1] != "pocket track at T2" {
		t.Errorf("p's ends: %v", p.Ends)
	}
}
