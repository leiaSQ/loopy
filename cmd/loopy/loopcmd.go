package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/rt"
	"github.com/leiaSQ/loopy/internal/speed"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

func loopCmd() *command {
	fs := flag.NewFlagSet("loop", flag.ContinueOnError)
	o := &mapOpts{}
	o.cm.define(fs)
	defineFigureFlags(fs, o)
	out := fs.String("out", "", "also draw the loop's figure to this file (.pdf, .svg, .png)")
	riders := fs.Float64("riders", 0, "assumed average through-riders on board across the loop; turns added bus-minutes into rider-minutes (0 = report per trip only)")
	return &command{name: "loop", fs: fs, run: func(ctx context.Context, args []string) error {
		var err error
		if o.cfg, err = o.cm.load(); err != nil {
			return err
		}
		names := args
		if len(names) == 0 {
			return errors.New("usage: loopy loop [flags] NAME... (or `all`); names are the config's loops")
		}
		if len(names) == 1 && names[0] == "all" {
			names = nil
			for _, l := range o.cfg.Loops {
				names = append(names, l.Name)
			}
		}
		for _, name := range names {
			o.loopName = name
			lp, err := o.cfg.Loop(name)
			if err != nil {
				return err
			}
			o.routes = []string{lp.Route}
			var runs []*speed.Run
			var feed *gtfs.Feed
			if ds, err := selectDays(o.cm.data, o.days); err == nil && len(ds) > 0 {
				runs, feed, err = loadRuns(o.cm.data, o.routes, ds)
				if err != nil {
					return err
				}
			}
			if feed == nil {
				if feed, err = loadFeed(o.cm.data, "", o.routes, true); err != nil {
					return err
				}
			}
			area := loopArea(feed, lp, 3*o.walk+2000)
			net := loadNetworkIn(ctx, o.cm.data, area)
			blocks := loadBlocksIn(o, area)
			rep, err := analyzeLoop(o, feed, lp, runs, net, blocks)
			if err != nil {
				return err
			}
			printReport(os.Stdout, o, feed, rep, *riders)
			if *out != "" {
				fo := *o
				fo.layers = parseLayers("default")
				fo.out = *out
				if len(names) > 1 {
					fo.out = strings.Replace(*out, ".", "-"+name+".", 1)
				}
				if err := drawFigure(ctx, &fo, rep); err != nil {
					return err
				}
			}
		}
		return nil
	}}
}

// loopArea is a box around the loop's entry and exit stops, grown by pad metres.
func loopArea(f *gtfs.Feed, lp *config.Loop, pad float64) (bb geo.BBox) {
	bb = geo.EmptyBBox()
	for _, id := range []string{lp.EntryStop, lp.ExitStop} {
		if s := f.Stops[id]; s != nil {
			bb.Extend(s.XY)
		}
	}
	return bb.Pad(pad)
}

func analyzeLoop(o *mapOpts, feed *gtfs.Feed, lp *config.Loop, runs []*speed.Run, net *osm.Network, blocks []census.Block) (*loop.Report, error) {
	in := loop.Inputs{
		Feed: feed, Loop: lp, Runs: runs, Periods: o.cfg.Periods, Blocks: blocks,
		WalkDist: o.walk, Compare: o.compare, Approach: o.approach,
		Day: feed.TypicalDay(firstDay(feed), time.Tuesday),
	}
	for i := range o.cfg.Loops {
		if sib := &o.cfg.Loops[i]; sib.Route == lp.Route && sib.Name != lp.Name {
			in.Siblings = append(in.Siblings, sib)
		}
	}
	if net != nil {
		in.Walk = walkshed.Build(net)
		in.Net = net
	}
	if st, err := gtfs.LoadStations(gtfs.RailPath(o.cm.data)); err == nil {
		in.Stations = st
	} else {
		log.Printf("no Metrorail check: %v", err)
	}
	var err error
	if in.Ridership, err = loadRidership(o, feed, []string{lp.Route}); err != nil {
		return nil, err
	}
	return loop.Analyze(in)
}

func firstDay(f *gtfs.Feed) time.Time {
	now := time.Now().In(rt.Local)
	d := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.Local)
	if s := f.Start(); s.After(d) {
		return s
	}
	return d
}

func printReport(w *os.File, o *mapOpts, f *gtfs.Feed, r *loop.Report, riders float64) {
	l := r.Loop
	fmt.Fprintf(w, "\n== %s: route %s", l.Name, l.Route)
	if l.Direction != nil {
		fmt.Fprintf(w, " dir %d", *l.Direction)
	}
	fmt.Fprintf(w, " (shape %s, %d weekday trips run it)\n", r.Pattern.ShapeID, r.TripsPerDay)
	fmt.Fprintf(w, "   %s (%s) -> %s (%s), %d stops only the loop serves",
		stopName(f, l.EntryStop), l.EntryStop, stopName(f, l.ExitStop), l.ExitStop, len(r.LoopStops))
	if len(r.Twins) > 0 {
		fmt.Fprintf(w, " (both directions: also runs as %s)", strings.Join(r.Twins, ", "))
	}
	fmt.Fprintln(w)
	fmt.Fprintf(w, "   loop %.2f km   bypass %.2f km (%s)\n", (r.B-r.A)/1000, r.BypassLen/1000, r.BypassHow)
	for _, ra := range r.Rail {
		how := "shortens the transfer walk to"
		if ra.Only {
			how = "is the route's only access to"
		}
		fmt.Fprintf(w, "   loop %s Metrorail %s (loop stop %.0f m from an entrance; nearest other %s stop %.0f m)\n",
			how, ra.Station.Name, ra.LoopDist, l.Route, ra.OtherDist)
	}
	if len(r.Rail) > 0 {
		fmt.Fprintln(w, "     -> the loop's job is likely the rail transfer; residents and jobs below understate it,")
		fmt.Fprintln(w, "        and loop time may include a scheduled hold at the station")
	}

	fmt.Fprintln(w, "\n   time through the loop, entry stop to exit stop (observed runs):")
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', tabwriter.AlignRight)
	fmt.Fprintln(tw, "   period\truns\tloop p15\tp50\tp85\tcorridor km/h\tbypass est\tadded p50\tadded p85\t")
	for _, p := range r.Periods {
		if p.N == 0 {
			fmt.Fprintf(tw, "   %s\t0\t-\t-\t-\t-\t-\t-\t-\t\n", p.Name)
			continue
		}
		fmt.Fprintf(tw, "   %s\t%d\t%s\t%s\t%s\t%.1f\t%s\t%s\t%s\t\n", p.Name, p.N,
			mins(p.LoopP15), mins(p.LoopP50), mins(p.LoopP85), p.CorridorP50*kmh, mins(p.BypassP50), mins(p.AddedP50), mins(p.AddedP85))
	}
	tw.Flush()
	printRiders(w, o, f, r)

	if r.LoopShed == nil {
		fmt.Fprintln(w, "\n   coverage: needs OSM and Census layers (loopy fetch osm; loopy fetch census)")
		return
	}
	alt := "the rest of route " + l.Route
	if o.compare == "system" {
		alt = "any other bus stop"
	}
	how := "2020 Census + LODES as downloaded, blocks by internal point"
	if o.people == "layer" {
		how = "corrected layer; large blocks by building"
	}
	fmt.Fprintf(w, "\n   within %.0f m walk of a loop stop (network distance; %s):\n", o.walk, how)
	fmt.Fprintf(w, "     served           %6d residents %6d jobs %6d students  (%d blocks)\n", r.Served.Pop, r.Served.Jobs, r.Served.Stud, r.Served.Blocks)
	fmt.Fprintf(w, "     only by the loop %6d residents %6d jobs %6d students  (not within %.0f m of %s)\n", r.Unique.Pop, r.Unique.Jobs, r.Unique.Stud, o.walk, alt)
	fmt.Fprintf(w, "     stranded         %6d residents %6d jobs %6d students  (not within %.0f m either)\n", r.Stranded.Pop, r.Stranded.Jobs, r.Stranded.Stud, 2*o.walk)

	for i, p := range r.Periods {
		if p.Name != o.period {
			continue
		}
		busMin, ok := r.DailyBusMinutes(i)
		if !ok {
			fmt.Fprintf(w, "\n   cost (%s): not enough observed runs in every direction yet\n", p.Name)
			break
		}
		fmt.Fprintf(w, "\n   cost (%s median added time x weekday trips):\n", p.Name)
		fmt.Fprintf(w, "     %-10s %.1f min x %d trips\n", r.Loop.Name, p.AddedP50/60, r.TripsPerDay)
		for _, t := range r.TwinTimes {
			fmt.Fprintf(w, "     %-10s %.1f min x %d trips\n", t.Name, t.Periods[i].AddedP50/60, t.TripsPerDay)
		}
		fmt.Fprintf(w, "     = %.0f bus-minutes a weekday\n", busMin)
		if u := r.Unique.Total(); u > 0 && busMin > 0 {
			fmt.Fprintf(w, "     %.0f residents+jobs served only by the loop per daily bus-hour it costs\n", float64(u)/(busMin/60))
		}
		if rd := r.Riders; rd != nil && len(rd.Stops) > 0 && busMin > 0 {
			fmt.Fprintf(w, "     %.0f boardings + alightings at the loop's stops per daily bus-hour it costs%s\n", rd.Loop.Total()/(busMin/60), demoTag(o))
		}
		if riders > 0 {
			fmt.Fprintf(w, "     at %.0f through-riders a trip: %.0f rider-hours a weekday\n", riders, busMin*riders/60)
		}
	}
}

// printRiders reports boardings and alightings at the loop's stops, when there is a
// ridership file.
func printRiders(w io.Writer, o *mapOpts, f *gtfs.Feed, r *loop.Report) {
	rd := r.Riders
	if rd == nil {
		return
	}
	var stops string
	switch n := len(rd.Stops) + len(rd.Missing); n {
	case 0:
		fmt.Fprintln(w, "\n   riders: the loop has no stops of its own")
		return
	case 1:
		stops = "one stop"
	default:
		stops = fmt.Sprintf("%d stops", n)
	}
	fmt.Fprintf(w, "\n   riders at the loop's %s, route %s only, average weekday (%s):\n", stops, r.Loop.Route, o.riders.Source)
	if len(rd.Stops) == 0 {
		fmt.Fprintln(w, "     no ridership figures")
		return
	}
	fmt.Fprintf(w, "     %.0f boardings, %.0f alightings", rd.Loop.Ons, rd.Loop.Offs)
	if t := rd.Route.Total(); t > 0 {
		fmt.Fprintf(w, ": %.1f%% of the route's %.0f", 100*rd.Loop.Total()/t, t)
	}
	fmt.Fprintln(w)
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	for _, s := range rd.Stops[:min(5, len(rd.Stops))] {
		fmt.Fprintf(tw, "       %s (%s)\t%.0f on\t%.0f off\n", stopName(f, s.StopID), s.StopID, s.Ons, s.Offs)
	}
	tw.Flush()
	if len(rd.Stops) > 5 {
		fmt.Fprintf(w, "       and %d quieter stops\n", len(rd.Stops)-5)
	}
	if len(rd.Missing) > 0 {
		names := make([]string, len(rd.Missing))
		for i, id := range rd.Missing {
			names[i] = fmt.Sprintf("%s (%s)", stopName(f, id), id)
		}
		fmt.Fprintf(w, "     no figure for %d, not counted above: %s\n", len(names), strings.Join(names, ", "))
	}
}

func mins(s float64) string {
	if math.IsNaN(s) {
		return "-"
	}
	return fmt.Sprintf("%.1fm", s/60)
}
