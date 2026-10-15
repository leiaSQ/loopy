package gtfs

import (
	"archive/zip"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
)

type Route struct {
	ID, Short, Long string
	Color           string // hex without '#', may be empty
}

type Trip struct {
	ID, RouteID, ServiceID, ShapeID, Headsign string
	Dir                                       int
	BlockID                                   string
}

type Stop struct {
	ID, Code, Name string
	Parent         string // parent_station: a rail platform's station, "" for bus stops
	Lon, Lat       float64
	XY             geo.XY
}

type StopTime struct {
	StopID   string
	Seq      int
	Arr, Dep int // seconds after service-day midnight; may exceed 86400
}

// Feed is a static GTFS feed, optionally restricted to a set of routes. Shapes are
// projected to UTM on load: nothing downstream works in lon/lat.
type Feed struct {
	Routes    map[string]*Route
	Trips     map[string]*Trip
	Stops     map[string]*Stop
	Shapes    map[string]*geo.Line
	StopTimes map[string][]StopTime // by trip_id, in stop_sequence order

	patterns  []*Pattern
	patternOf map[string]*Pattern

	calendar map[string]calendarRow
	exceptns map[string]map[string]int // service_id -> YYYYMMDD -> 1 add | 2 remove
	Version  string
}

type calendarRow struct {
	days       [7]bool // indexed by time.Weekday
	start, end string  // YYYYMMDD inclusive
}

// Load reads a GTFS zip. routes restricts trips, shapes and stop_times to those routes
// (nil = everything); stops are always loaded in full because walksheds and maps need
// stops of other routes too. Skipping stop_times (withTimes=false) saves most of the
// time and memory when only geometry is wanted.
func Load(path string, routes []string, withTimes bool) (*Feed, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	defer zr.Close()

	f := &Feed{
		Routes: map[string]*Route{}, Trips: map[string]*Trip{}, Stops: map[string]*Stop{},
		Shapes: map[string]*geo.Line{}, StopTimes: map[string][]StopTime{},
		calendar: map[string]calendarRow{}, exceptns: map[string]map[string]int{},
	}
	want := func(route string) bool { return routes == nil || slices.Contains(routes, route) }

	err = eachRow(&zr.Reader, "routes.txt", true, func(r row) error {
		if id := r.get("route_id"); want(id) {
			f.Routes[id] = &Route{ID: id, Short: r.get("route_short_name"), Long: r.get("route_long_name"), Color: r.get("route_color")}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if routes != nil {
		for _, id := range routes {
			if f.Routes[id] == nil {
				return nil, fmt.Errorf("%s: no route_id %q", path, id)
			}
		}
	}

	shapes := map[string]bool{}
	err = eachRow(&zr.Reader, "trips.txt", true, func(r row) error {
		rid := r.get("route_id")
		if !want(rid) {
			return nil
		}
		dir, _ := strconv.Atoi(r.get("direction_id"))
		t := &Trip{ID: r.get("trip_id"), RouteID: rid, ServiceID: r.get("service_id"),
			ShapeID: r.get("shape_id"), Headsign: r.get("trip_headsign"), Dir: dir, BlockID: r.get("block_id")}
		f.Trips[t.ID] = t
		shapes[t.ShapeID] = true
		return nil
	})
	if err != nil {
		return nil, err
	}

	err = eachRow(&zr.Reader, "stops.txt", true, func(r row) error {
		lat, err1 := strconv.ParseFloat(r.get("stop_lat"), 64)
		lon, err2 := strconv.ParseFloat(r.get("stop_lon"), 64)
		if err1 != nil || err2 != nil {
			return nil // parent stations etc. without coordinates
		}
		s := &Stop{ID: r.get("stop_id"), Code: r.get("stop_code"), Name: r.get("stop_name"), Parent: r.get("parent_station"), Lon: lon, Lat: lat, XY: geo.ToUTM(lon, lat)}
		f.Stops[s.ID] = s
		return nil
	})
	if err != nil {
		return nil, err
	}

	if err := f.loadShapes(&zr.Reader, shapes); err != nil {
		return nil, err
	}
	if err := f.loadCalendar(&zr.Reader); err != nil {
		return nil, err
	}
	_ = eachRow(&zr.Reader, "feed_info.txt", false, func(r row) error {
		f.Version = r.get("feed_version")
		return nil
	})

	if withTimes {
		err = eachRow(&zr.Reader, "stop_times.txt", true, func(r row) error {
			tid := r.get("trip_id")
			if _, ok := f.Trips[tid]; !ok {
				return nil
			}
			seq, _ := strconv.Atoi(r.get("stop_sequence"))
			arr, err1 := ParseTime(r.get("arrival_time"))
			dep, err2 := ParseTime(r.get("departure_time"))
			if err1 != nil || err2 != nil {
				arr, dep = -1, -1 // untimed stop; GTFS allows it between timepoints
			}
			f.StopTimes[tid] = append(f.StopTimes[tid], StopTime{StopID: strings.Clone(r.get("stop_id")), Seq: seq, Arr: arr, Dep: dep})
			return nil
		})
		if err != nil {
			return nil, err
		}
		for _, st := range f.StopTimes {
			slices.SortFunc(st, func(a, b StopTime) int { return a.Seq - b.Seq })
		}
	}
	return f, nil
}

func (f *Feed) loadShapes(zr *zip.Reader, wanted map[string]bool) error {
	type pt struct {
		seq int
		xy  geo.XY
	}
	raw := map[string][]pt{}
	err := eachRow(zr, "shapes.txt", true, func(r row) error {
		id := r.get("shape_id")
		if !wanted[id] {
			return nil
		}
		lat, _ := strconv.ParseFloat(r.get("shape_pt_lat"), 64)
		lon, _ := strconv.ParseFloat(r.get("shape_pt_lon"), 64)
		seq, _ := strconv.Atoi(r.get("shape_pt_sequence"))
		raw[id] = append(raw[id], pt{seq, geo.ToUTM(lon, lat)})
		return nil
	})
	for id, pts := range raw {
		slices.SortFunc(pts, func(a, b pt) int { return a.seq - b.seq })
		xy := make([]geo.XY, 0, len(pts))
		for i, p := range pts {
			if i > 0 && p.xy == xy[len(xy)-1] {
				continue // repeated vertices make zero-length segments
			}
			xy = append(xy, p.xy)
		}
		f.Shapes[id] = geo.NewLine(xy)
	}
	return err
}

func (f *Feed) loadCalendar(zr *zip.Reader) error {
	err := eachRow(zr, "calendar.txt", false, func(r row) error {
		var c calendarRow
		for d, name := range []string{"sunday", "monday", "tuesday", "wednesday", "thursday", "friday", "saturday"} {
			c.days[d] = r.get(name) == "1"
		}
		c.start, c.end = r.get("start_date"), r.get("end_date")
		f.calendar[r.get("service_id")] = c
		return nil
	})
	if err != nil {
		return err
	}
	return eachRow(zr, "calendar_dates.txt", false, func(r row) error {
		sid := r.get("service_id")
		if f.exceptns[sid] == nil {
			f.exceptns[sid] = map[string]int{}
		}
		f.exceptns[sid][r.get("date")], _ = strconv.Atoi(r.get("exception_type"))
		return nil
	})
}

// Active reports whether service_id runs on date.
func (f *Feed) Active(serviceID string, date time.Time) bool {
	d := date.Format("20060102")
	switch f.exceptns[serviceID][d] {
	case 1:
		return true
	case 2:
		return false
	}
	c, ok := f.calendar[serviceID]
	return ok && c.days[date.Weekday()] && d >= c.start && d <= c.end
}

// TypicalDay returns the first date on or after from whose weekday is wd and on which
// the most services run: a holiday or a one-off exception date is passed over in favour
// of an ordinary week, so a "typical Tuesday" is typical.
func (f *Feed) TypicalDay(from time.Time, wd time.Weekday) time.Time {
	for from.Weekday() != wd {
		from = from.AddDate(0, 0, 1)
	}
	best, bestN := from, -1
	for w := range 6 {
		d := from.AddDate(0, 0, 7*w)
		n := 0
		for _, t := range f.Trips {
			if f.Active(t.ServiceID, d) {
				n++
			}
		}
		if n > bestN {
			best, bestN = d, n
		}
	}
	return best
}

// Start returns the feed's first service date, from calendar.txt, or from calendar_dates
// for an exception-only feed.
func (f *Feed) Start() time.Time {
	first := ""
	for _, c := range f.calendar {
		if first == "" || c.start < first {
			first = c.start
		}
	}
	if first == "" {
		for _, ex := range f.exceptns {
			for d := range ex {
				if first == "" || d < first {
					first = d
				}
			}
		}
	}
	t, _ := time.ParseInLocation("20060102", first, time.Local)
	return t
}

// ParseTime parses a GTFS "H:MM:SS" time, which may run past 24:00.
func ParseTime(s string) (int, error) {
	parts := strings.Split(strings.TrimSpace(s), ":")
	if len(parts) != 3 {
		return 0, fmt.Errorf("bad GTFS time %q", s)
	}
	var v [3]int
	for i, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return 0, fmt.Errorf("bad GTFS time %q", s)
		}
		v[i] = n
	}
	return v[0]*3600 + v[1]*60 + v[2], nil
}

// ---------------------------------------------------------------------------- CSV

type row struct {
	idx map[string]int
	rec []string
}

func (r row) get(col string) string {
	if i, ok := r.idx[col]; ok && i < len(r.rec) {
		return r.rec[i]
	}
	return ""
}

// eachRow streams one file of the zip. The record slice is reused between calls, so fn
// must copy anything it keeps (string conversion via get already does).
func eachRow(zr *zip.Reader, name string, required bool, fn func(row) error) error {
	zf, err := zr.Open(name)
	if err != nil {
		if !required {
			return nil
		}
		return fmt.Errorf("GTFS %s: %w", name, err)
	}
	defer zf.Close()
	cr := csv.NewReader(zf)
	cr.ReuseRecord = true
	cr.FieldsPerRecord = -1
	hdr, err := cr.Read()
	if err != nil {
		return fmt.Errorf("GTFS %s: %w", name, err)
	}
	idx := map[string]int{}
	for i, h := range hdr {
		idx[strings.TrimPrefix(strings.TrimSpace(h), "\ufeff")] = i
	}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("GTFS %s: %w", name, err)
		}
		if err := fn(row{idx, rec}); err != nil {
			return err
		}
	}
}
