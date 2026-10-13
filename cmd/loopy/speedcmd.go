package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math"
	"os"
	"slices"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/speed"
)

const kmh = 3.6 // m/s -> km/h

func speedCmd() *command {
	fs := flag.NewFlagSet("speed", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	group := fs.String("group", "", "route group(s) from the config, or route_ids, comma-separated (required)")
	days := fs.String("days", "all", "archived days to use: all | last:N | YYYY-MM-DD[,..] | FROM..TO")
	period := fs.String("period", "all", "time-of-day period to report (see the config's periods)")
	binLen := fs.Float64("bin", 30, "bin length along the shape, m")
	geojson := fs.String("geojson", "", "also write per-bin speeds for every period to this GeoJSON file (for QGIS)")
	return &command{name: "speed", fs: fs, run: func(ctx context.Context, args []string) error {
		cfg, err := cm.load()
		if err != nil {
			return err
		}
		routes := cfg.Routes(*group)
		if len(routes) == 0 {
			return errors.New("-group is required")
		}
		pi := slices.Index(cfg.PeriodNames(), *period)
		if pi < 0 {
			_, err := cfg.Period(*period)
			return err
		}
		ds, err := selectDays(cm.data, *days)
		if err != nil {
			return err
		}
		runs, feed, err := loadRuns(cm.data, routes, ds)
		if err != nil {
			return err
		}
		profs := speed.Bin(runs, *binLen, cfg.Periods)
		slices.SortFunc(profs, func(a, b *speed.Profile) int {
			if a.Pattern.RouteID != b.Pattern.RouteID {
				return compare(a.Pattern.RouteID, b.Pattern.RouteID)
			}
			if a.Pattern.Dir != b.Pattern.Dir {
				return a.Pattern.Dir - b.Pattern.Dir
			}
			return len(b.Pattern.Trips) - len(a.Pattern.Trips)
		})

		fmt.Printf("period %s; speeds in km/h, medians across runs\n", *period)
		fmt.Printf("%-6s %3s %-10s %5s %8s %9s %9s %9s\n", "route", "dir", "shape", "runs", "km", "observed", "schedule", "covered")
		for _, p := range profs {
			obs, cov := observedSpeed(runs, p.Pattern)
			fmt.Printf("%-6s %3d %-10s %5d %8.1f %9s %9s %8.0f%%\n", p.Pattern.RouteID, p.Pattern.Dir, p.Pattern.ShapeID,
				p.Runs, p.Pattern.Shape.Length()/1000, fmtKMH(obs), fmtKMH(scheduledSpeed(feed, p.Pattern)), 100*cov)
		}
		if *geojson != "" {
			return writeSpeedGeoJSON(*geojson, profs)
		}
		return nil
	}}
}

func compare(a, b string) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func fmtKMH(v float64) string {
	if math.IsNaN(v) || v <= 0 {
		return "-"
	}
	return fmt.Sprintf("%.1f", v*kmh)
}

// observedSpeed is the median over runs of each run's own average speed across its
// matched span, and the median fraction of the shape a run covered. Comparing it with
// the scheduled speed is the sanity check that matching works: they should be close, and
// observed is usually a little slower at peak.
func observedSpeed(runs []*speed.Run, p *gtfs.Pattern) (v, covered float64) {
	var vs, cs []float64
	for _, r := range runs {
		if r.Pattern.Key != p.Key || len(r.Pts) < 2 {
			continue
		}
		a, b := r.Pts[0], r.Pts[len(r.Pts)-1]
		if b.T > a.T && b.M-a.M > 500 {
			vs = append(vs, (b.M-a.M)/float64(b.T-a.T))
			cs = append(cs, (b.M-a.M)/p.Shape.Length())
		}
	}
	if len(vs) == 0 {
		return math.NaN(), 0
	}
	slices.Sort(vs)
	slices.Sort(cs)
	return vs[len(vs)/2], cs[len(cs)/2]
}

// scheduledSpeed is the median over the pattern's trips of first-to-last-stop distance
// over scheduled time.
func scheduledSpeed(f *gtfs.Feed, p *gtfs.Pattern) float64 {
	if len(p.Stops) < 2 {
		return math.NaN()
	}
	dist := p.Stops[len(p.Stops)-1].M - p.Stops[0].M
	var vs []float64
	for _, id := range p.Trips {
		st := f.StopTimes[id]
		if len(st) < 2 || st[0].Dep < 0 || st[len(st)-1].Arr <= st[0].Dep {
			continue
		}
		vs = append(vs, dist/float64(st[len(st)-1].Arr-st[0].Dep))
	}
	if len(vs) == 0 {
		return math.NaN()
	}
	slices.Sort(vs)
	return vs[len(vs)/2]
}

// writeSpeedGeoJSON writes one LineString per bin with data, carrying every period's
// n/p15/p50/p85 in km/h, so QGIS can style any period without a re-run.
func writeSpeedGeoJSON(path string, profs []*speed.Profile) error {
	type feature struct {
		Type       string         `json:"type"`
		Geometry   map[string]any `json:"geometry"`
		Properties map[string]any `json:"properties"`
	}
	var feats []feature
	for _, p := range profs {
		for i, bin := range p.Bins {
			props := map[string]any{"route": p.Pattern.RouteID, "dir": p.Pattern.Dir, "shape": p.Pattern.ShapeID, "bin": i, "m0": float64(i) * p.BinLen}
			any := false
			for pi, name := range p.Periods {
				s := bin[pi]
				if s.N == 0 {
					continue
				}
				any = true
				props[name+"_n"] = s.N
				props[name+"_p15"] = round1(s.P15 * kmh)
				props[name+"_p50"] = round1(s.P50 * kmh)
				props[name+"_p85"] = round1(s.P85 * kmh)
			}
			if !any {
				continue
			}
			seg := p.Pattern.Shape.Slice(float64(i)*p.BinLen, float64(i+1)*p.BinLen)
			feats = append(feats, feature{Type: "Feature", Geometry: lineGeom(seg.Pts), Properties: props})
		}
	}
	b, err := json.Marshal(map[string]any{"type": "FeatureCollection", "features": feats})
	if err != nil {
		return err
	}
	return os.WriteFile(path, b, 0o644)
}

func lineGeom(pts []geo.XY) map[string]any {
	coords := make([][2]float64, len(pts))
	for i, p := range pts {
		lon, lat := geo.FromUTM(p)
		coords[i] = [2]float64{math.Round(lon*1e6) / 1e6, math.Round(lat*1e6) / 1e6}
	}
	return map[string]any{"type": "LineString", "coordinates": coords}
}

func round1(v float64) float64 { return math.Round(v*10) / 10 }
