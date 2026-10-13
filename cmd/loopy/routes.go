package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"slices"
	"time"

	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/rt"
)

// loadFeed opens the static GTFS current on day ("" = the newest one).
func loadFeed(data, day string, routes []string, withTimes bool) (*gtfs.Feed, error) {
	var v gtfs.Version
	if day == "" {
		var ok bool
		if v, ok = gtfs.Latest(data); !ok {
			return nil, errors.New("no static GTFS archived; run: loopy fetch gtfs")
		}
	} else {
		var ok bool
		var err error
		if v, ok, err = gtfs.For(data, day); err != nil {
			return nil, err
		} else if !ok {
			log.Printf("warning: %s predates every archived GTFS; using %s, trip_ids may not match", day, v.Path)
		}
	}
	return gtfs.Load(v.Path, routes, withTimes)
}

// headwayWindows are where "frequent" is judged: weekday 7-10, 10-13, 13-16, 16-19. A
// route counts as frequent only if its worst window is, so a peak-only route with 6
// minute rush service and hourly middays is not.
var headwayWindows = [][2]int{{7 * 3600, 10 * 3600}, {10 * 3600, 13 * 3600}, {13 * 3600, 16 * 3600}, {16 * 3600, 19 * 3600}}

type routeLoops struct {
	route   *gtfs.Route
	worst   [2]float64 // worst-window headway per direction, minutes
	loops   []loop.Detected
	tripsOf map[*gtfs.Pattern]int
}

func routesCmd() *command {
	fs := flag.NewFlagSet("routes", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	maxHW := fs.Float64("max-headway", 13, "frequent = worst 3-hour weekday window (7am-7pm) averages this many minutes or better, in both directions. 13 admits WMATA's 12-minute routes, whose 3-hour windows can average 12.9 when 14 trips fall in them")
	all := fs.Bool("all", false, "list every route, not only frequent ones with loops")
	infrequent := fs.Bool("infrequent", false, "list the routes that fail -max-headway (and have loops) instead of those that pass; -write then names the group \"infrequent-loops\"")
	terminal := fs.Bool("terminal", false, "also report turnaround loops at route ends (normally hidden: cutting one is a different question)")
	write := fs.Bool("write", false, "add the listed routes' loops and a group of those routes (\"frequent-loops\", or \"infrequent-loops\" with -infrequent) to -config, keeping existing entries")
	minExcess := fs.Float64("min-excess", loop.DefaultParams.MinExcess, "loop detection: smallest along - 2*straight (m) that counts as a deviation")
	return &command{name: "routes", fs: fs, run: func(ctx context.Context, args []string) error {
		feed, err := loadFeed(cm.data, "", nil, true)
		if err != nil {
			return err
		}
		from := time.Now().In(rt.Local)
		if start := feed.Start(); start.After(from) {
			from = start
		}
		day := feed.TypicalDay(time.Date(from.Year(), from.Month(), from.Day(), 0, 0, 0, 0, time.Local), time.Tuesday)
		log.Printf("GTFS %s, %d routes, headways from %s", feed.Version, len(feed.Routes), day.Format("Mon 2006-01-02"))

		prm := loop.DefaultParams
		prm.MinExcess = *minExcess
		byRoute := map[string]*routeLoops{}
		for _, p := range feed.Patterns() {
			r := byRoute[p.RouteID]
			if r == nil {
				r = &routeLoops{route: feed.Routes[p.RouteID], tripsOf: map[*gtfs.Pattern]int{}}
				for dir := range 2 {
					r.worst[dir] = slices.Max(feed.Headways(p.RouteID, dir, day, headwayWindows))
				}
				byRoute[p.RouteID] = r
			}
			r.tripsOf[p] = len(p.Trips)
			for _, d := range loop.Detect(p, prm) {
				if d.Terminal && !*terminal {
					continue
				}
				// One physical loop shows up on every pattern of the route; keep the
				// busiest pattern's copy.
				i := slices.IndexFunc(r.loops, func(o loop.Detected) bool { return loop.Same(o, d, 150) })
				switch {
				case i < 0:
					r.loops = append(r.loops, d)
				case len(d.Pattern.Trips) > len(r.loops[i].Pattern.Trips):
					r.loops[i] = d
				}
			}
		}

		var list []*routeLoops
		for _, r := range byRoute {
			frequent := r.worst[0] <= *maxHW && r.worst[1] <= *maxHW
			if *all || (frequent != *infrequent && len(r.loops) > 0) {
				list = append(list, r)
			}
		}
		slices.SortFunc(list, func(a, b *routeLoops) int { return cmp.Compare(a.route.ID, b.route.ID) })

		fmt.Printf("%-6s %-34s %7s %7s  %s\n", "route", "name", "hw dir0", "hw dir1", "loops (dir: entry stop -> exit stop, loop length / straight-line gap)")
		for _, r := range list {
			fmt.Printf("%-6s %-34.34s %7s %7s  %d\n", r.route.ID, r.route.Long, fmtHW(r.worst[0]), fmtHW(r.worst[1]), len(r.loops))
			for _, d := range r.loops {
				en, ex := d.Pattern.Stops[d.Entry], d.Pattern.Stops[d.Exit]
				term := ""
				if d.Terminal {
					term = "  [terminal]"
				}
				fmt.Printf("         dir %d: %s (%s) -> %s (%s), %.0f m / %.0f m, %d stops%s\n",
					d.Pattern.Dir, stopName(feed, en.StopID), en.StopID, stopName(feed, ex.StopID), ex.StopID,
					d.Along, d.Straight, d.Exit-d.Entry-1, term)
			}
		}
		if *write {
			group := "frequent-loops"
			if *infrequent {
				group = "infrequent-loops"
			}
			return writeLoops(cm.config, group, list)
		}
		return nil
	}}
}

func fmtHW(m float64) string {
	if math.IsInf(m, 1) {
		return "-"
	}
	return fmt.Sprintf("%.1fm", m)
}

func stopName(f *gtfs.Feed, id string) string {
	if s := f.Stops[id]; s != nil {
		return s.Name
	}
	return "?"
}

// writeLoops merges detected loops into the config file. Existing loops (matched by
// name) and groups are left untouched, so hand edits survive a re-run.
func writeLoops(path, group string, list []*routeLoops) error {
	var raw map[string]any
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, &raw); err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	if raw == nil {
		raw = map[string]any{}
	}
	groups, _ := raw["groups"].(map[string]any)
	if groups == nil {
		groups = map[string]any{}
	}
	loopsRaw, _ := raw["loops"].([]any)
	have := map[string]bool{}
	for _, l := range loopsRaw {
		if m, ok := l.(map[string]any); ok {
			have[fmt.Sprint(m["name"])] = true
		}
	}

	var routes []string
	added := 0
	for _, r := range list {
		routes = append(routes, r.route.ID)
		for i, d := range r.loops {
			name := fmt.Sprintf("%s-d%d-%d", r.route.ID, d.Pattern.Dir, i+1)
			if have[name] {
				continue
			}
			dir := d.Pattern.Dir
			loopsRaw = append(loopsRaw, config.Loop{
				Name: name, Route: r.route.ID, Direction: &dir,
				EntryStop: d.Pattern.Stops[d.Entry].StopID, ExitStop: d.Pattern.Stops[d.Exit].StopID,
				Note: fmt.Sprintf("auto-detected on shape %s: %.0f m loop, %.0f m straight-line gap", d.Pattern.ShapeID, d.Along, d.Straight),
			})
			added++
		}
	}
	if _, ok := groups[group]; !ok {
		groups[group] = routes
	}
	raw["groups"], raw["loops"] = groups, loopsRaw
	b, err := json.MarshalIndent(raw, "", "  ")
	if err != nil {
		return err
	}
	log.Printf("%s: %d loops added", path, added)
	return os.WriteFile(path, append(b, '\n'), 0o644)
}
