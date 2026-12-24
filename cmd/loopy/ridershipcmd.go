package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"image/color"
	"io"
	"log"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/render"
	"github.com/leiaSQ/loopy/internal/ridership"
	"github.com/leiaSQ/loopy/internal/tns"
)

func ridershipCmd() *command {
	fs := flag.NewFlagSet("ridership", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	admin := fs.String("tns-admin", "", "directory holding tnsnames.ora (default: $TNS_ADMIN, else $ORACLE_HOME/network/admin)")
	cfgPath := fs.String("ridership-config", "ridership.json", "file with the tnsnames alias and the query")
	from := fs.String("from", "", "pull: first service day, YYYY-MM-DD, for :from_date in the query")
	to := fs.String("to", "", "pull: last service day, YYYY-MM-DD, for :to_date in the query")
	return &command{name: "ridership", fs: fs, run: func(ctx context.Context, args []string) error {
		usage := errors.New("usage: loopy ridership [flags] init|aliases|check|describe TABLE|pull|demo")
		if len(args) == 0 {
			return usage
		}
		want := 1
		if args[0] == "describe" {
			want = 2
		}
		if len(args) != want {
			return usage
		}
		switch args[0] {
		case "init":
			f, err := os.OpenFile(*cfgPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
			if err != nil {
				return err
			}
			if _, err := io.WriteString(f, ridership.Example); err != nil {
				f.Close()
				return err
			}
			log.Printf("wrote %s", *cfgPath)
			return f.Close()
		case "aliases":
			f, err := loadTNS(*admin)
			if err != nil {
				return err
			}
			for _, a := range f.Aliases() {
				fmt.Println(a)
			}
			return nil
		case "check":
			db, err := openRidership(ctx, *cfgPath, *admin)
			if err != nil {
				return err
			}
			defer db.Close()
			// The login is what is being checked; not every account can read the version.
			v, err := db.Version(ctx)
			if err != nil {
				v = "server version not readable: " + err.Error()
			}
			fmt.Printf("logged in (%s)\n", v)
			return nil
		case "describe":
			db, err := openRidership(ctx, *cfgPath, *admin)
			if err != nil {
				return err
			}
			defer db.Close()
			name, cols, err := db.Describe(ctx, args[1])
			if err != nil {
				return err
			}
			fmt.Println(name)
			tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
			for _, c := range cols {
				null := ""
				if c.Null == "N" {
					null = "not null"
				}
				fmt.Fprintf(tw, "  %s\t%s\t%s\n", c.Name, c.Type, null)
			}
			return tw.Flush()
		case "pull":
			return pullRidership(ctx, cm.data, *cfgPath, *admin, *from, *to)
		case "demo":
			v, ok := gtfs.Latest(cm.data)
			if !ok {
				return errors.New("no static GTFS to take stops from (loopy fetch gtfs)")
			}
			f, err := gtfs.Load(v.Path, nil, true)
			if err != nil {
				return err
			}
			t := ridership.Demo(f)
			path := filepath.Join(ridership.Dir(cm.data), "demo.csv")
			if err := t.Write(path); err != nil {
				return err
			}
			log.Printf("wrote %s: %d made-up stop and route rows; use it with -ridership %s", path, len(t.Rows), path)
			return nil
		}
		return usage
	}}
}

func loadTNS(admin string) (*tns.File, error) {
	dir, err := tns.Dir(admin)
	if err != nil {
		return nil, err
	}
	return tns.Load(dir)
}

func openRidership(ctx context.Context, cfgPath, admin string) (*ridership.DB, error) {
	c, err := ridership.LoadConfig(cfgPath)
	if err != nil {
		return nil, err
	}
	f, err := loadTNS(admin)
	if err != nil {
		return nil, err
	}
	desc, err := f.Resolve(c.Alias)
	if err != nil {
		return nil, err
	}
	user, pw := os.Getenv("LOOPY_ORACLE_USER"), os.Getenv("LOOPY_ORACLE_PASSWORD")
	if user == "" || pw == "" {
		return nil, errors.New("LOOPY_ORACLE_USER and LOOPY_ORACLE_PASSWORD must both be set")
	}
	log.Printf("connecting to %s as %s", c.Alias, user)
	db, err := ridership.Open(ctx, desc, user, pw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", c.Alias, err)
	}
	return db, nil
}

func pullRidership(ctx context.Context, data, cfgPath, admin, from, to string) error {
	c, err := ridership.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	var days [2]time.Time
	for i, s := range []string{from, to} {
		if s == "" {
			continue
		}
		if days[i], err = time.Parse(time.DateOnly, s); err != nil {
			return fmt.Errorf("-from and -to take YYYY-MM-DD: %w", err)
		}
	}
	query, err := c.SQL(days[0], days[1])
	if err != nil {
		return fmt.Errorf("%s: %w", cfgPath, err)
	}
	db, err := openRidership(ctx, cfgPath, admin)
	if err != nil {
		return err
	}
	defer db.Close()
	rows, skipped, err := db.Pull(ctx, query)
	if err != nil {
		return err
	}
	if skipped > 0 {
		log.Printf("left out %d rows with no stop, route or count", skipped)
	}
	t := &ridership.Table{Source: c.Source, Rows: rows}
	if t.Source == "" {
		t.Source = "average weekday"
	}
	if from != "" && to != "" {
		t.Source += ", " + from + " to " + to
	}
	path := filepath.Join(ridership.Dir(data), time.Now().Format(time.DateOnly)+".csv")
	if err := t.Write(path); err != nil {
		return err
	}
	var sum ridership.Count
	for _, r := range rows {
		sum = sum.Plus(r.Count)
	}
	log.Printf("wrote %s: %d stop and route rows, %.0f boardings and %.0f alightings a weekday", path, len(rows), sum.Ons, sum.Offs)
	return nil
}

// ------------------------------------------------------------- in reports and figures

// lastRiders remembers the most recent match, which a loop's report and figure share.
var lastRiders struct {
	path   string
	feed   *gtfs.Feed
	routes []string
	d      *ridership.Data
}

// loadRidership sets o.riders to the ridership -ridership asks for, matched to feed, and
// returns it. Having none is normal under auto: the result is nil.
func loadRidership(o *mapOpts, feed *gtfs.Feed, routes []string) (*ridership.Data, error) {
	o.riders = nil
	path := o.ridership
	switch path {
	case "", "off":
		return nil, nil
	case "auto":
		if path = ridership.Latest(o.cm.data); path == "" {
			return nil, nil
		}
	}
	if l := &lastRiders; l.path == path && l.feed == feed && slices.Equal(l.routes, routes) {
		o.riders = l.d
		return l.d, nil
	}
	t, err := ridership.Read(path)
	if err != nil {
		return nil, err
	}
	d, err := t.Match(feed, routes)
	if err != nil {
		return nil, err
	}
	if t.Demo {
		log.Printf("%s: %s", path, ridership.DemoNotice)
	}
	if d.Unmatched > 0 {
		log.Printf("%s: %d stops with %.0f ons + offs on %s are not in the GTFS feed and are left out",
			path, d.Unmatched, d.UnmatchedRiders, strings.Join(routes, ","))
	}
	for _, r := range routes {
		if d.Route(r).Total() == 0 {
			log.Printf("%s: no riders on route %s", path, r)
		}
	}
	lastRiders.path, lastRiders.feed, lastRiders.routes, lastRiders.d = path, feed, slices.Clone(routes), d
	o.riders = d
	return d, nil
}

func demoTag(o *mapOpts) string {
	if o.riders != nil && o.riders.Demo {
		return " (demo data)"
	}
	return ""
}

var noRidersFill = color.RGBA{0xb0, 0xb0, 0xb0, 0xff}

const (
	riderMaxR = 2.8  // mm, the figure's busiest stop
	noRidersR = 0.55 // a stop the ridership file has no figure for
)

// riderRadius sizes a dot so that its area follows ridership. Quiet stops stop shrinking
// at the size where they can still be seen.
func riderRadius(v, busiest float64) float64 {
	return math.Max(0.4, riderMaxR*math.Sqrt(v/busiest))
}

// riderTicks are the round values the size legend shows, up to the busiest stop.
func riderTicks(busiest float64) []float64 {
	step := math.Pow(10, math.Floor(math.Log10(busiest)))
	top := step
	for _, k := range []float64{2, 5} {
		if k*step <= busiest {
			top = k * step
		}
	}
	return []float64{top / 10, top / 2, top}
}

// drawStops draws the patterns' stops, loop-only ones in green, sized by ons + offs on
// the figure's routes if there is ridership. It returns the busiest stop's figure, or 0
// if the dots are not sized.
func drawStops(m *render.Map, o *mapOpts, feed *gtfs.Feed, pats []*gtfs.Pattern, rep *loop.Report) float64 {
	type dot struct {
		xy   geo.XY
		n    float64
		ok   bool
		fill color.Color
	}
	var dots []dot
	busiest := 0.0
	seen := map[string]bool{}
	for _, p := range pats {
		for _, s := range p.Stops {
			st := feed.Stops[s.StopID]
			if st == nil || seen[s.StopID] {
				continue
			}
			seen[s.StopID] = true
			d := dot{xy: st.XY, fill: color.RGBA{0xff, 0xff, 0xff, 0xff}}
			if rep != nil && slices.Contains(rep.LoopStops, s.StopID) {
				d.fill = loopShedLine
			}
			if o.riders != nil {
				var c ridership.Count
				c, d.ok = o.riders.At(s.StopID, o.routes...)
				d.n = c.Total()
				if m.Extent.Contains(st.XY) {
					busiest = math.Max(busiest, d.n)
				}
			}
			dots = append(dots, d)
		}
	}
	ink := color.RGBA{0x22, 0x22, 0x22, 0xff}
	if busiest == 0 {
		for _, d := range dots {
			m.Dot(d.xy, 0.75, d.fill, ink, 0.25)
		}
		return 0
	}
	// Big ones first, so none hides a smaller neighbour.
	slices.SortStableFunc(dots, func(a, b dot) int { return cmp.Compare(b.n, a.n) })
	for _, d := range dots {
		if !d.ok {
			m.Dot(d.xy, noRidersR, noRidersFill, ink, 0.25)
			continue
		}
		m.Dot(d.xy, riderRadius(d.n, busiest), d.fill, ink, 0.25)
	}
	return busiest
}
