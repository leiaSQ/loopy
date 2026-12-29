package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"image/color"
	"log"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/access"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/osm"
	"github.com/leiaSQ/loopy/internal/render"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

type shedOpts struct {
	accessOpts
	loopName string
	divert   string
	spare    string
	window   string
}

func shedCmd() *command {
	fs := flag.NewFlagSet("shed", flag.ContinueOnError)
	o := &shedOpts{}
	defineStudyFlags(fs, &o.accessOpts)
	fs.StringVar(&o.loopName, "loop", "", "compare today with this loop cut and its bus hours run as more trips: a panel each")
	fs.StringVar(&o.divert, "divert", "", "with -loop: a third panel, with this diversion from the config as well")
	fs.StringVar(&o.spare, "spare", "loop", "with -divert: which route the bus hours left over run more trips on: loop (the loop's) | diverted")
	fs.StringVar(&o.window, "window", "16:00-18:00", "departure times, HH:MM-HH:MM; one leaves every 7 minutes")
	fs.Float64Var(&o.width, "width", 250, "figure width, mm (250 fits landscape letter/A4 with margins)")
	fs.StringVar(&o.title, "title", "", "figure title (default: generated)")
	fs.StringVar(&o.out, "out", "shed.pdf", "output file; .pdf, .svg or .png. With several pins each one's name is added")
	return &command{name: "shed", fs: fs, run: func(ctx context.Context, args []string) error {
		if len(args) == 0 {
			return errors.New(`usage: loopy shed [flags] PIN...; a pin is LON,LAT or a school, university, hospital or grocery store by name`)
		}
		if o.divert != "" && o.loopName == "" {
			return errors.New("-divert needs -loop")
		}
		if o.spare != "loop" && o.spare != "diverted" {
			return fmt.Errorf("-spare %q: want loop or diverted", o.spare)
		}
		return runShed(ctx, o, args)
	}}
}

type pin struct {
	name string
	at   geo.XY
}

// findPin reads LON,LAT or looks a place up by name: the whole name, or a part of it
// that only one place has.
func findPin(s string, places []access.Dest) (pin, error) {
	if a, b, ok := strings.Cut(s, ","); ok {
		lon, err1 := strconv.ParseFloat(strings.TrimSpace(a), 64)
		lat, err2 := strconv.ParseFloat(strings.TrimSpace(b), 64)
		if err1 == nil && err2 == nil {
			if x := osm.Area; lon < x[0] || lon > x[2] || lat < x[1] || lat > x[3] {
				return pin{}, fmt.Errorf("pin %s: outside the area; it is LON,LAT, e.g. -76.9114,38.9464", s)
			}
			return pin{fmt.Sprintf("%.4f, %.4f", lon, lat), geo.ToUTM(lon, lat)}, nil
		}
	}
	var part []pin
	for _, p := range places {
		if strings.EqualFold(p.Name, s) {
			return pin{placeName(p.Name), p.Pt}, nil
		}
		if p.Name != "" && strings.Contains(strings.ToLower(p.Name), strings.ToLower(s)) {
			part = append(part, pin{placeName(p.Name), p.Pt})
		}
	}
	switch len(part) {
	case 0:
		return pin{}, fmt.Errorf("no school, university, hospital or grocery store is called %q; give LON,LAT", s)
	case 1:
		return part[0], nil
	}
	var names []string
	for _, p := range part[:min(len(part), 8)] {
		names = append(names, p.name)
	}
	return pin{}, fmt.Errorf("%d places match %q: %s; give more of the name", len(part), s, strings.Join(names, ", "))
}

// placeName takes the capitals out of names the source shouts.
func placeName(s string) string {
	if s != strings.ToUpper(s) {
		return s
	}
	w := strings.Fields(strings.ToLower(s))
	for i := range w {
		w[i] = strings.ToUpper(w[i][:1]) + w[i][1:]
	}
	return strings.Join(w, " ")
}

func parseWindow(s string, date time.Time) (access.Window, error) {
	var a, b, c, d int32
	if _, err := fmt.Sscanf(s, "%d:%d-%d:%d", &a, &b, &c, &d); err != nil || a*60+b >= c*60+d || min(a, b, c, d) < 0 || max(b, d) > 59 || c > 27 {
		return access.Window{}, fmt.Errorf("-window %q: want HH:MM-HH:MM", s)
	}
	return access.Window{Name: s, Date: date, From: a*3600 + b*60, To: c*3600 + d*60}, nil
}

// routeLine is a route as an inset draws it.
type routeLine struct {
	route string
	pts   []geo.XY
}

type shedPanel struct {
	title  string
	scen   access.Scenario
	routes []routeLine
}

func runShed(ctx context.Context, o *shedOpts, args []string) error {
	s, err := newStudy(ctx, &o.accessOpts, o.loopName)
	if err != nil {
		return err
	}
	win, err := parseWindow(o.window, s.date)
	if err != nil {
		return err
	}
	places, err := accessPlaces(ctx, &o.accessOpts)
	if err != nil {
		return err
	}
	var pins []pin
	for _, a := range args {
		p, err := findPin(a, places)
		if err != nil {
			return err
		}
		pins = append(pins, p)
	}

	panels := []shedPanel{{title: "Today", scen: access.Scenario{Name: "today"}}}
	focus := geo.EmptyBBox() // what the insets show
	if s.loop != nil {
		if panels, focus, err = s.panels(ctx, o); err != nil {
			return err
		}
	}
	var scen []access.Scenario
	for _, p := range panels {
		scen = append(scen, p.scen)
	}

	streets, err := osm.Load(ctx, o.cm.data, log.Printf)
	if err != nil {
		return err
	}
	blocks := allBlocks(&o.mapOpts)
	if blocks == nil {
		return errors.New("shed needs the Census layers (loopy fetch census)")
	}
	homes, dests := access.People(blocks, 150)
	jobs := len(dests)
	for _, h := range homes {
		dests = append(dests, access.Dest{Pt: h.Pt, N: h.Pop})
	}
	walk := walkshed.Build(streets)
	stations, err := gtfs.LoadStations(gtfs.RailPath(o.cm.data))
	if err != nil {
		return err
	}
	colors, err := loadFeed(o.cm.data, o.dates, nil, false)
	if err != nil {
		return err
	}
	for _, p := range pins {
		sheds, err := access.Sheds(ctx, s.net, walk, p.at, dests, win, scen, s.p)
		if err != nil {
			return fmt.Errorf("%s: %w", p.name, err)
		}
		f := &shedFigure{o: o, pin: p, panels: panels, win: win, focus: focus, streets: streets, stations: stations, feed: colors}
		for i := range sheds {
			var a shedArea
			for _, b := range shedBands {
				lines := sheds[i].Streets(walk, b.minutes*60, s.p)
				a.bands = append(a.bands, geo.Cover(lines, 25, 60, 50, 20000, 250000))
			}
			for k, t := range sheds[i].Dests {
				if t != access.Never {
					if k < jobs {
						a.jobs += dests[k].N
					} else {
						a.residents += dests[k].N
					}
				}
			}
			a.km2 = geo.Area(a.bands[len(a.bands)-1]) / 1e6
			f.areas = append(f.areas, a)
			fmt.Printf("%s, %s: %.0f residents, %.0f jobs, %.1f km² within 60 minutes\n", p.name, panels[i].title, a.residents, a.jobs, a.km2)
		}
		out := o.out
		if len(pins) > 1 {
			ext := filepath.Ext(out)
			out = strings.TrimSuffix(out, ext) + "-" + strings.Trim(notWord.ReplaceAllString(strings.ToLower(p.name), "-"), "-") + ext
		}
		if err := f.draw(out); err != nil {
			return err
		}
		log.Printf("wrote %s", out)
	}
	return nil
}

var notWord = regexp.MustCompile(`[^a-z0-9]+`)

// panels are today, the loop cut and reinvested, and with -divert that and the diversion.
func (s *study) panels(ctx context.Context, o *shedOpts) ([]shedPanel, geo.BBox, error) {
	focus := geo.EmptyBBox()
	route := s.loop.route
	var d *diverted
	routes := []string{route}
	if o.divert != "" {
		var err error
		if d, err = s.divert(ctx, o.divert); err != nil {
			return nil, focus, err
		}
		routes = append(routes, d.Route)
	}
	var with, without, other, moved []routeLine
	for _, r := range s.loop.reps {
		shape := r.Pattern.Shape
		with = append(with, routeLine{route, shape.Pts})
		without = append(without, routeLine{route, splice(shape, r.A, r.B, r.Bypass)})
		for _, p := range r.Path.Pts {
			focus.Extend(p)
		}
	}
	if d != nil {
		feed, err := loadFeed(o.cm.data, s.key, routes, true)
		if err != nil {
			return nil, focus, err
		}
		for i, path := range d.Paths {
			for _, line := range d.lines {
				for _, p := range line.Pts {
					focus.Extend(p)
				}
			}
			for _, p := range mainPatterns(feed, []string{d.Route}) {
				if p.Dir != path.Direction {
					continue
				}
				at := func(id string) int {
					return slices.IndexFunc(p.Stops, func(x gtfs.PatternStop) bool { return x.StopID == id })
				}
				a, b := at(path.Leave), at(path.Rejoin)
				if a < 0 || b < a {
					return nil, focus, fmt.Errorf("diversion %s: route %s's main pattern does not run from its leave stop to its rejoin stop", d.Name, d.Route)
				}
				other = append(other, routeLine{d.Route, p.Shape.Pts})
				moved = append(moved, routeLine{d.Route, splice(p.Shape, p.Stops[a].M, p.Stops[b].M, d.lines[i])})
			}
		}
	}
	out := []shedPanel{
		{"Today, with the " + route + " loop", access.Scenario{Name: "today"}, slices.Concat(other, with)},
		{"Loop cut, its bus hours reinvested in the " + route, s.reinvested(), slices.Concat(other, without)},
	}
	if d != nil {
		day, to := d.toLoop, route
		if o.spare == "diverted" {
			day, to = d.toSelf, d.Route
		}
		log.Printf("%s: %d trips diverted, %+.1f bus hours; the %.1f left run on route %s", d.Name, d.stats.Trips, d.stats.AddedHrs, s.saved-d.stats.AddedHrs, to)
		out = append(out, shedPanel{"Loop cut, " + d.Route + " diverted, rest reinvested in the " + to, s.scenario(d.Name, day, route, d.Route), slices.Concat(without, moved)})
	}
	return out, focus, nil
}

// splice is a line with the stretch between two measures replaced.
func splice(l *geo.Line, a, b float64, with *geo.Line) []geo.XY {
	return slices.Concat(l.Slice(0, a).Pts, with.Pts, l.Slice(b, l.Length()).Pts)
}

// shedBands go from light to dark towards the pin (ColorBrewer Blues).
var shedBands = []struct {
	minutes float64
	fill    color.RGBA
}{
	{15, color.RGBA{0x08, 0x45, 0x94, 0xff}}, {30, color.RGBA{0x42, 0x92, 0xc6, 0xff}},
	{45, color.RGBA{0x9e, 0xca, 0xe1, 0xff}}, {60, color.RGBA{0xd6, 0xe6, 0xf4, 0xff}},
}

var lostFill = color.RGBA{0xf4, 0x8c, 0x42, 0xff}

type shedArea struct {
	bands                [][][]geo.XY // rings, by band
	residents, jobs, km2 float64
}

type shedFigure struct {
	o        *shedOpts
	pin      pin
	panels   []shedPanel
	areas    []shedArea
	win      access.Window
	focus    geo.BBox
	streets  *osm.Network
	stations []gtfs.Station
	feed     *gtfs.Feed
}

func (f *shedFigure) draw(out string) error {
	last := len(shedBands) - 1
	bb := geo.EmptyBBox()
	for _, a := range f.areas {
		for _, r := range a.bands[last] {
			for _, p := range r {
				bb.Extend(p)
			}
		}
	}
	if bb.Empty() {
		return fmt.Errorf("%s: nothing is in reach", f.pin.name)
	}
	w, h := bb.Max.X-bb.Min.X, bb.Max.Y-bb.Min.Y
	bb = bb.Pad(0.03 * max(w, h))
	if grow := (0.85*w - h) / 2; grow > 0 { // room for the insets
		bb.Min.Y, bb.Max.Y = bb.Min.Y-grow, bb.Max.Y+grow
	}
	focus := f.focus
	inset := !focus.Empty()
	if inset {
		focus.Extend(f.pin.at)
		focus = focus.Pad(250)
	}
	top := false
	if inset {
		bb, top = f.clear(bb, focus)
	}
	ms := render.Panels(bb, f.o.width, len(f.panels))
	base := f.areas[0].bands[last]
	var heads []render.Heading
	for i, m := range ms {
		a := f.areas[i]
		if i > 0 {
			m.Polygon(base, lostFill, nil)
		}
		for k := last; k >= 0; k-- {
			m.Polygon(a.bands[k], shedBands[k].fill, nil)
		}
		f.roads(m, []string{"motorway", "trunk", "primary"}, color.RGBA{0xa6, 0xa6, 0xa6, 0xff}, 0.22)
		if i > 0 {
			for _, r := range base {
				m.Line(r, render.Stroke{Color: color.RGBA{0x33, 0x33, 0x33, 0xff}, Width: 0.18, Dashes: []float64{0.9, 0.5}, Butt: true})
			}
		}
		for _, st := range f.stations {
			m.Dot(st.Pts[0], 0.55, render.RailColor, color.White, 0.15)
		}
		if inset {
			m.Box(focus)
		}
		m.Pin(f.pin.at, 6)
		if inset {
			f.inset(m.Inset(focus, m.W*insetShare, false, top), f.panels[i])
		}
		head := render.Heading{Title: f.panels[i].title, Lines: []string{
			"Residents in reach: " + thousands(a.residents) + f.change(i, func(a shedArea) float64 { return a.residents }),
			"Jobs in reach: " + thousands(a.jobs) + f.change(i, func(a shedArea) float64 { return a.jobs }),
		}}
		heads = append(heads, head)
	}
	title := f.o.title
	if title == "" {
		title = "Everywhere within 60 minutes from " + f.pin.name + " by transit and on foot"
	}
	sub := fmt.Sprintf("Leaving between %s on %s: shaded where at least half of departures, one every 7 minutes, arrive in the time shown, waiting included. ", strings.Replace(f.o.window, "-", " and ", 1), f.win.Date.Format("Monday, January 2, 2006"))
	if len(ms) > 1 {
		sub += "Every panel runs the same number of bus hours."
	}
	render.FinishPanels(ms, title, sub, heads)

	m := ms[0]
	var bands []render.Swatch
	lo := 0.0
	for _, b := range shedBands {
		bands = append(bands, render.Swatch{Label: fmt.Sprintf("%.0f-%.0f minutes", lo, b.minutes), Fill: b.fill})
		lo = b.minutes
	}
	m.SwatchLegend("Travel time", bands)
	key := []render.Swatch{{Label: "The pin: " + f.pin.name, Fill: render.PinColor}, {Label: "Metrorail station", Fill: render.RailColor}}
	if len(ms) > 1 {
		key = append(key, render.Swatch{Label: "In reach today, not here", Fill: lostFill},
			render.Swatch{Label: "Edge of today's reach", Stroke: &render.Stroke{Color: color.RGBA{0x33, 0x33, 0x33, 0xff}, Width: 0.3, Dashes: []float64{0.9, 0.5}}})
	}
	m.SwatchLegend("Key", key)
	if inset {
		var rs []render.Swatch
		seen := map[string]bool{}
		for _, p := range f.panels {
			for _, r := range p.routes {
				if !seen[r.route] {
					seen[r.route] = true
					rs = append(rs, render.Swatch{Label: "Route " + r.route, Stroke: &render.Stroke{Color: f.color(r.route), Width: 0.9}})
				}
			}
		}
		slices.SortFunc(rs, func(a, b render.Swatch) int { return strings.Compare(a.Label, b.Label) })
		m.SwatchLegend("In the insets", rs)
	}
	notes := []string{"Streets © OpenStreetMap contributors (ODbL). Schedule: WMATA GTFS " + f.feed.Version + ", Metrorail and local operators' GTFS."}
	notes = append(notes, peopleNote[f.o.people]+" loopy, "+time.Now().Format("2006-01-02")+".")
	m.Note(notes...)
	return m.Write(out)
}

// change is a panel's figure against today's, in brackets.
func (f *shedFigure) change(i int, of func(shedArea) float64) string {
	was, is := of(f.areas[0]), of(f.areas[i])
	if i == 0 || was == 0 {
		return ""
	}
	return fmt.Sprintf(" (%+.0f%%)", 100*(is/was-1))
}

func (f *shedFigure) color(route string) color.RGBA {
	if r := f.feed.Routes[route]; r != nil {
		if c, ok := render.Hex(r.Color); ok {
			return c
		}
	}
	return color.RGBA{0x00, 0x91, 0xc8, 0xff}
}

func (f *shedFigure) roads(m *render.Map, classes []string, c color.RGBA, w float64) {
	for i := range f.streets.Ways {
		if x := &f.streets.Ways[i]; slices.Contains(classes, x.Class) {
			m.Line(x.Pts, render.Stroke{Color: c, Width: w})
		}
	}
}

// inset draws the streets by the loop with the routes as the panel runs them.
func (f *shedFigure) inset(m *render.Map, p shedPanel) {
	f.roads(m, []string{"residential", "unclassified", "tertiary", "secondary"}, color.RGBA{0xdc, 0xdc, 0xdc, 0xff}, 0.2)
	f.roads(m, []string{"motorway", "trunk", "primary"}, color.RGBA{0xb4, 0xb4, 0xb4, 0xff}, 0.4)
	const width = 0.75
	shift := (width/2 + 0.05) / m.MetresToMM(1)
	for _, r := range p.routes {
		m.Line(geo.NewLine(r.pts).Offset(shift), render.Stroke{Color: f.color(r.route), Width: width})
	}
	m.Pin(f.pin.at, 5)
	m.Close()
}

// insetShare is an inset's width as a share of its panel's.
const insetShare = 0.42

// clear grows the frame up or down, whichever takes less, until an inset in that left
// corner hides next to none of any shed. The scale bar and north arrow are on the right.
func (f *shedFigure) clear(bb, focus geo.BBox) (geo.BBox, bool) {
	w := (insetShare + 0.03) * (bb.Max.X - bb.Min.X)
	h := w * (focus.Max.Y - focus.Min.Y) / (focus.Max.X - focus.Min.X)
	step := 0.02 * (bb.Max.Y - bb.Min.Y)
	for k := 0; ; k++ {
		for _, top := range []bool{false, true} {
			grown := bb
			box := geo.BBox{Min: bb.Min, Max: geo.XY{X: bb.Min.X + w, Y: bb.Min.Y + h}}
			if by := float64(k) * step; top {
				grown.Max.Y += by
				box.Min.Y, box.Max.Y = grown.Max.Y-h, grown.Max.Y
			} else {
				grown.Min.Y -= by
				box.Min.Y, box.Max.Y = grown.Min.Y, grown.Min.Y+h
			}
			hidden := 0.0
			for _, a := range f.areas {
				hidden = max(hidden, geo.Area(render.Clip(a.bands[len(a.bands)-1], box)))
			}
			if hidden < 5e4 || k == 25 { // m²
				return grown, top
			}
		}
	}
}
