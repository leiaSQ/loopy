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
	fs.Float64Var(&o.maxWalk, "max-walk", access.DefaultParams.MaxWalk, "longest walk to a stop, between stops or from a stop, m. The default is 30 minutes, past which a longer limit changes nothing; a short one leaves people just beyond it no transit at all")
	fs.StringVar(&o.days, "days", "all", "archived days of RT data the loops' time costs come from: all | last:N | YYYY-MM-DD[,..] | FROM..TO")
	fs.Float64Var(&o.walk, "walk", 400, "what counts as near a stop when residents and places are grouped, m")
	fs.Float64Var(&o.approach, "approach", 800, "corridor length either side of the loop whose speed prices the bypass, m")
	fs.StringVar(&o.people, "people", "layer", "residents and jobs from: layer | raw (as in loopy loop)")
	fs.StringVar(&o.layerCfg, "layer-config", "layer.json", "the layer config; also says where the school and college lists are")
	fs.StringVar(&o.railCfg, "rail-config", "rail.json", "names the other bus operators' feeds (loopy rail fetch)")
	fs.IntVar(&o.sample, "sample", 1, "measure only every Nth square kilometre, for a quick look; averages are then of those places alone (counts of residents who can reach a place always use every home)")
	fs.StringVar(&o.csv, "csv", "", "write every average (which way round, scenario, group, window, destination) to this file")
	fs.BoolVar(&o.total, "total", true, "with several loops, also measure cutting all of them at once")
	fs.BoolVar(&o.near, "near", false, "measure only the people, and the places they go, near no stop of the route but the loop's: each loop cut, cut and reinvested, and the -check shifts beside them, in minutes instead of an hour; -tex then writes those two tables")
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
	stops []int32        // stops only the loop serves
	rest  []int32        // the route's others
	reps  []*loop.Report // of cuts, in the same order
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
	everyone := slices.Clone(origins) // -sample thins only the places residents are measured from
	if o.sample > 1 {
		origins = slices.DeleteFunc(origins, func(x access.Origin) bool {
			return (int(x.Pt.X/1000)*7+int(x.Pt.Y/1000)*13)%o.sample != 0
		})
	}
	if o.near && (o.check || o.csv != "" || o.sample > 1) {
		return errors.New("-near includes -check and does not go with -csv or -sample")
	}
	// by reports whether a point can be within the walk of a loop's stops, or of any
	// stop of its route: the crow's distance is never more than the walk.
	by := func(loops []cutLoop, whole bool) func(geo.XY) bool {
		var stops []geo.XY
		for _, l := range loops {
			ids := l.stops
			if whole {
				ids = slices.Concat(l.stops, l.rest)
			}
			for _, s := range ids {
				stops = append(stops, net.Stops[s].Pts...)
			}
		}
		return func(x geo.XY) bool {
			return slices.ContainsFunc(stops, func(s geo.XY) bool { return math.Hypot(s.X-x.X, s.Y-x.Y) <= o.walk })
		}
	}
	places, err := accessPlaces(ctx, o)
	if err != nil {
		return err
	}
	dests = append(dests, places...)
	walk := walkshed.Build(streets)
	served := func(near func(geo.XY) bool, scen []access.Scenario) (*access.Result, error) {
		at := slices.DeleteFunc(slices.Clone(dests), func(d access.Dest) bool { return !near(d.Pt) })
		log.Printf("access: the other way round, from every home to the %d places by the stops", len(at))
		return access.Served(ctx, net, walk, everyone, at, accessWindows(dates), scen, p, log.Printf)
	}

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
			more.Days[key], st.Added = access.Reinvest(net.Days[key], day, routes, nil)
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
	if o.near {
		var rows []onlyRow
		for ls := range slices.Chunk(loops, nearBatch) { // a run holds at most 64 scenarios
			scen = []access.Scenario{today}
			for _, l := range ls {
				add(l.label, []cutLoop{l})
			}
			shifts(ls)
			near := by(ls, false)
			homes := slices.DeleteFunc(slices.Clone(origins), func(x access.Origin) bool { return !near(x.Pt) })
			res, err := access.Run(ctx, net, walk, homes, dests, accessWindows(dates), scen, p, log.Printf)
			if err != nil {
				return err
			}
			back, err := served(near, scen)
			if err != nil {
				return err
			}
			rows = append(rows, onlyRows(o, res, back, ls)...)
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
	back, err := served(by(loops, true), scen)
	if err != nil {
		return err
	}
	if o.check {
		printCheck(os.Stdout, o, res, back, loops)
		return nil
	}
	printAccess(os.Stdout, o, res, back, loops)
	if o.tex != "" {
		if err := os.WriteFile(o.tex, []byte(accessTeX(o, res, back, loops)), 0o644); err != nil {
			return err
		}
		log.Printf("wrote %s", o.tex)
	}
	if o.csv != "" {
		return writeAccessCSV(o.csv, o, res, back, loops)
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
		out.cuts, out.reps = append(out.cuts, c), append(out.reps, rep)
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

// allNear is everything within the walk of any stop of any of the loops' routes.
func allNear(o *accessOpts, r *access.Result, loops []cutLoop) access.Group {
	var stops []int32
	for _, l := range loops {
		stops = slices.Concat(stops, l.stops, l.rest)
	}
	return r.Near(fmt.Sprintf("Within %.0f m of any of the routes' stops", o.walk), stops, o.walk)
}

// printCheck gives, per route, the change from running it 4 minutes earlier and later.
func printCheck(w io.Writer, o *accessOpts, r, back *access.Result, loops []cutLoop) {
	wk := r.WindowsWhere(access.Window.Weekday)
	region := r.Groups()[0]
	fmt.Fprintln(w, "Chance connections: change with the route's timetable 4 min earlier / 4 min later, no loop cut (within 60 minutes, weekday average)")
	fmt.Fprintln(w, "jobs reached: by the average resident; residents in reach: of the average job near the route")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "route\tjobs reached, region\tnear route\tresidents losing 1%+\tgaining 1%+\tresidents in reach\t")
	for i, l := range loops {
		near := l.groups(o, r)[1]
		jobs := back.OfKind(l.groups(o, back)[1], access.Jobs)
		early, late := scenOf(i)
		was, nearWas, jobWas := r.Mean(0, region, wk, access.Jobs), r.Mean(0, near, wk, access.Jobs), back.Mean(0, jobs, wk, access.Residents)
		l1, g1 := r.Shift(early, region, wk, access.Jobs, 0.01)
		l2, g2 := r.Shift(late, region, wk, access.Jobs, 0.01)
		fmt.Fprintf(tw, "%s\t%s / %s\t%s / %s\t%.0f / %.0f\t%.0f / %.0f\t%s / %s\t\n", l.route,
			signed(r.Mean(early, region, wk, access.Jobs)-was, access.Jobs), signed(r.Mean(late, region, wk, access.Jobs)-was, access.Jobs),
			pct(nearWas, r.Mean(early, near, wk, access.Jobs)), pct(nearWas, r.Mean(late, near, wk, access.Jobs)), l1, l2, g1, g2,
			pct(jobWas, back.Mean(early, jobs, wk, access.Residents)), pct(jobWas, back.Mean(late, jobs, wk, access.Residents)))
	}
	tw.Flush()
}

func printAccess(w io.Writer, o *accessOpts, r, back *access.Result, loops []cutLoop) {
	wk := r.WindowsWhere(access.Window.Weekday)
	groups := r.Groups()
	region := groups[0]
	var off float64
	for i, x := range r.OffStreet {
		if x {
			off += r.Origins[i].Pop
		}
	}
	fmt.Fprintf(w, "Access to Destinations: what the average resident reaches within 60 minutes by transit and on foot\n")
	fmt.Fprintf(w, "%.0f residents (%.0f more live off the edge of the street network and are left out)\n\n", region.Pop, off)

	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	row := func(first string, g access.Group, windows []int) {
		fmt.Fprintf(tw, "%s\t", first)
		for k := range access.Kinds {
			fmt.Fprintf(tw, "%s\t", amount(r.Mean(0, g, windows, k), k))
		}
		fmt.Fprintln(tw)
	}
	fmt.Fprintf(tw, "today, weekday average\t%s\t\n", strings.Join(access.Kinds, "\t"))
	for _, g := range groups {
		row(g.Name, g, wk)
	}
	fmt.Fprintf(tw, "today, region\t%s\t\n", strings.Join(access.Kinds, "\t"))
	for i, win := range r.Windows {
		row(win.Name, region, []int{i})
	}
	tw.Flush()

	section := func(label string, idx int, gs, at []access.Group) {
		cut, more := scenOf(idx)
		scens := []struct {
			how string
			i   int
		}{{"cut", cut}, {"cut + reinvested", more}}
		fmt.Fprintf(w, "\n== %s\n", label)
		for _, g := range gs {
			fmt.Fprintf(w, "\n   %s: %.0f residents, weekday average\n", g.Name, g.Pop)
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
			fmt.Fprintln(tw, "   destination\ttoday\tcut\tchange\t%\tcut + reinvested\tchange\t%\t")
			for k, name := range access.Kinds {
				was, is, re := r.Mean(0, g, wk, k), r.Mean(cut, g, wk, k), r.Mean(more, g, wk, k)
				fmt.Fprintf(tw, "   %s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\t\n", name, amount(was, k),
					amount(is, k), signed(is-was, k), pct(was, is), amount(re, k), signed(re-was, k), pct(was, re))
			}
			tw.Flush()
			for _, s := range scens {
				lose, gain := r.Shift(s.i, g, wk, access.Jobs, 0.01)
				fmt.Fprintf(w, "   %s: jobs in reach fall by 1%% or more for %.0f residents, rise by 1%% or more for %.0f\n", s.how, lose, gain)
			}
		}
		for _, g := range at {
			fmt.Fprintf(w, "\n   The other way round, places %s%s: residents who can get to the average one, weekday average\n", strings.ToLower(g.Name[:1]), g.Name[1:])
			if g.Pop == 0 {
				fmt.Fprintln(w, "   none")
				continue
			}
			tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
			fmt.Fprintln(tw, "   place\tnumber\ttoday\tcut\tchange\t%\tcut + reinvested\tchange\t%\t")
			for k, name := range access.Kinds {
				kg := back.OfKind(g, k)
				if kg.Pop == 0 {
					continue
				}
				was, is, re := back.Mean(0, kg, wk, access.Residents), back.Mean(cut, kg, wk, access.Residents), back.Mean(more, kg, wk, access.Residents)
				fmt.Fprintf(tw, "   %s\t%.0f\t%.0f\t%.0f\t%+.1f\t%s\t%.0f\t%+.1f\t%s\t\n", name, kg.Pop, was, is, is-was, pct(was, is), re, re-was, pct(was, re))
			}
			tw.Flush()
			if jobs := back.OfKind(g, access.Jobs); jobs.Pop > 0 {
				for _, s := range scens {
					lose, gain := back.Shift(s.i, jobs, wk, access.Residents, 0.01)
					fmt.Fprintf(w, "   %s: residents in reach fall by 1%% or more for %.0f jobs, rise by 1%% or more for %.0f\n", s.how, lose, gain)
				}
			}
		}
		fmt.Fprintf(w, "\n   region, jobs by time of day: today, cut, cut + reinvested\n")
		tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
		for i, win := range r.Windows {
			was := r.Mean(0, region, []int{i}, access.Jobs)
			fmt.Fprintf(tw, "   %s\t%s\t%s\t%s\t\n", win.Name, amount(was, access.Jobs), signed(r.Mean(cut, region, []int{i}, access.Jobs)-was, access.Jobs),
				signed(r.Mean(more, region, []int{i}, access.Jobs)-was, access.Jobs))
		}
		tw.Flush()
	}
	for i := range loops {
		section(loops[i].label, i, append([]access.Group{region}, loops[i].groups(o, r)...), loops[i].groups(o, back))
	}
	if o.total {
		section("All of them", len(loops), groups, []access.Group{allNear(o, back, loops)})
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

// writeAccessCSV has a row per average. measure says which way round it is: "places a
// resident reaches", averaged over size residents, or "residents who reach a place",
// averaged over size jobs, schools, ... of the destination kind.
func writeAccessCSV(path string, o *accessOpts, r, back *access.Result, loops []cutLoop) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	w := csv.NewWriter(f)
	_ = w.Write([]string{"measure", "loop", "scenario", "group", "size", "window", "destination", "minutes", "today", "reached", "change"})
	rows := func(label string, idx int, gs, at []access.Group) {
		cut, more := scenOf(idx)
		for _, s := range []struct {
			i    int
			name string
		}{{cut, "cut"}, {more, "cut and reinvested"}} {
			row := func(measure string, r *access.Result, g access.Group, wi, k, count int) {
				was, is := r.Mean(0, g, []int{wi}, count), r.Mean(s.i, g, []int{wi}, count)
				_ = w.Write([]string{measure, label, s.name, g.Name, fmt.Sprintf("%.0f", g.Pop), r.Windows[wi].Name, access.Kinds[k], fmt.Sprintf("%.0f", r.Params.Budget/60),
					fmt.Sprintf("%.6g", was), fmt.Sprintf("%.6g", is), fmt.Sprintf("%.6g", is-was)})
			}
			for _, g := range gs {
				for wi := range r.Windows {
					for k := range access.Kinds {
						row("places a resident reaches", r, g, wi, k, k)
					}
				}
			}
			for _, g := range at {
				for k := range access.Kinds {
					if kg := back.OfKind(g, k); kg.Pop > 0 {
						for wi := range back.Windows {
							row("residents who reach a place", back, kg, wi, k, access.Residents)
						}
					}
				}
			}
		}
	}
	groups := r.Groups()
	for i := range loops {
		rows(loops[i].label, i, slices.Concat(groups, loops[i].groups(o, r)), loops[i].groups(o, back))
	}
	if o.total {
		rows("All of them", len(loops), groups, []access.Group{allNear(o, back, loops)})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	log.Printf("wrote %s", path)
	return nil
}

var texEscape = strings.NewReplacer(`&`, `\&`, `#`, `\#`, `%`, `\%`, `_`, `\_`)

// accessTeX is four tables: today's access by jurisdiction, what each loop's removal
// does to jobs reached, what it does to every destination near the route, and what it
// does to who can reach the places near the route.
func accessTeX(o *accessOpts, r, back *access.Result, loops []cutLoop) string {
	var b strings.Builder
	wk := r.WindowsWhere(access.Window.Weekday)
	groups := r.Groups()
	region := groups[0]
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	kinds := []string{"Jobs", "Schools", "Hospitals", "Groceries", "Universities"}
	p("%% Generated by loopy access; do not edit by hand.")

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Destinations the average resident reaches today within 60 minutes, by transit and on foot (weekday average).}`)
	p(`\begin{tabular}{l*{5}{r}}\toprule`)
	p(` & %s \\ \midrule`, strings.Join(kinds, " & "))
	for i, g := range groups {
		row := []string{g.Name}
		for k := range kinds {
			v := r.Mean(0, g, wk, k)
			if k == access.Jobs {
				row = append(row, thousands(v))
			} else {
				row = append(row, fmt.Sprintf("%.1f", v))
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
		label    string
		idx      int
		near, at access.Group // residents and places near the route
	}
	var lines []line
	for i := range loops {
		lines = append(lines, line{texEscape.Replace(loops[i].label), i, loops[i].groups(o, r)[1], loops[i].groups(o, back)[1]})
	}
	if o.total {
		lines = append(lines, line{"All of the above", len(loops), allNear(o, r, loops), allNear(o, back, loops)})
	}
	rule := func(i int) string {
		if o.total && i == len(loops)-1 {
			return ` \midrule`
		}
		return ""
	}
	const luck = `Small changes may be luck with connections: moving a route's whole timetable by four minutes, with nothing cut, can shift the near-route figures by a few per cent, and by more on infrequent routes.`

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Change in jobs reached within 60 minutes if the loop is cut, and if the bus hours it frees are also run as extra trips on the route (weekday average). \emph{Region}: jobs for the average resident of the region. \emph{Near route}: residents within %.0f~m of any of the route's stops. \emph{Lose/gain}: residents whose job count changes by 1\%% or more. %s}`, o.walk, luck)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{l*{4}{r}@{\hskip 1.5em}*{4}{r}}\toprule`)
	p(` & \multicolumn{4}{c}{Loop cut} & \multicolumn{4}{c}{Loop cut, hours reinvested} \\`)
	p(` & Region & Near & \multicolumn{2}{c}{Residents} & Region & Near & \multicolumn{2}{c}{Residents} \\`)
	p(`Loop & (jobs) & route & lose & gain & (jobs) & route & lose & gain \\ \midrule`)
	for i, l := range lines {
		row := []string{l.label}
		cut, more := scenOf(l.idx)
		for _, s := range []int{cut, more} {
			lose, gain := r.Shift(s, region, wk, access.Jobs, 0.01)
			row = append(row, texSigned(r.Mean(s, region, wk, access.Jobs)-r.Mean(0, region, wk, access.Jobs), 0),
				texPct(r.Mean(0, l.near, wk, access.Jobs), r.Mean(s, l.near, wk, access.Jobs)), thousands(lose), thousands(gain))
		}
		p(`%s \\%s`, strings.Join(row, " & "), rule(i))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	p("")

	byKind := func(caption string, change func(l line, s, kind int) string) {
		p(`\begin{table}[H]\centering\small`)
		p(`\caption{%s %s}`, caption, luck)
		p(`\resizebox{\linewidth}{!}{\begin{tabular}{l*{5}{r}@{\hskip 1.5em}*{5}{r}}\toprule`)
		p(` & \multicolumn{5}{c}{Loop cut} & \multicolumn{5}{c}{Loop cut, hours reinvested} \\`)
		short := "Jobs & Sch. & Hosp. & Groc. & Univ."
		p(`Loop & %s & %s \\ \midrule`, short, short)
		for i, l := range lines {
			row := []string{l.label}
			cut, more := scenOf(l.idx)
			for _, s := range []int{cut, more} {
				for k := range kinds {
					row = append(row, change(l, s, k))
				}
			}
			p(`%s \\%s`, strings.Join(row, " & "), rule(i))
		}
		p(`\bottomrule\end{tabular}}\end{table}`)
	}
	byKind(fmt.Sprintf(`Change in destinations reached within 60 minutes by residents within %.0f~m of the route's stops (weekday average).`, o.walk),
		func(l line, s, k int) string { return texPct(r.Mean(0, l.near, wk, k), r.Mean(s, l.near, wk, k)) })
	p("")
	byKind(fmt.Sprintf(`The other way round: change in the residents of the region who can get within 60 minutes to the average job, school, hospital, grocery store or university within %.0f~m of the route's stops (weekday average). A dash means there is none.`, o.walk),
		func(l line, s, k int) string {
			g := back.OfKind(l.at, k)
			return texPct(back.Mean(0, g, wk, access.Residents), back.Mean(s, g, wk, access.Residents))
		})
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

// onlyRow is what a loop means to the residents who have no other stop of its route, and
// to the places that have none, as weekday averages.
type onlyRow struct {
	label            string
	pop              float64
	today, cut, more access.Counts
	// chance is how far their jobs move when the route merely runs 4 minutes earlier or
	// later: the larger of the two, as a share of today.
	chance float64
	places [access.NKinds]servedRow
}

// servedRow is the residents who can get to the average place of one kind.
type servedRow struct {
	n                float64 // jobs, or places
	today, cut, more float64
	chance           float64
}

func onlyRows(o *accessOpts, r, back *access.Result, loops []cutLoop) []onlyRow {
	wk := r.WindowsWhere(access.Window.Weekday)
	var out []onlyRow
	for i, l := range loops {
		g := l.groups(o, r)[0]
		row := onlyRow{label: l.label, pop: g.Pop}
		cut, more := scenOf(i)
		early, late := scenOf(len(loops) + i) // the shifts follow every loop's cuts
		chance := func(r *access.Result, g access.Group, count int) (c float64) {
			was := r.Mean(0, g, wk, count)
			if was == 0 {
				return 0
			}
			for _, s := range []int{early, late} {
				c = max(c, math.Abs(r.Mean(s, g, wk, count)-was)/was)
			}
			return c
		}
		for k := range access.NKinds {
			row.today[k] = float32(r.Mean(0, g, wk, k))
			row.cut[k] = float32(r.Mean(cut, g, wk, k))
			row.more[k] = float32(r.Mean(more, g, wk, k))
		}
		row.chance = chance(r, g, access.Jobs)
		at := l.groups(o, back)[0]
		for k := range access.NKinds {
			kg := back.OfKind(at, k)
			row.places[k] = servedRow{kg.Pop, back.Mean(0, kg, wk, access.Residents), back.Mean(cut, kg, wk, access.Residents),
				back.Mean(more, kg, wk, access.Residents), chance(back, kg, access.Residents)}
		}
		out = append(out, row)
	}
	return out
}

func printOnly(w io.Writer, o *accessOpts, rows []onlyRow) {
	fmt.Fprintf(w, "Residents within %.0f m of the loop's stops and of no other stop of the route: change in jobs reached within 60 minutes (weekday average)\n", o.walk)
	fmt.Fprintln(w, "chance: the larger change from running the whole route 4 min earlier or later, no loop cut")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "loop\tresidents\ttoday\tcut\treinvested\tchance\t")
	for _, r := range rows {
		if r.pop == 0 {
			fmt.Fprintf(tw, "%s\t0\t-\t-\t-\t-\t\n", r.label)
			continue
		}
		was := float64(r.today[access.Jobs])
		fmt.Fprintf(tw, "%s\t%.0f\t%.0f\t%s\t%s\t%.3f%%\t\n", r.label, r.pop, was, pct(was, float64(r.cut[access.Jobs])), pct(was, float64(r.more[access.Jobs])), 100*r.chance)
	}
	tw.Flush()

	fmt.Fprintf(w, "\nThe other way round, places within %.0f m of the loop's stops and of no other stop of the route: change in residents who can get to the average one within 60 minutes (weekday average)\n", o.walk)
	tw = tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "loop\tplace\tnumber\ttoday\tcut\treinvested\tchance\t")
	for _, r := range rows {
		none := true
		for k, s := range r.places {
			if s.n > 0 {
				none = false
				fmt.Fprintf(tw, "%s\t%s\t%.0f\t%.0f\t%s\t%s\t%.3f%%\t\n", r.label, access.Kinds[k], s.n, s.today, pct(s.today, s.cut), pct(s.today, s.more), 100*s.chance)
			}
		}
		if none {
			fmt.Fprintf(tw, "%s\tnone\t0\t-\t-\t-\t-\t\n", r.label)
		}
	}
	tw.Flush()
}

func onlyTeX(o *accessOpts, rows []onlyRow) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("%% Generated by loopy access -near; do not edit by hand.")
	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Change in destinations reached within 60 minutes by the residents who rely on the loop: those within %.0f~m of its stops and of no other stop on the route (weekday average). \emph{Chance}: the larger change in jobs when the route's whole timetable runs four minutes earlier or later with nothing cut; changes smaller than that may be luck with connections.}`, o.walk)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{lr@{\hskip 1.5em}*{5}{r}@{\hskip 1.5em}r@{\hskip 1.5em}r}\toprule`)
	p(` & & \multicolumn{5}{c}{Loop cut} & Reinvested & Chance \\`)
	p(`Loop & Residents & Jobs & Sch. & Hosp. & Groc. & Univ. & Jobs & Jobs \\ \midrule`)
	for _, r := range rows {
		row := []string{texEscape.Replace(r.label), thousands(r.pop)}
		if r.pop == 0 {
			p(`%s%s \\`, strings.Join(row, " & "), strings.Repeat(" & --", 7))
			continue
		}
		for k := range access.NKinds {
			row = append(row, texPct(float64(r.today[k]), float64(r.cut[k])))
		}
		row = append(row, texPct(float64(r.today[access.Jobs]), float64(r.more[access.Jobs])), fmt.Sprintf(`$\pm$%.1f\%%`, 100*r.chance))
		p(`%s \\`, strings.Join(row, " & "))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	p("")

	p(`\begin{table}[H]\centering\small`)
	p(`\caption{The other way round: change in the residents of the region who can get within 60 minutes to the places that rely on the loop, those within %.0f~m of its stops and of no other stop on the route (average job, school, hospital, grocery store or university; weekday average). A dash means there is none. \emph{Today}: residents who can get to the average such job. \emph{Chance}: as in the table above.}`, o.walk)
	p(`\resizebox{\linewidth}{!}{\begin{tabular}{lrr@{\hskip 1.5em}*{5}{r}@{\hskip 1.5em}r@{\hskip 1.5em}r}\toprule`)
	p(` & & & \multicolumn{5}{c}{Loop cut} & Reinvested & Chance \\`)
	p(`Loop & Jobs there & Today & Jobs & Sch. & Hosp. & Groc. & Univ. & Jobs & Jobs \\ \midrule`)
	for _, r := range rows {
		jobs := r.places[access.Jobs]
		row := []string{texEscape.Replace(r.label), thousands(jobs.n), "--"}
		if jobs.n > 0 {
			row[2] = thousands(jobs.today)
		}
		for _, s := range r.places {
			row = append(row, texPct(s.today, s.cut))
		}
		row = append(row, texPct(jobs.today, jobs.more))
		if jobs.today > 0 {
			row = append(row, fmt.Sprintf(`$\pm$%.1f\%%`, 100*jobs.chance))
		} else {
			row = append(row, "--")
		}
		p(`%s \\`, strings.Join(row, " & "))
	}
	p(`\bottomrule\end{tabular}}\end{table}`)
	return b.String()
}
