// Package ridership holds average-weekday boardings and alightings by stop and route:
// pulled from an Oracle table into a dated CSV on whatever machine can reach it, and
// read back from that CSV everywhere else.
package ridership

import (
	"bufio"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Columns are what a query must return, by name in any order, and the CSV's header.
// STOP is a GTFS stop_id or stop_code; ONS and OFFS are for an average weekday.
var Columns = []string{"STOP", "ROUTE", "ONS", "OFFS"}

// DemoNotice labels everything made from demo numbers.
const DemoNotice = "DEMO DATA, not real ridership"

// Count is an average weekday's boardings and alightings.
type Count struct{ Ons, Offs float64 }

func (c Count) Total() float64 { return c.Ons + c.Offs }

func (c Count) Plus(d Count) Count { return Count{c.Ons + d.Ons, c.Offs + d.Offs} }

// Row is one line of a ridership CSV.
type Row struct {
	Stop, Route string
	Count
}

// Table is a ridership CSV: its rows and where they came from.
type Table struct {
	Path   string
	Source string
	Demo   bool
	Rows   []Row
}

// Dir is where pulls are kept under the data directory.
func Dir(data string) string { return filepath.Join(data, "ridership") }

// Latest is the newest dated pull, or "" if there is none. The demo file has no date in
// its name, so it is never picked.
func Latest(data string) string {
	files, _ := filepath.Glob(filepath.Join(Dir(data), "*.csv"))
	best := ""
	for _, f := range files {
		day := strings.TrimSuffix(filepath.Base(f), ".csv")
		if _, err := time.Parse(time.DateOnly, day); err == nil && f > best {
			best = f
		}
	}
	return best
}

// The CSV starts with "# key: value" lines.
const (
	metaSource = "# source: "
	metaDemo   = "# demo: "
)

// Write saves t to path, replacing it only once the new file is complete.
func (t *Table) Write(path string) error {
	if err := check(t.Rows); err != nil {
		return err
	}
	rows := slices.Clone(t.Rows)
	slices.SortFunc(rows, func(a, b Row) int {
		if c := strings.Compare(a.Route, b.Route); c != 0 {
			return c
		}
		return strings.Compare(a.Stop, b.Stop)
	})
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	b := bufio.NewWriter(f)
	fmt.Fprintf(b, "%s%s\n", metaSource, strings.Join(strings.Fields(t.Source), " "))
	if t.Demo {
		fmt.Fprintf(b, "%s%s\n", metaDemo, DemoNotice)
	}
	w := csv.NewWriter(b)
	w.Write(Columns)
	for _, r := range rows {
		w.Write([]string{r.Stop, r.Route, strconv.FormatFloat(r.Ons, 'f', 2, 64), strconv.FormatFloat(r.Offs, 'f', 2, 64)})
	}
	w.Flush()
	if err := errors.Join(w.Error(), b.Flush(), f.Close()); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// Read loads a ridership CSV. One made by hand needs only the header and rows.
func Read(path string) (*Table, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	s := strings.TrimPrefix(string(b), "\ufeff")
	t := &Table{Path: path, Source: filepath.Base(path)}
	for strings.HasPrefix(s, "#") {
		line, rest, _ := strings.Cut(s, "\n")
		line = strings.TrimRight(line, "\r")
		if v, ok := strings.CutPrefix(line, metaSource); ok && strings.TrimSpace(v) != "" {
			t.Source = strings.TrimSpace(v)
		}
		if strings.HasPrefix(line, metaDemo) {
			t.Demo = true
		}
		s = rest
	}
	r := csv.NewReader(strings.NewReader(s))
	head, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	at, err := columnIndex(head)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for {
		rec, err := r.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		row := Row{Stop: strings.TrimSpace(rec[at[0]]), Route: strings.TrimSpace(rec[at[1]])}
		var err1, err2 error
		row.Ons, err1 = strconv.ParseFloat(strings.TrimSpace(rec[at[2]]), 64)
		row.Offs, err2 = strconv.ParseFloat(strings.TrimSpace(rec[at[3]]), 64)
		if err := errors.Join(err1, err2); err != nil {
			return nil, fmt.Errorf("%s: stop %s route %s: %w", path, row.Stop, row.Route, err)
		}
		t.Rows = append(t.Rows, row)
	}
	if err := check(t.Rows); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return t, nil
}

// columnIndex finds each of Columns in a result's column names.
func columnIndex(have []string) (at [4]int, err error) {
	for i, want := range Columns {
		at[i] = slices.IndexFunc(have, func(h string) bool { return strings.EqualFold(strings.TrimSpace(h), want) })
		if at[i] < 0 {
			return at, fmt.Errorf("no %s column (have %s; want %s)", want, strings.Join(have, ", "), strings.Join(Columns, ", "))
		}
	}
	return at, nil
}

func check(rows []Row) error {
	if len(rows) == 0 {
		return errors.New("no ridership rows")
	}
	seen := make(map[[2]string]bool, len(rows))
	for _, r := range rows {
		k := [2]string{r.Stop, r.Route}
		switch {
		case r.Stop == "" || r.Route == "":
			return fmt.Errorf("a row has no stop or no route (stop %q, route %q)", r.Stop, r.Route)
		case seen[k]:
			return fmt.Errorf("stop %s, route %s appears more than once; the query must GROUP BY stop and route", r.Stop, r.Route)
		case !(r.Ons >= 0 && r.Offs >= 0) || math.IsInf(r.Total(), 0):
			return fmt.Errorf("stop %s, route %s: %v ons, %v offs", r.Stop, r.Route, r.Ons, r.Offs)
		}
		seen[k] = true
	}
	return nil
}

// Data is a Table matched to a GTFS feed's stops, for some routes.
type Data struct {
	*Table
	at map[[2]string]Count // stop_id, route_id

	Unmatched       int     // rows whose stop is not in the feed
	UnmatchedRiders float64 // and their ons + offs
}

// Match looks up each row's stop in the feed as a stop_id, then as a stop_code, and
// keeps the rows for routes. The two are different numbers in WMATA's feed, so which
// one the table uses need not be said.
func (t *Table) Match(f *gtfs.Feed, routes []string) (*Data, error) {
	code := make(map[string]string, len(f.Stops))
	for id, s := range f.Stops {
		if s.Code != "" {
			code[s.Code] = id
		}
	}
	d := &Data{Table: t, at: map[[2]string]Count{}}
	for _, r := range t.Rows {
		if !slices.Contains(routes, r.Route) {
			continue
		}
		id := r.Stop
		if f.Stops[id] == nil {
			if id = code[r.Stop]; id == "" {
				d.Unmatched++
				d.UnmatchedRiders += r.Total()
				continue
			}
		}
		k := [2]string{id, r.Route}
		if _, dup := d.at[k]; dup {
			return nil, fmt.Errorf("%s: stop %s, route %s is there under both its stop_id and its stop_code", t.Path, id, r.Route)
		}
		d.at[k] = r.Count
	}
	return d, nil
}

// At sums a stop's riders over routes. ok is false if none of them has a figure there,
// which is not the same as having no riders.
func (d *Data) At(stopID string, routes ...string) (c Count, ok bool) {
	for _, r := range routes {
		if v, has := d.at[[2]string{stopID, r}]; has {
			c, ok = c.Plus(v), true
		}
	}
	return c, ok
}

// Route is a route's total over the stops matched.
func (d *Data) Route(route string) (c Count) {
	for k, v := range d.at {
		if k[1] == route {
			c = c.Plus(v)
		}
	}
	return c
}
