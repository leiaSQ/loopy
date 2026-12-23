package main

import (
	"context"
	"encoding/csv"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leiaSQ/loopy/internal/access"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/layer"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/rail"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

type accessOpts struct {
	mapOpts
	dates   string
	maxWalk float64
	csv     string
	sample  int
	tex     string
	check   bool
	near    bool
	total   bool
	railCfg string
}

func accessCmd() *command {
	fs := flag.NewFlagSet("access", flag.ContinueOnError)
	o := &accessOpts{}
	o.cm.define(fs)
	fs.StringVar(&o.dates, "dates", "2026-10-14,2026-10-24,2026-10-25", "service days to measure: a weekday, a Saturday and a Sunday, YYYY-MM-DD, comma-separated")
	fs.Float64Var(&o.maxWalk, "max-walk", 800, "longest walk to a stop, between stops or from a stop, m; walking the whole way is limited only by the time budget")
	fs.StringVar(&o.days, "days", "all", "archived days of RT data the loops' time costs come from: all | last:N | YYYY-MM-DD[,..] | FROM..TO")
	fs.Float64Var(&o.walk, "walk", 400, "what counts as living near a stop when residents are grouped, m")
	fs.Float64Var(&o.approach, "approach", 800, "corridor length either side of the loop whose speed prices the bypass, m")
	fs.StringVar(&o.people, "people", "layer", "residents and jobs from: layer | raw (as in loopy loop)")
	fs.StringVar(&o.layerCfg, "layer-config", "layer.json", "the layer config; also says where the school and college lists are")
	fs.StringVar(&o.railCfg, "rail-config", "rail.json", "names the other bus operators' feeds (loopy rail fetch)")
	fs.IntVar(&o.sample, "sample", 1, "measure only every Nth square kilometre, for a quick look; averages are then of those places alone")
	fs.StringVar(&o.csv, "csv", "", "write every average (scenario, group, window, destination, budget) to this file")
	fs.BoolVar(&o.total, "total", true, "with several loops, also measure cutting all of them at once")
	fs.BoolVar(&o.near, "near", false, "measure only the people near no stop of the route but the loop's: each loop cut, cut and reinvested, and the -check shifts beside them, in minutes instead of an hour; -tex then writes that one table")
	fs.BoolVar(&o.check, "check", false, "instead of cutting loops, run each one's whole route 4 minutes earlier, then later: how much that moves the averages is chance connections, and smaller changes from a cut mean nothing")
	fs.StringVar(&o.tex, "tex", "", "write the summary tables as LaTeX (needs booktabs) to this file")
	return &command{name: "access", fs: fs, run: func(ctx context.Context, args []string) error {
		if len(args) == 0 {
			return errors.New("usage: loopy access [flags] NAME[=LABEL]...; names are the config's loops")
		}
		return runAccess(ctx, o, args)
	}}
}

// cutLoop is one loop under study, both directions together.
type cutLoop struct {
	label string
	route string
	cuts  []access.Cut
	stops []int32 // stops only the loop serves
	rest  []int32 // the route's others
}

func runAccess(ctx context.Context, o *accessOpts, args []string) error {
	var err error
	if o.cfg, err = o.cm.load(); err != nil {
		return err
	}
	o.compare = "route"
	var dates []time.Time
	for s := range strings.SplitSeq(o.dates, ",") {
		d, err := time.ParseInLocation(time.DateOnly, strings.TrimSpace(s), time.Local)
		if err != nil {
			return fmt.Errorf("-dates: %w", err)
		}
		dates = append(dates, d)
	}
	p := access.DefaultParams
	p.MaxWalk = o.maxWalk

	net, err := accessNetwork(o, dates, p)
	if err != nil {
		return err
	}
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		lp, err := o.cfg.Loop(name)
		if err != nil {
			return err
		}
		o.routes = append(o.routes, lp.Route)
	}
	slices.Sort(o.routes)
	o.routes = slices.Compact(o.routes)

	var loops []cutLoop
	done := map[string]bool{}
	for _, a := range args {
		name, label, ok := strings.Cut(a, "=")
		if !ok {
			label = name
		}
		if done[name] {
			log.Printf("%s: already measured as another loop's other direction", name)
			continue
		}
		l, names, err := studyLoop(ctx, o, net, name, label)
		if err != nil {
			return err
		}
		for _, n := range names {
			done[n] = true
		}
		loops = append(loops, l)
	}

	streets, err := osm.Load(ctx, o.cm.data, log.Printf)
	if err != nil {
		return err
	}
	blocks := allBlocks(&o.mapOpts)
	if blocks == nil {
		return errors.New("access needs the Census layers (loopy fetch census)")
	}
	origins, dests := access.People(blocks, 150)
	if o.sample > 1 {
		origins = slices.DeleteFunc(origins, func(x access.Origin) bool {
			return (int(x.Pt.X/1000)*7+int(x.Pt.Y/1000)*13)%o.sample != 0
		})
	}
	if o.near && (o.check || o.csv != "" || o.sample > 1) {
		return errors.New("-near includes -check and does not go with -csv or -sample")
	}
	byStops := func(loops []cutLoop) []access.Origin {
		var stops []geo.XY
		for _, l := range loops {
			for _, s := range l.stops {
				stops = append(stops, net.Stops[s].Pts...)
			}
		}
		return slices.DeleteFunc(slices.Clone(origins), func(x access.Origin) bool {
			return !slices.ContainsFunc(stops, func(s geo.XY) bool { return math.Hypot(s.X-x.Pt.X, s.Y-x.Pt.Y) <= o.walk })
		})
	}
	places, err := accessPlaces(ctx, o)
	if err != nil {
		return err
	}
	dests = append(dests, places...)

	// Scenarios: today, each loop cut, each cut with its hours run as frequency, and all.
	today := access.Scenario{Name: "today"}
	scen := []access.Scenario{today}
	add := func(name string, ls []cutLoop) {
		var cuts []access.Cut
		var routes []string
		for _, l := range ls {
			cuts = append(cuts, l.cuts...)
			if !slices.Contains(routes, l.route) {
				routes = append(routes, l.route)
			}
		}
		cut := access.Scenario{Name: name + ": cut", Days: map[string]*access.Day{}, Routes: routes}
		more := access.Scenario{Name: name + ": cut and reinvested", Days: map[string]*access.Day{}, Routes: routes}
		for _, d := range dates {
			key := d.Format(time.DateOnly)
			day, st := access.Apply(net.Days[key], cuts)
			cut.Days[key] = day
			more.Days[key], st.Added = access.Reinvest(net.Days[key], day, routes)
			log.Printf("%s, %s: %d trips changed (%d held at the fastest bypass), %.1f of %.1f bus hours saved, which run %d more trips",
				name, d.Format("Mon 2006-01-02"), st.Trips, st.Floored, st.SavedHrs, st.RouteHrs, st.Added)
		}
		scen = append(scen, cut, more)
	}
	shifts := func(loops []cutLoop) {
		for _, l := range loops {
			for _, by := range []int32{-240, 240} {
				sc := access.Scenario{Name: l.route, Days: map[string]*access.Day{}, Routes: []string{l.route}}
				for key, d := range net.Days {
					sc.Days[key] = access.Shift(d, l.route, by)
				}
				scen = append(scen, sc)
			}
		}
	}
	if o.check {
		loops = slices.CompactFunc(loops, func(a, b cutLoop) bool { return a.route == b.route })
		shifts(loops)
	} else if !o.near {
		for _, l := range loops {
			add(l.label, []cutLoop{l})
		}
	}
	walk := walkshed.Build(streets)
	if o.near {
		var rows []onlyRow
		for ls := range slices.Chunk(loops, nearBatch) { // a run holds at most 64 scenarios
			scen = []access.Scenario{today}
			for _, l := range ls {
				add(l.label, []cutLoop{l})
			}
			shifts(ls)
			res, err := access.Run(ctx, net, walk, byStops(ls), dests, accessWindows(dates), scen, p, log.Printf)
			if err != nil {
				return err
			}
			rows = append(rows, onlyRows(o, res, ls)...)
		}
		printOnly(os.Stdout, o, rows)
		if o.tex == "" {
			return nil
		}
		return os.WriteFile(o.tex, []byte(onlyTeX(o, rows)), 0o644)
	}
	if len(loops) < 2 {
		o.total = false
	}
	if o.total && !o.check {
		add("All of them", loops)
	}

	res, err := access.Run(ctx, net, walk, origins, dests, accessWindows(dates), scen, p, log.Printf)
	if err != nil {
		return err
	}
	log.Printf("access: %.0f%% of scenario runs could not differ from today and were reused; %d destinations are off the street network", 100*res.Reused, res.Unplaced)
	if o.check {
		printCheck(os.Stdout, o, res, loops)
		return nil
	}
	printAccess(os.Stdout, o, res, loops)
	if o.tex != "" {
		if err := os.WriteFile(o.tex, []byte(accessTeX(o, res, loops)), 0o644); err != nil {
			return err
		}
		log.Printf("wrote %s", o.tex)
	}
	if o.csv != "" {
		return writeAccessCSV(o.csv, o, res, loops)
	}
	return nil
}

// accessWindows are two-hour spreads of departures: four on each weekday given, one in
// the middle of each weekend day.
func accessWindows(dates []time.Time) []access.Window {
	h := func(d time.Time, name string, from int32) access.Window {
		return access.Window{Name: name, Date: d, From: from * 3600, To: (from + 2) * 3600}
	}
	var out []access.Window
	for _, d := range dates {
		switch d.Weekday() {
		case time.Saturday, time.Sunday:
			out = append(out, h(d, d.Weekday().String()+" 12-2pm", 12))
		default:
			out = append(out, h(d, "Weekday 7-9am", 7), h(d, "Weekday 11am-1pm", 11), h(d, "Weekday 4-6pm", 16), h(d, "Weekday 8-10pm", 20))
		}
	}
	return out
}

// accessNetwork loads every operator's timetable for the dates.
func accessNetwork(o *accessOpts, dates []time.Time, p access.Params) (*access.Network, error) {
	net := access.NewNetwork()
	add := func(name, prefix string, f *gtfs.Feed, st []gtfs.Station) {
		if sub := net.Add(f, prefix, dates, st, p); len(sub) > 0 {
			log.Printf("%s: its calendar does not cover %d of the dates; used its own typical days instead", name, len(sub))
		}
	}
	f, err := loadFeed(o.cm.data, dates[0].Format(time.DateOnly), nil, true)
	if err != nil {
		return nil, err
	}
	add("WMATA bus", "", f, nil)
	path := gtfs.RailPath(o.cm.data)
	st, err := gtfs.LoadStations(path)
	if err != nil {
		return nil, err
	}
	if f, err = gtfs.Load(path, nil, true); err != nil {
		return nil, err
	}
	add("Metrorail", "rail:", f, st)
	rc, err := rail.Load(o.railCfg)
	if err != nil {
		return nil, err
	}
	if rc.Params.Feeder != nil {
		for _, src := range rc.Params.Feeder.Feeds {
			f, err := gtfs.Load(rail.FeedPath(o.cm.data, src.Name), nil, true)
			if err != nil {
				return nil, fmt.Errorf("%s: %w (run: loopy rail fetch)", src.Name, err)
			}
			add(src.Name, src.Name+":", f, nil)
		}
	}
	return net, nil
}

func accessPlaces(ctx context.Context, o *accessOpts) ([]access.Dest, error) {
	lc, err := layer.LoadConfig(o.layerCfg)
	if err != nil {
		return nil, err
	}
	schools, colleges, err := layer.EducationPlaces(lc, o.cm.data)
	if err != nil {
		return nil, err
	}
	shops, err := osm.Places(ctx, o.cm.data, log.Printf)
	if err != nil {
		return nil, err
	}
	var out []access.Dest
	n := make([]int, access.NKinds)
	add := func(kind int, name string, lon, lat float64) {
		if a := osm.Area; lon >= a[0] && lon <= a[2] && lat >= a[1] && lat <= a[3] {
			out = append(out, access.Dest{Pt: geo.ToUTM(lon, lat), Kind: kind, N: 1, Name: name})
			n[kind]++
		}
	}
	for _, s := range schools {
		add(access.Schools, s.Name, s.Lon, s.Lat)
	}
	for _, s := range colleges {
		add(access.Universities, s.Name, s.Lon, s.Lat)
	}
	for _, s := range shops {
		kind := access.Groceries
		if s.Kind == osm.Hospital {
			kind = access.Hospitals
		}
		add(kind, s.Name, s.Lon, s.Lat)
	}
	log.Printf("destinations: %d schools, %d hospitals, %d grocery stores, %d universities", n[access.Schools], n[access.Hospitals], n[access.Groceries], n[access.Universities])
	return out, nil
}

// studyLoop measures a loop's time cost as `loopy loop` does and turns it, with its
// other direction, into timetable cuts. names lists the loops it covers.
func studyLoop(ctx context.Context, o *accessOpts, net *access.Network, name, label string) (cutLoop, []string, error) {
	lp, err := o.cfg.Loop(name)
	if err != nil {
		return cutLoop{}, nil, err
	}
	days, err := selectDays(o.cm.data, o.days)
	if err != nil {
		return cutLoop{}, nil, err
	}
	runs, feed, err := loadRuns(o.cm.data, o.routes, days) // one replay for every loop
	if err != nil {
		return cutLoop{}, nil, err
	}
	area := loopArea(feed, lp, 3*o.walk+2000)
	streets, blocks := loadNetworkIn(ctx, o.cm.data, area), loadBlocksIn(&o.mapOpts, area)
	out := cutLoop{label: label, route: lp.Route}
	names := []string{name}
	for i := 0; i < len(names); i++ {
		if lp, err = o.cfg.Loop(names[i]); err != nil {
			return out, nil, err
		}
		rep, err := analyzeLoop(&o.mapOpts, feed, lp, runs, streets, blocks)
		if err != nil {
			return out, nil, err
		}
		c := access.Cut{Name: lp.Name, Route: lp.Route, Dir: lp.Direction,
			Entry: net.StopID(lp.EntryStop), Exit: net.StopID(lp.ExitStop),
			Floor: rep.BypassLen / (40 / kmh)}
		if c.Entry < 0 || c.Exit < 0 {
			return out, nil, fmt.Errorf("loop %s: its entry or exit stop is not in the timetable for %s", lp.Name, o.dates)
		}
		if c.Saved, err = savedTime(o.cfg.Periods, rep); err != nil {
			return out, nil, err
		}
		out.cuts = append(out.cuts, c)
		if i > 0 {
			continue
		}
		names = append(names, rep.Twins...)
		for _, id := range rep.LoopStops {
			out.stops = append(out.stops, net.StopID(id))
		}
		for _, id := range rep.RestStops {
			out.rest = append(out.rest, net.StopID(id))
		}
	}
	return out, names, nil
}

// minRuns is the fewest observed runs a period's median is taken from; below it the
// all-day median stands in, as it does on weekends without observations.
const minRuns = 20

// fewestRuns is the least the all-day median itself may rest on.
const fewestRuns = 3

func savedTime(periods []config.Period, rep *loop.Report) (func(time.Weekday, int32) float64, error) {
	all := slices.IndexFunc(rep.Periods, func(p loop.PeriodTimes) bool { return p.Name == "all" })
	if all < 0 || rep.Periods[all].N < fewestRuns {
		return nil, fmt.Errorf("loop %s: too few observed runs to price it (loopy poll)", rep.Loop.Name)
	}
	if n := rep.Periods[all].N; n < minRuns {
		log.Printf("warning: loop %s: its time saving rests on only %d observed runs", rep.Loop.Name, n)
	}
	return func(wd time.Weekday, entry int32) float64 {
		for i := range periods {
			if i != all && rep.Periods[i].N >= minRuns && periods[i].Contains(wd, int(entry/60)) {
				return rep.Periods[i].AddedP50
			}
		}
		return rep.Periods[all].AddedP50
	}, nil
}

// scenOf are a loop's scenario indices, in the order runAccess adds them.
func scenOf(i int) (cut, more int) { return 1 + 2*i, 2 + 2*i }

func (l *cutLoop) groups(o *accessOpts, r *access.Result) []access.Group {
	return []access.Group{
		r.Only(fmt.Sprintf("Within %.0f m of the loop's stops only", o.walk), l.stops, l.rest, o.walk),
		r.Near(fmt.Sprintf("Within %.0f m of any %s stop", o.walk, l.route), slices.Concat(l.stops, l.rest), o.walk),
	}
}

// printCheck gives, per route, the change from running it 4 minutes earlier and later.
func printCheck(w io.Writer, o *accessOpts, r *access.Result, loops []cutLoop) {
	wk := r.WindowsWhere(access.Window.Weekday)
	region := r.Groups()[0]
	fmt.Fprintln(w, "Chance connections: change in jobs reached with the route's timetable 4 min earlier / 4 min later, no loop cut (weekday average)")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "route\tregion 30\tregion 60\tnear route 30\tnear route 60\tresidents losing 1%+\tgaining 1%+\t")
	for i, l := range loops {
		near := l.groups(o, r)[1]
		early, late := scenOf(i)
		row := []string{l.route}
		for b := range 2 {
			was := r.Mean(0, region, wk, 0, b)
			row = append(row, signed(r.Mean(early, region, wk, 0, b)-was, 0)+" / "+signed(r.Mean(late, region, wk, 0, b)-was, 0))
		}
		for b := range 2 {
			was := r.Mean(0, near, wk, 0, b)
			row = append(row, pct(was, r.Mean(early, near, wk, 0, b))+" / "+pct(was, r.Mean(late, near, wk, 0, b)))
		}
		l1, g1 := r.Shift(early, region, wk, access.Jobs, 1, 0.01)
		l2, g2 := r.Shift(late, region, wk, access.Jobs, 1, 0.01)
		row = append(row, fmt.Sprintf("%.0f / %.0f", l1, l2), fmt.Sprintf("%.0f / %.0f", g1, g2))
		fmt.Fprintln(tw, strings.Join(row, "\t")+"\t")
	}
	tw.Flush()
}

func printAccess(w io.Writer, o *accessOpts, r *access.Result, loops []cutLoop) {
	wk := r.WindowsWhere(access.Window.Weekday)
	groups := r.Groups()
	region := groups[0]
	var off float64
	for i, x := range r.OffStreet {
		if x {
			off += r.Origins[i].Pop
		}
	}
	fmt.Fprintf(w, "Access to Destinations: what the average resident reaches by transit and on foot\n")
	fmt.Fprintf(w, "%.0f residents (%.0f more live off the edge of the street network and are left out)\n\n", region.Pop, off)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	head := func(first string) {
		fmt.Fprintf(tw, "%s\t", first)
		for _, k := range access.Kinds {
			fmt.Fprintf(tw, "%s 30\t60\t", k)
		}
		fmt.Fprintln(tw)
	}
	head("today, weekday average")
	for _, g := range groups {
		fmt.Fprintf(tw, "%s\t", g.Name)
		for k := range access.Kinds {
			for b := range 2 {
				fmt.Fprintf(tw, "%s\t", amount(r.Mean(0, g, wk, k, b), k))
			}
		}
		fmt.Fprintln(tw)
	}
	head("today, region")
	for i, win := range r.Windows {
		fmt.Fprintf(tw, "%s\t", win.Name)
		for k := range access.Kinds {
			for b := range 2 {
				fmt.Fprintf(tw, "%s\t", amount(r.Mean(0, region, []int{i}, k, b), k))
			}
		}
		fmt.Fprintln(tw)
	}
	tw.Flush()

	section := func(label string, idx int, gs []access.Group) {
		cut, more := scenOf(idx)
		fmt.Fprintf(w, "\n== %s\n", label)
		for _, g := range gs {
			fmt.Fprintf(w, "\n   %s: %.0f residents, weekday average\n", g.Name, g.Pop)
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
			fmt.Fprintln(tw, "   destination\tminutes\ttoday\tcut\tchange\t%\tcut + reinvested\tchange\t%\t")
			for k, name := range access.Kinds {
				for b, sec := range r.Params.Budgets {
					was, is, re := r.Mean(0, g, wk, k, b), r.Mean(cut, g, wk, k, b), r.Mean(more, g, wk, k, b)
					fmt.Fprintf(tw, "   %s\t%.0f\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n", name, sec/60, amount(was, k),
						amount(is, k), signed(is-was, k), pct(was, is), amount(re, k), signed(re-was, k), pct(was, re))
				}
			}
			tw.Flush()
			for _, s := range []struct {
				how string
				i   int
			}{{"cut", cut}, {"cut + reinvested", more}} {
				lose, gain := r.Shift(s.i, g, wk, access.Jobs, 1, 0.01)
				fmt.Fprintf(w, "   %s: jobs within 60 min fall by 1%% or more for %.0f residents, rise by 1%% or more for %.0f\n", s.how, lose, gain)
			}
		}
		fmt.Fprintf(w, "\n   region, jobs by time of day (30 min: today, cut, cut + reinvested; 60 min: same)\n")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		for i, win := range r.Windows {
			fmt.Fprintf(tw, "   %s\t", win.Name)
			for b := range 2 {
				was := r.Mean(0, region, []int{i}, access.Jobs, b)
				fmt.Fprintf(tw, "%s\t%s\t%s\t", amount(was, 0), signed(r.Mean(cut, region, []int{i}, 0, b)-was, 0), signed(r.Mean(more, region, []int{i}, 0, b)-was, 0))
			}
			fmt.Fprintln(tw)
		}
		tw.Flush()
	}
	for i := range loops {
		section(loops[i].label, i, append([]access.Group{region}, loops[i].groups(o, r)...))
	}
	if o.total {
		section("All of them", len(loops), groups)
	}
}

// amount prints jobs whole and countable places to two decimals.
func amount(v float64, kind int) string {
	if kind == access.Jobs {
		return strconv.FormatFloat(math.Round(v), 'f', 0, 64)
	}
	return strconv.FormatFloat(v, 'f', 2, 64)
}

func signed(v float64, kind int) string {
	if kind == access.Jobs {
		return fmt.Sprintf("%+.1f", v)
	}
	return fmt.Sprintf("%+.4f", v)
}

func pct(was, is float64) string {
	if was == 0 {
		return "-"
	}
	return fmt.Sprintf("%+.3f%%", 100*(is-was)/was)
}

func writeAccessCSV(path string, o *accessOpts, r *access.Result, loops []cutLoop) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"loop", "scenario", "group", "residents", "window", "destination", "minutes", "today", "reached", "change"})
	rows := func(label string, idx int, gs []access.Group) {
		cut, more := scenOf(idx)
		for si, name := range map[int]string{cut: "cut", more: "cut and reinvested"} {
			for _, g := range gs {
				for wi, win := range r.Windows {
					for k, kind := range access.Kinds {
						for b, sec := range r.Params.Budgets {
							was, is := r.Mean(0, g, []int{wi}, k, b), r.Mean(si, g, []int{wi}, k, b)
							_ = w.Write([]string{label, name, g.Name, fmt.Sprintf("%.0f", g.Pop), win.Name, kind, fmt.Sprintf("%.0f", sec/60),
								fmt.Sprintf("%.6g", was), fmt.Sprintf("%.6g", is), fmt.Sprintf("%.6g", is-was)})
						}
					}
				}
			}
		}
	}
	groups := r.Groups()
	for i := range loops {
		rows(loops[i].label, i, slices.Concat(groups, loops[i].groups(o, r)))
	}
	if o.total {
		rows("All of them", len(loops), groups)
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	log.Printf("wrote %s", path)
	return nil
}

var texEscape = strings.NewReplacer(`&`, `\&`, `#`, `\#`, `%`, `\%`, `_`, `\_`)

// accessTeX is three tables: today's access by jurisdiction, what each loop's removal
// does to jobs reached, and what it does to every destination near the route.
func accessTeX(o *accessOpts, r *access.Result, loops []cutLoop) string {
	var b strings.Builder
	wk := r.WindowsWhere(access.Window.Weekday)
	groups := r.Groups()
	region := groups[0]
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	kinds := []string{"Jobs", "Schools", "Hospitals", "Groceries", "Universities"}
	p("%% Generated by loopy access; do not edit by hand.")

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Destinations the average resident reaches today within 30 and 60 minutes, by transit and on foot (weekday average).}`)
	p(`\begin{tabular}{l*{5}{rr}}\toprule`)
	p(` & \multicolumn{2}{c}{%s} \\`, strings.Join(kinds, `} & \multicolumn{2}{c}{`))
	p(` & %s \\ \midrule`, strings.TrimSuffix(strings.Repeat("30 & 60 & ", 5), " & "))
	for i, g := range groups {
		row := []string{g.Name}
		for k := range kinds {
			for t := range 2 {
				v := r.Mean(0, g, wk, k, t)
				if k == access.Jobs {
					row = append(row, thousands(v))
				} else {
					row = append(row, fmt.Sprintf("%.1f", v))
				}
			}
		}
		end := ""
		if i == 0 {
			end = ` \midrule`
		}
		p(`%s \\%s`, strings.Join(row, " & "), end)
	}
	p(`\bottomrule\end{tabular}\end{table}`)
	p("")

	// One row per loop and one for all of them.
	type line struct {
		label string
		idx   int
		near  access.Group
	}
	var lines []line
	var stops []int32
	for i := range loops {
		lines = append(lines, line{texEscape.Replace(loops[i].label), i, loops[i].groups(o, r)[1]})
		stops = slices.Concat(stops, loops[i].stops, loops[i].rest)
	}
	if o.total {
		lines = append(lines, line{"All of the above", len(loops), r.Near("", stops, o.walk)})
	}
	rule := func(i int) string {
		if o.total && i == len(loops)-1 {
			return ` \midrule`
		}
		return ""
	}

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Change in jobs reached if the loop is cut, and if the bus hours it frees are also run as extra trips on the route (weekday average). \emph{Region}: jobs for the average resident of the region. \emph{Near route}: residents within %.0f~m of any of the route's stops. \emph{Lose/gain}: residents whose 60-minute job count changes by 1\%% or more. Small changes may be luck with connections: moving a route's whole timetable by four minutes, with nothing cut, can shift the near-route figures by a few per cent, and by more on infrequent routes.}`, o.walk)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{l*{4}{r}rr@{\hskip 1.5em}*{4}{r}rr}\toprule`)
	p(` & \multicolumn{6}{c}{Loop cut} & \multicolumn{6}{c}{Loop cut, hours reinvested} \\`)
	p(` & \multicolumn{2}{c}{Region (jobs)} & \multicolumn{2}{c}{Near route} & \multicolumn{2}{c}{Residents} & \multicolumn{2}{c}{Region (jobs)} & \multicolumn{2}{c}{Near route} & \multicolumn{2}{c}{Residents} \\`)
	p(`Loop & 30 & 60 & 30 & 60 & lose & gain & 30 & 60 & 30 & 60 & lose & gain \\ \midrule`)
	for i, l := range lines {
		row := []string{l.label}
		cut, more := scenOf(l.idx)
		for _, s := range []int{cut, more} {
			for t := range 2 {
				row = append(row, texSigned(r.Mean(s, region, wk, 0, t)-r.Mean(0, region, wk, 0, t), 0))
			}
			for t := range 2 {
				row = append(row, texPct(r.Mean(0, l.near, wk, 0, t), r.Mean(s, l.near, wk, 0, t)))
			}
			lose, gain := r.Shift(s, region, wk, access.Jobs, 1, 0.01)
			row = append(row, thousands(lose), thousands(gain))
		}
		p(`%s \\%s`, strings.Join(row, " & "), rule(i))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	p("")

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Change in destinations reached within 60 minutes by residents within %.0f~m of the route's stops (weekday average). Small changes may be luck with connections: moving a route's whole timetable by four minutes, with nothing cut, can shift the near-route figures by a few per cent, and by more on infrequent routes.}`, o.walk)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{l*{5}{r}@{\hskip 1.5em}*{5}{r}}\toprule`)
	p(` & \multicolumn{5}{c}{Loop cut} & \multicolumn{5}{c}{Loop cut, hours reinvested} \\`)
	short := "Jobs & Sch. & Hosp. & Groc. & Univ."
	p(`Loop & %s & %s \\ \midrule`, short, short)
	for i, l := range lines {
		row := []string{l.label}
		cut, more := scenOf(l.idx)
		for _, s := range []int{cut, more} {
			for k := range kinds {
				row = append(row, texPct(r.Mean(0, l.near, wk, k, 1), r.Mean(s, l.near, wk, k, 1)))
			}
		}
		p(`%s \\%s`, strings.Join(row, " & "), rule(i))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	return b.String()
}

func thousands(v float64) string {
	s := strconv.FormatFloat(math.Round(math.Abs(v)), 'f', 0, 64)
	for i := len(s) - 3; i > 0; i -= 3 {
		s = s[:i] + "," + s[i:]
	}
	if v <= -0.5 {
		return "$-$" + s
	}
	return s
}

func texSigned(v float64, prec int) string {
	s := strconv.FormatFloat(math.Abs(v), 'f', prec, 64)
	if prec == 0 {
		s = thousands(math.Abs(v))
	}
	switch {
	case strings.Trim(s, "0.") == "":
		return s
	case v < 0:
		return "$-$" + s
	}
	return "+" + s
}

func texPct(was, is float64) string {
	if was == 0 {
		return "--"
	}
	return texSigned(100*(is-was)/was, 1) + `\%`
}

// nearBatch loops with four scenarios each, and today's, fit in one run.
const nearBatch = 15

// onlyRow is what a loop means to the residents who have no other stop of its route, as
// weekday averages.
type onlyRow struct {
	label            string
	pop              float64
	today, cut, more access.Counts
	// chance is how far their jobs move when the route merely runs 4 minutes earlier or
	// later: the larger of the two, as a share of today.
	chance [2]float64
}

func onlyRows(o *accessOpts, r *access.Result, loops []cutLoop) []onlyRow {
	wk := r.WindowsWhere(access.Window.Weekday)
	var out []onlyRow
	for i, l := range loops {
		g := l.groups(o, r)[0]
		row := onlyRow{label: l.label, pop: g.Pop}
		cut, more := scenOf(i)
		early, late := scenOf(len(loops) + i) // the shifts follow every loop's cuts
		for k := range access.NKinds {
			for b := range 2 {
				row.today[k][b] = float32(r.Mean(0, g, wk, k, b))
				row.cut[k][b] = float32(r.Mean(cut, g, wk, k, b))
				row.more[k][b] = float32(r.Mean(more, g, wk, k, b))
			}
		}
		for b := range 2 {
			was := r.Mean(0, g, wk, access.Jobs, b)
			for _, s := range []int{early, late} {
				row.chance[b] = max(row.chance[b], math.Abs(r.Mean(s, g, wk, access.Jobs, b)-was)/was)
			}
		}
		out = append(out, row)
	}
	return out
}

func printOnly(w io.Writer, o *accessOpts, rows []onlyRow) {
	fmt.Fprintf(w, "Residents within %.0f m of the loop's stops and of no other stop of the route: change in jobs reached (weekday average)\n", o.walk)
	fmt.Fprintln(w, "chance: the larger change from running the whole route 4 min earlier or later, no loop cut")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "loop\tresidents\ttoday 30\t60\tcut 30\t60\treinvested 30\t60\tchance 30\t60\t")
	for _, r := range rows {
		fmt.Fprintf(tw, "%s\t%.0f", r.label, r.pop)
		if r.pop == 0 {
			fmt.Fprintln(tw, strings.Repeat("\t-", 8)+"\t")
			continue
		}
		was := r.today[access.Jobs]
		fmt.Fprintf(tw, "\t%.0f\t%.0f", was[0], was[1])
		for _, is := range [][2]float32{r.cut[access.Jobs], r.more[access.Jobs]} {
			for b := range 2 {
				fmt.Fprintf(tw, "\t%s", pct(float64(was[b]), float64(is[b])))
			}
		}
		fmt.Fprintf(tw, "\t%.3f%%\t%.3f%%\t\n", 100*r.chance[0], 100*r.chance[1])
	}
	tw.Flush()
}

func onlyTeX(o *accessOpts, rows []onlyRow) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("%% Generated by loopy access -near; do not edit by hand.")
	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Change in destinations reached by the residents who rely on the loop: those within %.0f~m of its stops and of no other stop on the route (weekday average). Schools, hospitals, groceries and universities are within 60 minutes. \emph{Chance}: the larger change in jobs when the route's whole timetable runs four minutes earlier or later with nothing cut; changes smaller than that may be luck with connections.}`, o.walk)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{lr@{\hskip 1.5em}*{6}{r}@{\hskip 1.5em}rr@{\hskip 1.5em}rr}\toprule`)
	p(` & & \multicolumn{6}{c}{Loop cut} & \multicolumn{2}{c}{Reinvested} & \multicolumn{2}{c}{Chance} \\`)
	p(` & & \multicolumn{2}{c}{Jobs} & & & & & \multicolumn{2}{c}{Jobs} & \multicolumn{2}{c}{Jobs} \\`)
	p(`Loop & Residents & 30 & 60 & Sch. & Hosp. & Groc. & Univ. & 30 & 60 & 30 & 60 \\ \midrule`)
	for _, r := range rows {
		row := []string{texEscape.Replace(r.label), thousands(r.pop)}
		if r.pop == 0 {
			p(`%s%s \\`, strings.Join(row, " & "), strings.Repeat(" & --", 10))
			continue
		}
		change := func(is access.Counts, kind, b int) string {
			return texPct(float64(r.today[kind][b]), float64(is[kind][b]))
		}
		row = append(row, change(r.cut, access.Jobs, 0))
		for k := range access.NKinds {
			row = append(row, change(r.cut, k, 1))
		}
		row = append(row, change(r.more, access.Jobs, 0), change(r.more, access.Jobs, 1))
		for b := range 2 {
			row = append(row, fmt.Sprintf(`$\pm$%.1f\%%`, 100*r.chance[b]))
		}
		p(`%s \\`, strings.Join(row, " & "))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	return b.String()
}
