package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leiaSQ/loopy/internal/access"
	"github.com/leiaSQ/loopy/internal/circuity"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

func divertCmd() *command {
	fs := flag.NewFlagSet("divert", flag.ContinueOnError)
	o := &accessOpts{}
	defineStudyFlags(fs, o)
	fs.Float64Var(&o.walk, "walk", 400, "what counts as near a stop when residents and places are grouped, m")
	loopName := fs.String("loop", "", "the loop to cut")
	region := fs.Bool("region", false, "also measure the average resident of the whole region (many minutes; without the 4 min earlier and later)")
	fs.StringVar(&o.csv, "csv", "", "write every figure, including those with the diverted route 4 min earlier and later, to this file")
	return &command{name: "divert", fs: fs, run: func(ctx context.Context, args []string) error {
		if *loopName == "" {
			return errors.New("usage: loopy divert -loop NAME [flags] [DIVERSION...] (default: every diversion in the config)")
		}
		return runDivert(ctx, o, *loopName, args, *region)
	}}
}

// defineStudyFlags are the flags `divert` and `shed` share.
func defineStudyFlags(fs *flag.FlagSet, o *accessOpts) {
	o.cm.define(fs)
	fs.StringVar(&o.dates, "date", "2026-10-14", "the service day, YYYY-MM-DD")
	fs.Float64Var(&o.maxWalk, "max-walk", access.DefaultParams.MaxWalk, "longest walk to a stop, between stops or from a stop, m. The default is 30 minutes, past which a longer limit changes nothing; a short one leaves people just beyond it no transit at all")
	fs.StringVar(&o.days, "days", "all", "archived days of RT data the loop's time comes from: all | last:N | YYYY-MM-DD[,..] | FROM..TO")
	fs.Float64Var(&o.approach, "approach", 800, "corridor length either side of the loop whose speed prices the bypass, m")
	fs.StringVar(&o.people, "people", "layer", "residents and jobs from: layer | raw (as in loopy loop)")
	fs.StringVar(&o.layerCfg, "layer-config", "layer.json", "the layer config; also says where the school and college lists are")
	fs.StringVar(&o.railCfg, "rail-config", "rail.json", "names the other bus operators' feeds (loopy rail fetch)")
	o.ridership = "off"
}

// study is a loop, one day's network, and what is needed to change it.
type study struct {
	o    *accessOpts
	date time.Time
	key  string
	p    access.Params
	net  *access.Network
	loop *cutLoop // nil without -loop
	cut  *access.Day
	// saved is the bus hours cutting the loop frees.
	saved float64
	roads *circuity.Net
}

func newStudy(ctx context.Context, o *accessOpts, loopName string) (*study, error) {
	var err error
	if o.cfg, err = o.cm.load(); err != nil {
		return nil, err
	}
	if o.walk == 0 {
		o.walk = 400
	}
	o.compare = "route"
	s := &study{o: o, p: access.DefaultParams}
	s.p.MaxWalk = o.maxWalk
	if s.date, err = time.ParseInLocation(time.DateOnly, o.dates, time.Local); err != nil {
		return nil, fmt.Errorf("-date: %w", err)
	}
	s.key = s.date.Format(time.DateOnly)
	if s.net, err = accessNetwork(o, []time.Time{s.date}, s.p); err != nil {
		return nil, err
	}
	if loopName == "" {
		return s, nil
	}
	lp, err := o.cfg.Loop(loopName)
	if err != nil {
		return nil, err
	}
	o.routes = []string{lp.Route}
	l, _, err := studyLoop(ctx, o, s.net, loopName, loopName)
	if err != nil {
		return nil, err
	}
	s.loop = &l
	day, st := access.Apply(s.net.Days[s.key], l.cuts)
	s.cut, s.saved = day, st.SavedHrs
	log.Printf("%s cut: %.1f of route %s's %.1f bus hours saved on %s", loopName, st.SavedHrs, lp.Route, st.RouteHrs, s.key)
	return s, nil
}

func (s *study) scenario(name string, d *access.Day, routes ...string) access.Scenario {
	return access.Scenario{Name: name, Days: map[string]*access.Day{s.key: d}, Routes: routes}
}

// reinvested is the loop cut with its hours run as frequency on the same route.
func (s *study) reinvested() access.Scenario {
	d, n := access.Reinvest(s.net.Days[s.key], s.cut, []string{s.loop.route}, nil)
	log.Printf("reinvested: %d more trips on route %s", n, s.loop.route)
	return s.scenario("cut, reinvested", d, s.loop.route)
}

// diverted is a route sent through the cut loop's streets.
type diverted struct {
	*config.Diversion
	lines    []*geo.Line     // by path
	detours  []access.Detour // likewise
	stats    access.DetourStats
	replaced []int32 // stops it no longer calls at
	added    [2]int  // trips the hours left over buy: on the loop's route, or on this one
	// toLoop and toSelf are the days with those hours run as trips on one or the other.
	// The bus hours are today's in both.
	toLoop, toSelf *access.Day
}

func (d *diverted) label() string {
	if d.Label != "" {
		return d.Label
	}
	return d.Name
}

func (s *study) divert(ctx context.Context, name string) (*diverted, error) {
	cd, err := s.o.cfg.Diversion(name)
	if err != nil {
		return nil, err
	}
	if s.roads == nil {
		dn, err := osm.Drive(ctx, s.o.cm.data, log.Printf)
		if err != nil {
			return nil, err
		}
		s.roads = circuity.New(dn)
	}
	speed, err := loopSpeed(s.o.cfg.Periods, s.loop.reps[0])
	if err != nil {
		return nil, err
	}
	d := &diverted{Diversion: cd}
	for _, path := range cd.Paths {
		det := access.Detour{Route: cd.Route, Dir: path.Direction, Speed: speed}
		var pts []geo.XY
		stop := func(id string) (int32, error) {
			i := s.net.StopID(id)
			if i < 0 {
				return 0, fmt.Errorf("diversion %s: stop %s is not in the timetable for %s", name, id, s.key)
			}
			pts = append(pts, s.net.Stops[i].Pts[0])
			return i, nil
		}
		if det.Leave, err = stop(path.Leave); err != nil {
			return nil, err
		}
		called := []int{}
		for _, v := range path.Via {
			if a, b, ok := strings.Cut(v, ","); ok {
				lon, err1 := strconv.ParseFloat(a, 64)
				lat, err2 := strconv.ParseFloat(b, 64)
				if err := errors.Join(err1, err2); err != nil {
					return nil, fmt.Errorf("diversion %s: %q: %w", name, v, err)
				}
				pts = append(pts, geo.ToUTM(lon, lat))
				continue
			}
			i, err := stop(v)
			if err != nil {
				return nil, err
			}
			det.Stops = append(det.Stops, i)
			called = append(called, len(pts)-1)
		}
		if det.Rejoin, err = stop(path.Rejoin); err != nil {
			return nil, err
		}
		line, at, err := s.roads.Through(pts)
		if err != nil {
			return nil, fmt.Errorf("diversion %s, direction %d: %w", name, path.Direction, err)
		}
		for _, i := range called {
			det.At = append(det.At, at[i])
		}
		det.Len = line.Length()
		d.lines, d.detours = append(d.lines, line), append(d.detours, det)
	}
	day, st := access.Divert(s.cut, d.detours)
	if st.Trips == 0 {
		return nil, fmt.Errorf("diversion %s: no trip of route %s calls at its leave and rejoin stops on %s", name, cd.Route, s.key)
	}
	d.stats = st
	d.replaced = dropped(s.cut, day, cd.Route)
	loopRoute := s.loop.route
	d.toLoop, d.added[0] = access.Reinvest(s.net.Days[s.key], day, []string{loopRoute}, map[string]float64{loopRoute: -st.AddedHrs})
	d.toSelf, d.added[1] = access.Reinvest(day, day, []string{cd.Route}, map[string]float64{cd.Route: s.saved - st.AddedHrs})
	return d, nil
}

// dropped is the stops a route calls at before and not after.
func dropped(before, after *access.Day, route string) (out []int32) {
	at := func(d *access.Day) map[int32]bool {
		m := map[int32]bool{}
		for i := range d.Trips {
			if d.Trips[i].Route == route {
				for _, c := range d.Trips[i].Calls {
					m[c.Stop] = true
				}
			}
		}
		return m
	}
	was, is := at(before), at(after)
	for i := range was {
		if !is[i] {
			out = append(out, i)
		}
	}
	slices.Sort(out)
	return out
}

// loopSpeed is how fast buses are seen to run the loop, stops included, by period: the
// speed a diversion over its streets is timed at.
func loopSpeed(periods []config.Period, rep *loop.Report) (func(time.Weekday, int32) float64, error) {
	all := slices.IndexFunc(rep.Periods, func(p loop.PeriodTimes) bool { return p.Name == "all" })
	if all < 0 || rep.Periods[all].N < fewestRuns {
		return nil, fmt.Errorf("loop %s: too few observed runs to time a diversion by (loopy poll)", rep.Loop.Name)
	}
	return func(wd time.Weekday, at int32) float64 {
		for i := range periods {
			if i != all && rep.Periods[i].N >= minRuns && periods[i].Contains(wd, int(at/60)) {
				return (rep.B - rep.A) / rep.Periods[i].LoopP50
			}
		}
		return (rep.B - rep.A) / rep.Periods[all].LoopP50
	}, nil
}

// divertRow is one scenario's figures: change against today, %, on a weekday average.
// Each has the timetable as made and with the changed route 4 minutes earlier and later.
type divertRow struct {
	name string
	d    *diverted // nil for the loop cut alone
	left string    // where the hours left over go
	v    [nMeasures][]float64
}

const (
	homesJobs   = iota // jobs reached from homes only the loop serves
	schoolsIn          // residents who can reach the schools only the loop serves
	jobsIn             // ... and the jobs
	replacedOut        // jobs reached from homes by the stops the diversion leaves
	routesJobs         // jobs reached from homes by any stop of the routes compared
	routesIn           // residents who can reach the schools by those stops
	regionJobs         // jobs reached by the average resident of the region
	nMeasures
)

var measureNames = [nMeasures]string{"loop homes: jobs", "loop schools: residents", "loop jobs: residents", "left stops: jobs", "all routes' homes: jobs", "all routes' schools: residents", "region: jobs"}

func runDivert(ctx context.Context, o *accessOpts, loopName string, names []string, region bool) error {
	s, err := newStudy(ctx, o, loopName)
	if err != nil {
		return err
	}
	if len(names) == 0 {
		for _, d := range o.cfg.Diversions {
			names = append(names, d.Name)
		}
	}
	route := s.loop.route
	scen := []access.Scenario{{Name: "today"}, s.scenario("cut", s.cut, route), s.reinvested()}
	rows := []*divertRow{{name: "loop cut"}, {name: "loop cut, reinvested"}}
	at := [][]int{{1}, {2}} // each row's scenarios
	for i := range rows {
		for _, by := range []int32{-240, 240} {
			at[i] = append(at[i], len(scen))
			scen = append(scen, s.scenario("", access.Shift(scen[i+1].Days[s.key], route, by), route))
		}
	}
	routes := []string{route}
	for _, n := range names {
		d, err := s.divert(ctx, n)
		if err != nil {
			return err
		}
		if !slices.Contains(routes, d.Route) {
			routes = append(routes, d.Route)
		}
		for _, x := range []struct {
			day  *access.Day
			left string
		}{{d.toLoop, route}, {d.toSelf, d.Route}} {
			rows = append(rows, &divertRow{name: d.Name, d: d, left: x.left})
			at = append(at, []int{len(scen), len(scen) + 1, len(scen) + 2})
			for _, by := range []int32{0, -240, 240} {
				scen = append(scen, s.scenario("", access.Shift(x.day, d.Route, by), route, d.Route))
			}
		}
	}

	streets, err := osm.Load(ctx, o.cm.data, log.Printf)
	if err != nil {
		return err
	}
	blocks := allBlocks(&o.mapOpts)
	if blocks == nil {
		return errors.New("divert needs the Census layers (loopy fetch census)")
	}
	homes, dests := access.People(blocks, 150)
	places, err := accessPlaces(ctx, o)
	if err != nil {
		return err
	}
	dests = append(dests, places...)
	walk := walkshed.Build(streets)
	windows := accessWindows([]time.Time{s.date})
	// Every stop of the routes compared, today or diverted.
	var stops []int32
	for _, sc := range scen {
		if d := sc.Days[s.key]; d != nil {
			stops = append(stops, dropped(d, &access.Day{}, route)...)
			for _, r := range routes[1:] {
				stops = append(stops, dropped(d, &access.Day{}, r)...)
			}
		}
	}
	stops = append(stops, s.loop.stops...)
	slices.Sort(stops)
	stops = slices.Compact(stops)
	by := func(p geo.XY, stops []int32) bool {
		return slices.ContainsFunc(stops, func(i int32) bool { return geo.Dist(s.net.Stops[i].Pts[0], p) <= o.walk })
	}
	beside := slices.DeleteFunc(slices.Clone(homes), func(h access.Origin) bool { return !by(h.Pt, stops) })
	res, err := access.Run(ctx, s.net, walk, beside, dests, windows, scen, s.p, log.Printf)
	if err != nil {
		return err
	}
	near := slices.DeleteFunc(slices.Clone(dests), func(d access.Dest) bool {
		switch d.Kind {
		case access.Schools:
			return !by(d.Pt, stops)
		case access.Jobs:
			return !by(d.Pt, s.loop.stops)
		}
		return true
	})
	back, err := access.Served(ctx, s.net, walk, homes, near, windows, scen, s.p, log.Printf)
	if err != nil {
		return err
	}

	only := res.Only("", s.loop.stops, s.loop.rest, o.walk)
	backOnly := back.Only("", s.loop.stops, s.loop.rest, o.walk)
	groups := [nMeasures]struct {
		r    *access.Result
		g    access.Group
		kind int
	}{
		homesJobs:  {res, only, access.Jobs},
		schoolsIn:  {back, back.OfKind(backOnly, access.Schools), access.Residents},
		jobsIn:     {back, back.OfKind(backOnly, access.Jobs), access.Residents},
		routesJobs: {res, res.Near("", stops, o.walk), access.Jobs},
		routesIn:   {back, back.OfKind(back.Near("", stops, o.walk), access.Schools), access.Residents},
	}
	wk := res.WindowsWhere(access.Window.Weekday)
	if len(wk) == 0 {
		wk = []int{0}
	}
	for i, row := range rows {
		for m := range row.v {
			x := groups[m]
			if x.r == nil && m != replacedOut {
				continue
			}
			if m == replacedOut {
				if row.d == nil {
					continue
				}
				x.r, x.g, x.kind = res, res.Near("", row.d.replaced, o.walk), access.Jobs
			}
			was := x.r.Mean(0, x.g, wk, x.kind)
			if was == 0 {
				continue
			}
			for _, k := range at[i] {
				row.v[m] = append(row.v[m], 100*(x.r.Mean(k, x.g, wk, x.kind)/was-1))
			}
		}
	}
	if region {
		few := []access.Scenario{scen[0]}
		for i := range rows {
			few = append(few, scen[at[i][0]])
		}
		all, err := access.Run(ctx, s.net, walk, homes, dests, windows, few, s.p, log.Printf)
		if err != nil {
			return err
		}
		g := all.Groups()[0]
		was := all.Mean(0, g, wk, access.Jobs)
		for i, row := range rows {
			row.v[regionJobs] = []float64{100 * (all.Mean(i+1, g, wk, access.Jobs)/was - 1)}
		}
	}
	size := func(m int) float64 { return groups[m].g.Pop }
	fmt.Printf("%s cut, and another route sent through its streets: change against today, weekday average, within 60 minutes\n", loopName)
	fmt.Printf("every row runs the bus hours of today (%s %s), except the loop cut without reinvestment, which saves %.1f\n", route, s.key, s.saved)
	fmt.Printf("loop homes: %.0f residents near only the loop's stops; loop schools and jobs: the %.0f schools and %.0f jobs there\n", size(homesJobs), size(schoolsIn), size(jobsIn))
	fmt.Printf("all routes: %.0f residents and %.0f schools within %.0f m of any stop of %s\n", size(routesJobs), size(routesIn), o.walk, strings.Join(routes, ", "))
	fmt.Printf("(±): half the range when the changed route also runs 4 min earlier and 4 min later; the figure is the mean of the three\n\n")
	printDivert(os.Stdout, rows)
	fmt.Println()
	for _, row := range rows {
		if d := row.d; d != nil && row.left == route {
			g := res.Near("", d.replaced, o.walk)
			fmt.Printf("%s: %s\n   %.1f and %.1f km, %.1f min a trip added on average, %.1f bus hours a day; %.0f residents near the %d stops it leaves\n",
				d.Name, d.label(), d.detours[0].Len/1000, d.detours[len(d.detours)-1].Len/1000, 60*d.stats.AddedHrs/float64(d.stats.Trips), d.stats.AddedHrs, g.Pop, len(d.replaced))
		}
	}
	if o.csv == "" {
		return nil
	}
	return writeDivertCSV(o.csv, rows)
}

func mid(v []float64) (mean, half float64) {
	for _, x := range v {
		mean += x / float64(len(v))
	}
	return mean, (slices.Max(v) - slices.Min(v)) / 2
}

func printDivert(w io.Writer, rows []*divertRow) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintf(tw, "scenario\tspare hours to\textra trips\t%s\t\n", strings.Join(measureNames[:], "\t"))
	for _, r := range rows {
		left, trips := "", ""
		if r.d != nil {
			left, trips = r.left, fmt.Sprintf("%+d", r.d.added[0])
			if r.left == r.d.Route {
				trips = fmt.Sprintf("%+d", r.d.added[1])
			}
		}
		fmt.Fprintf(tw, "%s\t%s\t%s\t", r.name, left, trips)
		for m, v := range r.v {
			if len(v) == 0 {
				fmt.Fprint(tw, "-\t")
				continue
			}
			mean, half := mid(v)
			if m == regionJobs {
				fmt.Fprintf(tw, "%+.3f%%\t", mean)
				continue
			}
			fmt.Fprintf(tw, "%+.1f%% (±%.1f)\t", mean, half)
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()
}

func writeDivertCSV(path string, rows []*divertRow) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"scenario", "spare_hours_to", "measure", "as_timetabled_pct", "earlier_4min_pct", "later_4min_pct"})
	for _, r := range rows {
		for m, v := range r.v {
			if len(v) == 0 {
				continue
			}
			line := []string{r.name, r.left, measureNames[m], "", "", ""}
			for i, x := range v {
				line[3+i] = fmt.Sprintf("%.4f", x)
			}
			_ = w.Write(line)
		}
	}
	w.Flush()
	return w.Error()
}
