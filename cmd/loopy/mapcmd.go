package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image/color"
	"log"
	"math"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/config"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/loop"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/render"
	"github.com/leiaSQ/loopy/internal/ridership"
	"github.com/leiaSQ/loopy/internal/speed"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

var allLayers = []string{"blocks", "roads", "paths", "walkshed", "routes", "speed", "stops", "rail", "bypass", "labels"}

// mapOpts is everything a figure needs, shared by `loopy map` and `loopy loop -out`.
type mapOpts struct {
	cm       common
	cfg      *config.Config
	routes   []string
	loopName string
	layers   []string
	period   string
	days     string
	bin      float64
	walk     float64
	width    float64
	pad      float64
	bbox     string
	title    string
	compare  string
	approach float64
	out      string
	people   string
	layerCfg string

	ridership string          // -ridership
	riders    *ridership.Data // set by loadRidership; nil = none
}

func (o *mapOpts) has(layer string) bool { return slices.Contains(o.layers, layer) }

func mapCmd() *command {
	fs := flag.NewFlagSet("map", flag.ContinueOnError)
	o := &mapOpts{}
	o.cm.define(fs)
	group := fs.String("group", "", "route group(s) or route_ids to draw, comma-separated")
	fs.StringVar(&o.loopName, "loop", "", "draw one loop's figure: its route's speeds, the loop and rest-of-route walksheds, and the bypass (overrides -group)")
	layers := fs.String("layers", "default", "comma list from: "+strings.Join(allLayers, ", ")+". default = every layer whose data exists; prefix a name with - to drop it from the default (e.g. -layers default,-paths)")
	defineFigureFlags(fs, o)
	fs.StringVar(&o.out, "out", "map.pdf", "output file; .pdf, .svg or .png")
	return &command{name: "map", fs: fs, run: func(ctx context.Context, args []string) error {
		var err error
		if o.cfg, err = o.cm.load(); err != nil {
			return err
		}
		o.routes = o.cfg.Routes(*group)
		o.layers = parseLayers(*layers)
		if o.loopName == "" && len(o.routes) == 0 {
			return errors.New("give -group or -loop")
		}
		return drawFigure(ctx, o, nil)
	}}
}

// defineFigureFlags are the flags `map` and `loop` share.
func defineFigureFlags(fs *flag.FlagSet, o *mapOpts) {
	fs.StringVar(&o.period, "period", "all", "time-of-day period for speeds and loop times")
	fs.StringVar(&o.days, "days", "all", "archived days of RT data: all | last:N | YYYY-MM-DD[,..] | FROM..TO")
	fs.Float64Var(&o.bin, "bin", 30, "speed bin length along the shape, m")
	fs.Float64Var(&o.walk, "walk", 400, "walkshed radius along the street network, m (400 m is the usual quarter-mile bus standard)")
	fs.Float64Var(&o.width, "width", 250, "map frame width, mm (250 fits landscape letter/A4 with margins)")
	fs.Float64Var(&o.pad, "pad", 800, "margin around the routes or loop, m")
	fs.StringVar(&o.bbox, "bbox", "", "explicit extent minLon,minLat,maxLon,maxLat (overrides -pad)")
	fs.StringVar(&o.title, "title", "", "figure title (default: generated)")
	fs.StringVar(&o.compare, "compare", "route", "loop coverage: which stops count as an alternative to the loop's: route (the rest of the same route) | system (every bus stop)")
	fs.Float64Var(&o.approach, "approach", 800, "loop times: corridor length either side of the loop whose speed prices the bypass, m")
	fs.StringVar(&o.people, "people", "layer", "residents and jobs from: layer (the corrected layer built by loopy layer, with students; falls back to raw with a warning when it is not built) | raw (2020 Census + LODES as downloaded)")
	fs.StringVar(&o.ridership, "ridership", "auto", "boardings and alightings by stop: auto (the newest dated file in data/ridership, if any) | off | a CSV file from loopy ridership")
	fs.StringVar(&o.layerCfg, "layer-config", "layer.json", "with -people layer: the layer config naming which vintage's layer to read")
}

func parseLayers(s string) []string {
	var out []string
	for l := range strings.SplitSeq(s, ",") {
		l = strings.TrimSpace(l)
		switch {
		case l == "default":
			out = append(out, allLayers...)
		case strings.HasPrefix(l, "-"):
			out = slices.DeleteFunc(out, func(x string) bool { return x == l[1:] })
		case l != "":
			out = append(out, l)
		}
	}
	return out
}

// drawFigure renders a group map or a loop figure. rep may be passed in by `loop`, which
// has already computed it.
func drawFigure(ctx context.Context, o *mapOpts, rep *loop.Report) error {
	pi := slices.Index(o.cfg.PeriodNames(), o.period)
	if pi < 0 {
		_, err := o.cfg.Period(o.period)
		return err
	}
	var lp *config.Loop
	if o.loopName != "" {
		var err error
		if lp, err = o.cfg.Loop(o.loopName); err != nil {
			return err
		}
		o.routes = []string{lp.Route}
	}

	// Speeds need the RT archive; without it the figure falls back to plain routes.
	var runs []*speed.Run
	var feed *gtfs.Feed
	var speedDays []string
	if o.has("speed") || lp != nil {
		ds, err := selectDays(o.cm.data, o.days)
		speedDays = ds
		if err == nil && len(ds) > 0 {
			runs, feed, err = loadRuns(o.cm.data, o.routes, ds)
		}
		if err != nil {
			log.Printf("no speeds: %v", err)
		}
	}
	if feed == nil {
		var err error
		if feed, err = loadFeed(o.cm.data, "", o.routes, true); err != nil {
			return err
		}
	}
	pats := mainPatterns(feed, o.routes)

	extent, err := o.extent(feed, pats, lp)
	if err != nil {
		return err
	}
	work := extent.Pad(2 * o.walk)

	net := loadNetworkIn(ctx, o.cm.data, work)
	blocks := loadBlocksIn(o, work)
	if lp != nil && rep == nil {
		if rep, err = analyzeLoop(o, feed, lp, runs, net, blocks); err != nil {
			return err
		}
	}

	// A loop figure draws the patterns that actually run the loop. The busiest pattern
	// of a route can skip it entirely (A40's loop runs on 5 of its trips), which left
	// the walkshed floating beside a line that never goes there.
	if rep != nil {
		draw := append([]*gtfs.Pattern{rep.Pattern}, rep.TwinPatterns...)
		for _, p := range pats {
			if !slices.ContainsFunc(draw, func(q *gtfs.Pattern) bool { return q.Dir == p.Dir }) {
				draw = append(draw, p)
			}
		}
		pats = draw
	}

	m := render.New(extent, o.width)

	if o.has("blocks") && blocks != nil {
		for i := range blocks {
			b := &blocks[i]
			m.Polygon(b.Rings, render.DensityFill(b.Density()), nil)
		}
	}
	if o.has("paths") && net != nil {
		for i := range net.Ways {
			w := &net.Ways[i]
			if !w.Drive && w.Walk {
				m.Line(w.Pts, render.Stroke{Color: color.RGBA{0x9a, 0x9a, 0x9a, 0xff}, Width: 0.12, Dashes: []float64{0.5, 0.4}, Butt: true})
			}
		}
	}
	if o.has("roads") && net != nil {
		// Minor classes first, so arterials draw over the streets they cross.
		for ci := len(osm.RoadClasses) - 1; ci >= 0; ci-- {
			class := osm.RoadClasses[ci]
			st, ok := render.Road(class, 1)
			if !ok {
				continue
			}
			for i := range net.Ways {
				if w := &net.Ways[i]; w.Class == class {
					m.Line(w.Pts, render.Stroke{Color: st.Color, Width: st.Width})
				}
			}
		}
	}
	// Walksheds go over the streets they follow, as thin opaque lines: wide
	// translucent strokes darkened wherever they overlapped and hid the density
	// shading, which is what the walkshed is there to be read against.
	if o.has("walkshed") && net != nil {
		drawWalksheds(m, o, feed, pats, net, rep)
	}
	if rep != nil && o.has("bypass") {
		m.Line(rep.Bypass.Pts, render.Stroke{Color: color.RGBA{0x11, 0x11, 0x11, 0xff}, Width: 0.7, Dashes: []float64{1.6, 1.0}})
	}

	var profiles map[string]*speed.Profile
	if o.has("speed") && len(runs) > 0 {
		profiles = map[string]*speed.Profile{}
		for _, p := range speed.Bin(runs, o.bin, o.cfg.Periods) {
			profiles[p.Pattern.Key] = p
		}
	}
	drawRoutes(m, o, feed, pats, profiles, pi)

	riderMax := 0.0 // the busiest stop drawn; 0 = stops not sized by ridership
	if o.has("stops") {
		if _, err := loadRidership(o, feed, o.routes); err != nil {
			return err
		}
		riderMax = drawStops(m, o, feed, pats, rep)
	}
	if o.has("rail") {
		if stations, err := gtfs.LoadStations(gtfs.RailPath(o.cm.data)); err == nil {
			for i := range stations {
				st := &stations[i]
				if !extent.Contains(st.Pts[0]) {
					continue
				}
				m.RailMarker(st.Pts[0])
				m.Label(st.Pts[0], 2.2, -1.0, st.Name+" Metro", 6.5, true)
			}
		}
	}
	if o.has("labels") && net != nil {
		labelStreets(m, net, extent)
	}
	if rep != nil && o.has("labels") {
		for _, id := range []string{lp.EntryStop, lp.ExitStop} {
			if st := feed.Stops[id]; st != nil {
				m.Label(st.XY, 1.4, 1.0, st.Name, 6.5, true)
			}
		}
	}

	title, sub := o.title, ""
	if rep != nil {
		if title == "" {
			title = fmt.Sprintf("Route %s loop: %s to %s", lp.Route, stopName(feed, lp.EntryStop), stopName(feed, lp.ExitStop))
		}
		sub = loopSubtitle(rep, o.period)
	} else {
		if title == "" {
			title = "Routes " + strings.Join(o.routes, ", ")
		}
		if profiles != nil {
			sub = fmt.Sprintf("Observed speed (space-mean over ~210 m, dwell included), %s period, %d runs. Each direction drawn on its right of travel.", o.period, len(runs))
		}
	}
	m.Finish(title, sub)
	if riderMax > 0 && o.riders.Demo {
		m.Stamp(ridership.DemoNotice)
	}
	// Legends.
	if profiles != nil {
		m.RampLegend("Bus speed ("+o.period+")", render.SpeedRamp, 0, 40, []float64{0, 10, 20, 30, 40}, "km/h")
	}
	if riderMax > 0 {
		var keys []render.SizeKey
		for _, v := range riderTicks(riderMax) {
			keys = append(keys, render.SizeKey{R: riderRadius(v, riderMax), Label: kfmt(v), Fill: color.White})
		}
		keys = append(keys, render.SizeKey{R: noRidersR, Label: "no figure", Fill: noRidersFill})
		m.SizeLegend("Ons + offs per stop, average weekday", keys, "Ridership: "+o.riders.Source, profiles != nil)
	}
	if o.has("blocks") && blocks != nil {
		items := []render.Swatch{}
		lo := 0.0
		for i, f := range render.DensityFills {
			label := fmt.Sprintf("%s+", kfmt(lo))
			if i < len(render.DensityBreaks) {
				label = fmt.Sprintf("%s-%s", kfmt(lo), kfmt(render.DensityBreaks[i]))
				lo = render.DensityBreaks[i]
			}
			items = append(items, render.Swatch{Label: label, Fill: f})
		}
		m.SwatchLegend("Residents + jobs / km²", items)
	}
	var key []render.Swatch
	if o.has("walkshed") && net != nil {
		if rep != nil {
			key = append(key,
				render.Swatch{Label: fmt.Sprintf("Streets within %.0f m walk only of loop stops", o.walk), Stroke: &render.Stroke{Color: loopShedLine, Width: 0.55}},
				render.Swatch{Label: fmt.Sprintf("Streets within %.0f m of another %s stop", o.walk, o.compareLabel()), Stroke: &render.Stroke{Color: restShedLine, Width: 0.55}},
				render.Swatch{Label: "Outline of that walkshed (streets + 50 m)", Stroke: &render.Stroke{Color: loopShedLine, Width: 1.2}})
		} else {
			key = append(key, render.Swatch{Label: fmt.Sprintf("Streets within %.0f m walk of a stop", o.walk), Stroke: &render.Stroke{Color: restShedLine, Width: 0.55}})
		}
	}
	if rep != nil && o.has("bypass") {
		key = append(key, render.Swatch{Label: "Bypass (" + fmt.Sprintf("%.1f km", rep.BypassLen/1000) + ")", Stroke: &render.Stroke{Color: color.Black, Width: 0.7, Dashes: []float64{1.6, 1.0}}})
	}
	if o.has("rail") {
		key = append(key, render.Swatch{Label: "Metrorail station", Fill: render.RailColor})
	}
	if o.has("stops") {
		key = append(key, render.Swatch{Label: "Bus stop", Fill: color.White})
		if rep != nil {
			key = append(key, render.Swatch{Label: "Loop-only stop", Fill: loopShedLine})
		}
	}
	if len(key) > 0 {
		m.SwatchLegend("Key", key)
	}

	notes := []string{"Streets © OpenStreetMap contributors (ODbL). Schedule: WMATA GTFS " + feed.Version + "."}
	if blocks != nil {
		notes = append(notes, peopleNote[o.people])
	}
	if len(runs) > 0 {
		// No wider than the people line above it: the legends share the bottom band.
		notes = append(notes, "Speeds: WMATA GTFS-RT, "+describeDays(speedDays)+"; dwell included. loopy, "+time.Now().Format("2006-01-02")+".")
	}
	m.Note(notes...)
	if err := m.Write(o.out); err != nil {
		return err
	}
	log.Printf("wrote %s", o.out)
	return nil
}

var (
	// Neon green (#39FF14) darkened at full saturation to 3.14:1 against white, which
	// passes WCAG 2.1 SC 1.4.11 (3:1 for graphical objects); the neon itself is 1.36:1.
	// Lines in it are drawn with a white casing (see cased) so that holds on any fill.
	// Green because the speed ramp (RdYlBu) has none, so it never reads as a speed.
	loopShedLine = color.RGBA{0x26, 0xa8, 0x0d, 0xff}
	restShedLine = color.RGBA{0x6e, 0x6e, 0x6e, 0xff}
	uniqueFill   = render.Alpha(color.RGBA{0x00, 0x96, 0x96, 0xff}, 0.22)
)

// cased draws loop-green lines over a white casing. The green clears 3:1 only against
// white; on the density purples it sits on it falls to 1.2:1, so the casing supplies
// the white it is measured against everywhere on the map. All casings go down before
// any green, or each later casing would cut a white gap through the lines it crosses.
func cased(m *render.Map, lines [][]geo.XY, w float64) {
	for _, l := range lines {
		m.Line(l, render.Stroke{Color: color.White, Width: w + 0.5})
	}
	for _, l := range lines {
		m.Line(l, render.Stroke{Color: loopShedLine, Width: w})
	}
}

func (o *mapOpts) compareLabel() string {
	if o.compare == "system" {
		return "bus"
	}
	return "route " + strings.Join(o.routes, ",")
}

func kfmt(v float64) string {
	if v >= 1000 {
		return fmt.Sprintf("%gk", v/1000)
	}
	return fmt.Sprintf("%g", v)
}

func loopSubtitle(r *loop.Report, period string) string {
	s := fmt.Sprintf("Loop %.1f km vs bypass %.1f km. ", (r.B-r.A)/1000, r.BypassLen/1000)
	for _, p := range r.Periods {
		if p.Name == period && p.N > 0 {
			s += fmt.Sprintf("%s: loop takes %.1f min (median of %d), about %.1f min more than the bypass. ", period, p.LoopP50/60, p.N, p.AddedP50/60)
		}
	}
	if r.LoopShed != nil {
		s += fmt.Sprintf("Only the loop serves %d residents + %d jobs.", r.Unique.Pop, r.Unique.Jobs)
	}
	for _, ra := range r.Rail {
		if ra.Only {
			s += fmt.Sprintf(" It is the route's only access to %s Metro.", ra.Station.Name)
		} else {
			s += fmt.Sprintf(" It brings riders to %s Metro (%.0f m vs %.0f m walk).", ra.Station.Name, ra.LoopDist, ra.OtherDist)
		}
	}
	return s
}

// mainPatterns picks, per route and direction, the pattern with the most trips: the one
// drawn. Branches and short-turns are left to the GeoJSON export.
func mainPatterns(f *gtfs.Feed, routes []string) []*gtfs.Pattern {
	best := map[[2]any]*gtfs.Pattern{}
	for _, p := range f.Patterns() {
		if !slices.Contains(routes, p.RouteID) {
			continue
		}
		k := [2]any{p.RouteID, p.Dir}
		if b := best[k]; b == nil || len(p.Trips) > len(b.Trips) {
			best[k] = p
		}
	}
	var out []*gtfs.Pattern
	for _, p := range best {
		out = append(out, p)
	}
	slices.SortFunc(out, func(a, b *gtfs.Pattern) int { return strings.Compare(a.Key, b.Key) })
	return out
}

func (o *mapOpts) extent(f *gtfs.Feed, pats []*gtfs.Pattern, lp *config.Loop) (geo.BBox, error) {
	if o.bbox != "" {
		var a, b, c, d float64
		if _, err := fmt.Sscanf(o.bbox, "%g,%g,%g,%g", &a, &b, &c, &d); err != nil {
			return geo.BBox{}, fmt.Errorf("-bbox %q: want minLon,minLat,maxLon,maxLat", o.bbox)
		}
		bb := geo.EmptyBBox()
		bb.Extend(geo.ToUTM(a, b))
		bb.Extend(geo.ToUTM(c, d))
		return bb, nil
	}
	bb := geo.EmptyBBox()
	if lp != nil {
		for _, id := range []string{lp.EntryStop, lp.ExitStop} {
			if s := f.Stops[id]; s != nil {
				bb.Extend(s.XY)
			}
		}
		// The loop's own shape, from the pattern that runs it.
		for _, p := range pats {
			ai := slices.IndexFunc(p.Stops, func(s gtfs.PatternStop) bool { return s.StopID == lp.EntryStop })
			bi := slices.IndexFunc(p.Stops, func(s gtfs.PatternStop) bool { return s.StopID == lp.ExitStop })
			if ai >= 0 && bi > ai {
				for _, q := range p.Shape.Slice(p.Stops[ai].M, p.Stops[bi].M).Pts {
					bb.Extend(q)
				}
			}
		}
	} else {
		for _, p := range pats {
			for _, q := range p.Shape.Pts {
				bb.Extend(q)
			}
		}
	}
	if bb.Empty() {
		return bb, errors.New("nothing to draw: no shapes for the selected routes")
	}
	bb = bb.Pad(o.pad)
	// Keep the frame no flatter than 16:9 and no taller than square, so a north-south
	// route does not produce a ribbon.
	w, h := bb.Max.X-bb.Min.X, bb.Max.Y-bb.Min.Y
	if h < w*9/16 {
		grow := (w*9/16 - h) / 2
		bb.Min.Y, bb.Max.Y = bb.Min.Y-grow, bb.Max.Y+grow
	} else if h > w {
		grow := (h - w) / 2
		bb.Min.X, bb.Max.X = bb.Min.X-grow, bb.Max.X+grow
	}
	return bb, nil
}

// loadNetworkIn returns the OSM ways overlapping bb, or nil (with a log line) when the
// extracts are not downloaded yet, so a figure still renders without streets.
// The full network and block set are loaded once per process: `loopy loop all` would
// otherwise re-read a 140 MB cache for every loop.
var (
	netCache    *osm.Network
	blocksCache = map[string][]census.Block{} // by people source
	// peopleNote is the figure credit for each people source actually loaded.
	peopleNote = map[string]string{
		"raw": fmt.Sprintf("Residents: 2020 Census (P.L. 94-171) blocks. Jobs: LEHD LODES8 %d, all jobs by workplace.", census.LODESYear),
	}
)

func loadNetworkIn(ctx context.Context, data string, bb geo.BBox) *osm.Network {
	if netCache == nil {
		var err error
		if netCache, err = osm.Load(ctx, data, log.Printf); err != nil {
			log.Printf("no street layers: %v", err)
			return nil
		}
	}
	net := netCache
	out := &osm.Network{Built: net.Built}
	for _, w := range net.Ways {
		for _, p := range w.Pts {
			if bb.Contains(p) {
				out.Ways = append(out.Ways, w)
				break
			}
		}
	}
	return out
}

func loadBlocksIn(o *mapOpts, bb geo.BBox) []census.Block {
	all := allBlocks(o)
	var out []census.Block
	for _, b := range all {
		if bb.Contains(b.Pt) {
			out = append(out, b)
		}
	}
	return out
}

// allBlocks loads the analysis area's blocks once per people source. -people layer
// overlays the corrected layer on the raw blocks; if it is not built yet, the raw
// counts are used and o.people says so.
func allBlocks(o *mapOpts) []census.Block {
	if o.people != "raw" && o.people != "layer" {
		log.Printf("-people %q: want layer or raw; using raw", o.people)
		o.people = "raw"
	}
	if bs, ok := blocksCache[o.people]; ok {
		return bs
	}
	raw, ok := blocksCache["raw"]
	if !ok {
		var err error
		if raw, err = census.Load(o.cm.data, log.Printf); err != nil {
			log.Printf("no Census layer: %v", err)
			return nil
		}
		blocksCache["raw"] = raw
	}
	if o.people == "raw" {
		return raw
	}
	final, points, label, err := layerFiles(o.cm.data, o.layerCfg)
	if err == nil {
		if _, err = os.Stat(final); err != nil {
			err = fmt.Errorf("%s is not built (run: loopy layer)", final)
		}
	}
	if err != nil {
		log.Printf("warning: %v; using raw Census + LODES counts", err)
		o.people = "raw"
		return raw
	}
	bs := slices.Clone(raw) // the overlay must not change the raw cache
	n, err := census.ApplyLayer(bs, final, points)
	if err != nil {
		log.Printf("warning: corrected layer: %v; using raw Census + LODES counts", err)
		o.people = "raw"
		return raw
	}
	log.Printf("people: corrected layer %s (%d blocks)", final, n)
	peopleNote["layer"] = "People: " + label + "."
	blocksCache["layer"] = bs
	return bs
}

func drawWalksheds(m *render.Map, o *mapOpts, f *gtfs.Feed, pats []*gtfs.Pattern, net *osm.Network, rep *loop.Report) {
	const w = 0.55
	draw := func(r *walkshed.Result, c color.RGBA) {
		for _, l := range r.Reached() {
			m.Line(l.Pts, render.Stroke{Color: c, Width: w})
		}
	}
	if rep != nil && rep.LoopShed != nil {
		// The rest-of-route shed was searched to 2x the radius for the stranded count;
		// re-search at the radius for drawing.
		g := walkshed.Build(net)
		var snaps []walkshed.Snap
		for _, id := range rep.RestStops {
			if st := f.Stops[id]; st != nil && m.Extent.Pad(o.walk).Contains(st.XY) {
				if s, ok := g.Nearest(st.XY, 150); ok {
					snaps = append(snaps, s)
				}
			}
		}
		rest := g.Search(snaps, o.walk)
		draw(rest, restShedLine)
		loopSnaps := []walkshed.Snap{}
		for _, id := range rep.LoopStops {
			if st := f.Stops[id]; st != nil {
				if s, ok := g.Nearest(st.XY, 150); ok {
					loopSnaps = append(loopSnaps, s)
				}
			}
		}
		// Teal only where no other stop reaches: the same test the report uses to count
		// people served only by the loop.
		var only [][]geo.XY
		for _, l := range g.Search(loopSnaps, o.walk).ReachedOnly(rest) {
			only = append(only, l.Pts)
		}
		cased(m, only, w)
		// The exclusive walkshed's outline, traced from those streets themselves:
		// outlining the counted Census blocks instead dragged in whole parks and
		// right-of-way strips wherever a large block's internal point was reached.
		cased(m, geo.Hull(only, 10, 50, 40, 20000), 1.2)
		return
	}
	g := walkshed.Build(net)
	var snaps []walkshed.Snap
	seen := map[string]bool{}
	for _, p := range pats {
		for _, s := range p.Stops {
			if st := f.Stops[s.StopID]; st != nil && !seen[s.StopID] {
				seen[s.StopID] = true
				if sn, ok := g.Nearest(st.XY, 150); ok {
					snaps = append(snaps, sn)
				}
			}
		}
	}
	draw(g.Search(snaps, o.walk), restShedLine)
}

// drawRoutes draws each main pattern either as a speed gradient (when profiles has it)
// or in its GTFS route colour. Directions are offset to the right of travel so both
// show on a two-way street, and an out-and-back loop's two passes separate too.
func drawRoutes(m *render.Map, o *mapOpts, f *gtfs.Feed, pats []*gtfs.Pattern, profiles map[string]*speed.Profile, period int) {
	if !o.has("routes") && profiles == nil {
		return
	}
	const width, casing = 1.3, 0.35
	off := m.MetresToMM(1)
	shift := (width/2 + 0.15) / off // metres to the right of travel
	for _, p := range pats {
		prof := profiles[p.Key]
		var smoothed []float64
		if prof != nil {
			smoothed = prof.Smooth(period, 1, 7)
		}
		full := geo.NewLine(p.Shape.Offset(shift))
		m.Line(full.Pts, render.Stroke{Color: color.RGBA{0x20, 0x20, 0x20, 0xff}, Width: width + 2*casing})
		if prof == nil {
			c, ok := render.Hex(f.Routes[p.RouteID].Color)
			if !ok {
				c = color.RGBA{0x00, 0x91, 0xc8, 0xff}
			}
			m.Line(full.Pts, render.Stroke{Color: c, Width: width})
			continue
		}
		for i, v := range smoothed {
			seg := p.Shape.Slice(float64(i)*prof.BinLen, float64(i+1)*prof.BinLen)
			if len(seg.Pts) < 2 {
				continue
			}
			var c color.RGBA
			if math.IsNaN(v) {
				c = color.RGBA{0xc8, 0xc8, 0xc8, 0xff}
			} else {
				c = render.SpeedRamp.At(v * kmh / 40)
			}
			m.Line(seg.Offset(shift), render.Stroke{Color: c, Width: width, Butt: true})
		}
	}
	for _, p := range pats {
		m.Label(p.Shape.At(p.Shape.Length()*0.5), 1.2, 1.2, p.RouteID, 7, true)
	}
}

// labelStreets names the longest few major streets in view, once each.
func labelStreets(m *render.Map, net *osm.Network, extent geo.BBox) {
	type cand struct {
		name string
		at   geo.XY
		len  float64
	}
	best := map[string]cand{}
	for i := range net.Ways {
		w := &net.Ways[i]
		if w.Name == "" || !render.Major(w.Class) || len(w.Pts) < 2 {
			continue
		}
		l := geo.NewLine(w.Pts)
		mid := l.At(l.Length() / 2)
		if !extent.Pad(-200).Contains(mid) {
			continue
		}
		if c, ok := best[w.Name]; !ok || l.Length() > c.len {
			best[w.Name] = cand{w.Name, mid, l.Length()}
		}
	}
	var cs []cand
	for _, c := range best {
		cs = append(cs, c)
	}
	slices.SortFunc(cs, func(a, b cand) int { return int(b.len - a.len) })
	for _, c := range cs[:min(len(cs), 12)] {
		m.Label(c.at, 0.8, -0.8, c.name, 5.5, false)
	}
}
