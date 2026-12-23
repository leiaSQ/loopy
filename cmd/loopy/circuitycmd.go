package main

import (
	"cmp"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"slices"
	"strconv"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leiaSQ/loopy/internal/circuity"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/osm"
)

func circuityCmd() *command {
	fs := flag.NewFlagSet("circuity", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	every := fs.Bool("variants", false, "list every variant a route runs on a weekday, not only each direction's busiest")
	csvPath := fs.String("csv", "", "write every variant's figures to this file")
	geojson := fs.String("geojson", "", "write each variant's route and direct path to this file, to check them on a map (QGIS)")
	tex := fs.String("tex", "", "write a table of the routes as LaTeX (needs booktabs) to this file")
	return &command{name: "circuity", fs: fs, run: func(ctx context.Context, args []string) error {
		if len(args) == 0 {
			return errors.New("usage: loopy circuity [flags] ROUTE|GROUP... (or `all`)")
		}
		cfg, err := cm.load()
		if err != nil {
			return err
		}
		routes := cfg.Routes(strings.Join(args, ","))
		if slices.Equal(args, []string{"all"}) {
			routes = nil
		}
		feed, err := loadFeed(cm.data, "", routes, true)
		if err != nil {
			return err
		}
		for _, r := range routes {
			if feed.Routes[r] == nil {
				return fmt.Errorf("no route or group %q", r)
			}
		}
		roads, err := osm.Drive(ctx, cm.data, log.Printf)
		if err != nil {
			return err
		}
		day := feed.TypicalDay(firstDay(feed), time.Tuesday)
		vs := variants(feed, day)
		log.Printf("GTFS %s, trips of %s, %d variants", feed.Version, day.Format("Mon 2006-01-02"), len(vs))
		net := circuity.New(roads)
		for _, v := range vs {
			v.measure(net)
		}
		printCircuity(feed, vs, *every)
		if *csvPath != "" {
			if err := writeCircuityCSV(*csvPath, feed, vs); err != nil {
				return err
			}
		}
		if *tex != "" {
			if err := os.WriteFile(*tex, []byte(circuityTeX(vs)), 0o644); err != nil {
				return err
			}
		}
		if *geojson != "" {
			return writeCircuityGeoJSON(*geojson, vs)
		}
		return nil
	}}
}

// variant is a path a route runs: patterns that differ only in which stops they call at
// between the same ends are one.
type variant struct {
	pat      *gtfs.Pattern
	from, to float64 // the first and last stops' measures on the shape
	trips    int     // on the weekday
	path     circuity.Path
	err      error
}

// circular is how close a route's ends must be, as a share of its length, for it to
// count as a circuit. It goes nowhere, so there is nothing to compare its length with.
const circular = 0.1

func (v *variant) len() float64 { return v.to - v.from }

func (v *variant) straight() float64 {
	return geo.Dist(v.pat.Shape.At(v.from), v.pat.Shape.At(v.to))
}

func (v *variant) measure(n *circuity.Net) {
	if v.straight() < circular*v.len() {
		v.err = errors.New("circuit: it ends about where it starts")
		return
	}
	v.path, v.err = n.Direct(v.pat.Shape, v.from, v.to)
}

func variants(f *gtfs.Feed, day time.Time) []*variant {
	byKey := map[string]*variant{}
	var out []*variant
	for _, p := range f.Patterns() {
		n := 0
		for _, t := range p.Trips {
			if f.Active(f.Trips[t].ServiceID, day) {
				n++
			}
		}
		first, last := p.Stops[0], p.Stops[len(p.Stops)-1]
		if n == 0 || last.M <= first.M {
			continue
		}
		k := strings.Join([]string{p.RouteID, p.ShapeID, first.StopID, last.StopID}, "|")
		v := byKey[k]
		if v == nil {
			v = &variant{pat: p, from: first.M, to: last.M}
			byKey[k] = v
			out = append(out, v)
		}
		v.trips += n
	}
	slices.SortStableFunc(out, func(a, b *variant) int {
		return cmp.Or(cmp.Compare(a.pat.RouteID, b.pat.RouteID), cmp.Compare(a.pat.Dir, b.pat.Dir), cmp.Compare(b.trips, a.trips))
	})
	return out
}

func printCircuity(f *gtfs.Feed, vs []*variant, every bool) {
	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "route\tdir\ttrips\troute km\tdirect km\tcircuity\tfrom -> to\tdirect path")
	for i, v := range vs {
		p := v.pat
		if i > 0 && vs[i-1].pat.RouteID == p.RouteID && vs[i-1].pat.Dir == p.Dir && !every {
			continue
		}
		ends := fmt.Sprintf("%.28s -> %.28s", stopName(f, p.Stops[0].StopID), stopName(f, p.Stops[len(p.Stops)-1].StopID))
		fmt.Fprintf(tw, "%s\t%d\t%d\t%.2f\t", p.RouteID, p.Dir, v.trips, v.len()/1000)
		if v.err != nil {
			fmt.Fprintf(tw, "-\t-\t%s\t%v\n", ends, v.err)
			continue
		}
		fmt.Fprintf(tw, "%.2f\t%.2f\t%s\t%s\n", v.path.Len/1000, v.len()/v.path.Len, ends, v.describe())
	}
	tw.Flush()

	fmt.Println("\nwhole route, all weekday trips:")
	for _, vs := range byRoute(vs) {
		id := vs[0].pat.RouteID
		all, left := wholeRoute(vs)
		note := ""
		if left > 0 {
			note = fmt.Sprintf("   (%d trips left out)", left)
		}
		if all == 0 {
			fmt.Printf("  %-6s    -%s\n", id, note)
			continue
		}
		fmt.Printf("  %-6s %.2f%s\n", id, all, note)
	}
}

// byRoute cuts the sorted variants into one run per route.
func byRoute(vs []*variant) [][]*variant {
	var out [][]*variant
	for i, v := range vs {
		if i == 0 || vs[i-1].pat.RouteID != v.pat.RouteID {
			out = append(out, nil)
		}
		out[len(out)-1] = append(out[len(out)-1], v)
	}
	return out
}

// wholeRoute weighs every variant of a route by its trips: the distance its buses drive
// over the distance they would by the direct paths. 0 means no variant has one; left
// counts the trips of those that do not.
func wholeRoute(vs []*variant) (circ float64, left int) {
	var run, direct float64
	for _, v := range vs {
		if v.err != nil {
			left += v.trips
			continue
		}
		run += v.len() * float64(v.trips)
		direct += v.path.Len * float64(v.trips)
	}
	if direct == 0 {
		return 0, left
	}
	return run / direct, left
}

func circuityTeX(vs []*variant) string {
	var b strings.Builder
	p := func(f string, a ...any) { fmt.Fprintf(&b, f+"\n", a...) }
	p("%% Generated by loopy circuity; do not edit by hand.")
	p(`\begin{table}[H]\centering\small`)
	p(`\caption{Circuity: the route's length between its first and last stops over the shortest legal drive between them. Each direction's busiest variant; \emph{All trips} weighs every variant by its weekday trips.}`)
	p(`\begin{tabular}{l*{2}{@{\hskip 1.5em}rrr}@{\hskip 1.5em}r}\toprule`)
	p(` & \multicolumn{3}{c}{Direction 0} & \multicolumn{3}{c}{Direction 1} & All trips \\`)
	p(`Route & Route (km) & Direct (km) & Circuity & Route (km) & Direct (km) & Circuity & Circuity \\ \midrule`)
	for _, vs := range byRoute(vs) {
		row := []string{texEscape.Replace(vs[0].pat.RouteID)}
		for dir := range 2 {
			i := slices.IndexFunc(vs, func(v *variant) bool { return v.pat.Dir == dir }) // busiest first
			switch {
			case i < 0:
				row = append(row, "--", "--", "--")
			case vs[i].err != nil:
				row = append(row, fmt.Sprintf("%.1f", vs[i].len()/1000), "--", "--")
			default:
				v := vs[i]
				row = append(row, fmt.Sprintf("%.1f", v.len()/1000), fmt.Sprintf("%.1f", v.path.Len/1000), fmt.Sprintf("%.2f", v.len()/v.path.Len))
			}
		}
		if all, _ := wholeRoute(vs); all > 0 {
			row = append(row, fmt.Sprintf("%.2f", all))
		} else {
			row = append(row, "--")
		}
		p(`%s \\`, strings.Join(row, " & "))
	}
	p(`\bottomrule\end{tabular}\end{table}`)
	return b.String()
}

// describe names the roads that make up most of the direct path.
func (v *variant) describe() string {
	if v.path.Same {
		return "the route's own: nothing legal is shorter"
	}
	var names []string
	for _, u := range v.path.Via {
		if u.Len >= 0.08*v.path.Len {
			names = append(names, u.Name)
		}
	}
	s := strings.Join(names, ", ")
	if v.path.Along > 0 {
		s += fmt.Sprintf(" (first follows the route %.0f m at its ends)", v.path.Along)
	}
	return s
}

func writeCircuityCSV(path string, f *gtfs.Feed, vs []*variant) error {
	out, err := os.Create(path)
	if err != nil {
		return err
	}
	defer out.Close()
	w := csv.NewWriter(out)
	w.Write([]string{"route", "direction", "shape", "from", "to", "weekday_trips", "route_m", "direct_m", "straight_m", "circuity", "note"})
	for _, v := range vs {
		p := v.pat
		row := []string{p.RouteID, strconv.Itoa(p.Dir), p.ShapeID, stopName(f, p.Stops[0].StopID), stopName(f, p.Stops[len(p.Stops)-1].StopID),
			strconv.Itoa(v.trips), fmt.Sprintf("%.0f", v.len()), "", fmt.Sprintf("%.0f", v.straight()), "", ""}
		if v.err != nil {
			row[10] = v.err.Error()
		} else {
			row[7], row[9], row[10] = fmt.Sprintf("%.0f", v.path.Len), fmt.Sprintf("%.3f", v.len()/v.path.Len), v.describe()
		}
		w.Write(row)
	}
	w.Flush()
	return w.Error()
}

func writeCircuityGeoJSON(path string, vs []*variant) error {
	var feats []any
	add := func(v *variant, kind string, l *geo.Line) {
		var cs [][2]float64
		for _, p := range l.Pts {
			lon, lat := geo.FromUTM(p)
			cs = append(cs, [2]float64{lon, lat})
		}
		feats = append(feats, map[string]any{"type": "Feature",
			"properties": map[string]any{"route": v.pat.RouteID, "direction": v.pat.Dir, "shape": v.pat.ShapeID, "path": kind, "trips": v.trips, "metres": l.Length()},
			"geometry":   map[string]any{"type": "LineString", "coordinates": cs}})
	}
	for _, v := range vs {
		add(v, "route", v.pat.Shape.Slice(v.from, v.to))
		if v.err == nil {
			add(v, "direct", v.path.Line)
		}
	}
	b, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": feats})
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}
