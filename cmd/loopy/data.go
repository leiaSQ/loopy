package main

import (
	"fmt"
	"log"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/rt"
	"github.com/leiaSQ/loopy/internal/speed"
)

// selectDays resolves a -days value against the archive: "" or "all" = every archived
// day, "last:N" = the newest N, otherwise a comma list of dates or FROM..TO ranges.
func selectDays(data, sel string) ([]string, error) {
	have, err := rt.Days(filepath.Join(data, "rt"), "vp")
	if err != nil {
		return nil, fmt.Errorf("no RT archive under %s (run loopy poll): %w", data, err)
	}
	if sel == "" || sel == "all" {
		return have, nil
	}
	if n, ok := strings.CutPrefix(sel, "last:"); ok {
		var k int
		if _, err := fmt.Sscan(n, &k); err != nil || k < 1 {
			return nil, fmt.Errorf("-days %q: want last:N", sel)
		}
		return have[max(0, len(have)-k):], nil
	}
	var out []string
	for part := range strings.SplitSeq(sel, ",") {
		if from, to, ok := strings.Cut(part, ".."); ok {
			for _, d := range have {
				if d >= from && d <= to {
					out = append(out, d)
				}
			}
		} else if slices.Contains(have, part) {
			out = append(out, part)
		} else {
			return nil, fmt.Errorf("-days: %s is not in the archive", part)
		}
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// describeDays names the RT days a figure's speeds come from, briefly enough for a
// footer: "1 day, 2026-10-08", "4 days, 2026-10-13 to 10-16" when consecutive, else
// "5 days between 2026-10-08 and 10-16".
func describeDays(days []string) string {
	if len(days) == 0 {
		return "no days"
	}
	first, last := days[0], days[len(days)-1]
	if len(days) == 1 {
		return "1 day, " + first
	}
	short := last
	if first[:5] == last[:5] {
		short = last[5:] // same year: MM-DD
	}
	t0, err0 := time.Parse(time.DateOnly, first)
	t1, err1 := time.Parse(time.DateOnly, last)
	if err0 == nil && err1 == nil && int(t1.Sub(t0).Hours()/24)+1 == len(days) {
		return fmt.Sprintf("%d days, %s to %s", len(days), first, short)
	}
	return fmt.Sprintf("%d days between %s and %s", len(days), first, short)
}

// lastRuns remembers the most recent loadRuns result. A loop's report and its figure
// replay the same route and days, and a route's loops come one after another in
// `loopy loop all`, so one entry halves the replay work without holding every route's
// runs in memory.
var lastRuns struct {
	key  string
	runs []*speed.Run
	feed *gtfs.Feed
}

// loadRuns replays the archive for the given days and routes and matches every run
// against the static GTFS that was in force on its service day. It returns the runs and
// the newest feed used, for geometry and stop names.
func loadRuns(data string, routes, days []string) ([]*speed.Run, *gtfs.Feed, error) {
	key := data + "|" + strings.Join(routes, ",") + "|" + strings.Join(days, ",")
	if lastRuns.key == key {
		return lastRuns.runs, lastRuns.feed, nil
	}
	runs, feed, err := replayRuns(data, routes, days)
	if err == nil {
		lastRuns.key, lastRuns.runs, lastRuns.feed = key, runs, feed
	}
	return runs, feed, err
}

func replayRuns(data string, routes, days []string) ([]*speed.Run, *gtfs.Feed, error) {
	feeds := map[string]*gtfs.Feed{} // by zip path
	var newest *gtfs.Feed
	feedFor := func(day time.Time) *gtfs.Feed {
		v, _, err := gtfs.For(data, day.Format(time.DateOnly))
		if err != nil {
			return nil
		}
		if f, ok := feeds[v.Path]; ok {
			return f
		}
		f, err := gtfs.Load(v.Path, routes, true)
		if err != nil {
			log.Printf("%s: %v", v.Path, err)
		}
		feeds[v.Path] = f
		newest = f
		return f
	}
	want := map[string]bool{}
	for _, r := range routes {
		want[r] = true
	}
	var ps []rt.Position
	var errs int
	for p, err := range rt.Replay(filepath.Join(data, "rt"), "vp", days, func(p *rt.Position) bool { return want[p.RouteID] }) {
		if err != nil {
			errs++
			continue
		}
		ps = append(ps, p)
	}
	if errs > 0 {
		log.Printf("warning: %d damaged archive records skipped", errs)
	}
	runs := speed.Collect(ps, feedFor)
	if newest == nil {
		var err error
		if newest, err = loadFeed(data, "", routes, true); err != nil {
			return nil, nil, err
		}
	}
	var kept, rejected, layover int
	for _, r := range runs {
		kept += len(r.Pts)
		rejected += r.Rejected
		layover += r.Layover
	}
	// The rest of the positions are layovers trimmed at the ends, or trips whose trip_id
	// the day's GTFS does not know.
	log.Printf("%d positions over %d day(s): %d runs, %d pings on-shape, %d at layover off the shape, %d rejected mid-run",
		len(ps), len(days), len(runs), kept, layover, rejected)
	return runs, newest, nil
}
