package main

import (
	"context"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"sort"
	"strings"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/layer"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

// ---------------------------------------------------------------------------- layer

func layerCmd() *command {
	fs := flag.NewFlagSet("layer", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	phase := fs.Int("phase", layer.LastPhase, "build through this phase, from raw: 1 scaffold, 2 download, 3 diagnostics, 4 schools, 5 federal, 6 other corrections, 7 control to COG, 8 final layer, 9 QA")
	lc := layerConfigFlag(fs)
	inputs := fs.String("inputs", "layer/inputs", "directory of the hand-edited input CSVs (tracked in git; lat/lon files at the top, block-keyed files under <vintage>/)")
	rate := fs.Int("rate", 300, "phase 2: bandwidth cap in KB/s (0 = none)")
	force := fs.Bool("force", false, "phase 2: download again even if the files are present")
	compare := fs.Bool("compare", true, "phase 8 and 9: also count every configured loop and its loop-only stops with raw and corrected people (needs loopy fetch gtfs and osm)")
	walk := fs.Float64("walk", 400, "walk radius for -compare, m")
	return &command{name: "layer", fs: fs, run: func(ctx context.Context, args []string) error {
		if err := runLayer(ctx, cm.data, *lc, *inputs, *phase, *rate, *force); err != nil {
			return err
		}
		if *compare && *phase >= 8 {
			return compareServed(ctx, cm, *lc, *walk)
		}
		return nil
	}}
}

func layerConfigFlag(fs *flag.FlagSet) *string {
	return fs.String("layer-config", "layer.json", "layer config: data vintages, URLs, study counties and every tunable. A new Census or LODES release is a new config file, not a code change")
}

func runLayer(ctx context.Context, data, cfgPath, inputs string, phase, rate int, force bool) error {
	cfg, err := layer.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	r := &layer.Run{Cfg: cfg, Data: data, Inputs: inputs, Rate: rate * 1000, Force: force, Logf: log.Printf}
	return r.Execute(ctx, phase)
}

// layerFiles locates a built layer: its final table, allocation points, and a credit
// line for figures.
func layerFiles(data, cfgPath string) (final, points, label string, err error) {
	cfg, err := layer.LoadConfig(cfgPath)
	if err != nil {
		return "", "", "", err
	}
	d := cfg.Dirs(data)
	// Short enough for a figure footer: the bottom band also holds the legends.
	label = fmt.Sprintf("%s Census blocks, %s %d and NCES enrolment, corrected by loopy layer",
		cfg.Vintage, cfg.LODES.Version, cfg.LODES.Year)
	return d.FinalCSV(), d.PointsCSV(), label, nil
}

// compareServed counts people served by every configured loop and each of its
// loop-only stops, with raw and corrected people, and explains the biggest changes
// from the ledger.
func compareServed(ctx context.Context, cm common, layerCfg string, walk float64) error {
	cfg, err := cm.load()
	if err != nil {
		return err
	}
	if len(cfg.Loops) == 0 {
		log.Printf("compare: no loops in %s; skipped", cm.config)
		return nil
	}
	lc, err := layer.LoadConfig(layerCfg)
	if err != nil {
		return err
	}
	dirs := lc.Dirs(cm.data)
	entries, err := layer.ReadLedger(dirs.Ledger())
	if err != nil {
		return err
	}
	byBlock := map[string][]layer.Entry{}
	for _, e := range entries {
		byBlock[e.Block] = append(byBlock[e.Block], e)
	}
	o := &mapOpts{cm: cm, cfg: cfg, walk: walk, compare: "route", approach: 800, period: "all", people: "layer", layerCfg: layerCfg}

	var rows []compareRow
	whole := map[string]loopCoverage{} // each corrected block's full people
	for i, lp := range cfg.Loops {
		if i%20 == 0 {
			log.Printf("compare: loop %d of %d", i+1, len(cfg.Loops))
		}
		feed, err := loadFeed(cm.data, "", []string{lp.Route}, true)
		if err != nil {
			return err
		}
		area := loopArea(feed, &lp, 3*walk+2000)
		net := loadNetworkIn(ctx, cm.data, area)
		if net == nil {
			return fmt.Errorf("compare needs the OSM network (loopy fetch osm)")
		}
		cor := loadBlocksIn(o, area)
		if o.people != "layer" {
			return fmt.Errorf("compare: the corrected layer did not load")
		}
		raw := inArea(blocksCache["raw"], area)
		for _, b := range cor {
			whole[b.GEOID] = loopCoverage{b.Pop, b.Jobs, b.Stud}
		}
		rep, err := analyzeLoop(o, feed, &lp, nil, net, cor)
		if err != nil {
			return err
		}
		g := rep.WalkGraph()
		rc, rb := countShed(g, rep.LoopShed, raw)
		cc, cb := countShed(g, rep.LoopShed, cor)
		rows = append(rows, compareRow{loop: lp.Name, stop: "(all loop stops)", raw: rc, cor: cc, rawBlocks: rb, corBlocks: cb})
		for _, id := range rep.LoopStops {
			st := feed.Stops[id]
			if st == nil {
				continue
			}
			s, ok := g.Nearest(st.XY, 150)
			if !ok {
				continue
			}
			res := g.Search([]walkshed.Snap{s}, walk)
			r, rb := countShed(g, res, raw)
			c, cb := countShed(g, res, cor)
			rows = append(rows, compareRow{loop: lp.Name, stop: id, name: st.Name, raw: r, cor: c, rawBlocks: rb, corBlocks: cb})
		}
	}
	sort.SliceStable(rows, func(i, j int) bool { return math.Abs(rows[i].delta()) > math.Abs(rows[j].delta()) })

	var csvb, md strings.Builder
	csvb.WriteString("loop,stop,stop_name,pop_raw,jobs_raw,pop_corrected,jobs_corrected,students,change\n")
	for _, r := range rows {
		fmt.Fprintf(&csvb, "%s,%s,%q,%d,%d,%d,%d,%d,%.0f\n", r.loop, r.stop, r.name, r.raw.Pop, r.raw.Jobs, r.cor.Pop, r.cor.Jobs, r.cor.Stud, r.delta())
	}
	fmt.Fprintf(&md, "# People served, before and after\n\nWithin %.0f m walk; raw = 2020 Census + LODES as downloaded, corrected = the layer (students counted too). Sorted by absolute change in residents + jobs + students. Full table: %s.\n\n| loop | stop | residents raw → corrected | jobs raw → corrected | students | change | why (largest ledger reasons on the served blocks) |\n|---|---|---|---|---|---|---|\n", walk, dirs.Comparison())
	for i, r := range rows {
		if i == 25 {
			break
		}
		fmt.Fprintf(&md, "| %s | %s %s | %d → %d | %d → %d | %d | %+.0f | %s |\n", r.loop, r.stop, r.name, r.raw.Pop, r.cor.Pop, r.raw.Jobs, r.cor.Jobs, r.cor.Stud, r.delta(), why(r, byBlock, whole))
	}
	if err := os.WriteFile(dirs.Comparison(), []byte(csvb.String()), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(dirs.ComparisonMD(), []byte(md.String()), 0o644); err != nil {
		return err
	}
	log.Printf("compare: %d loops, %d rows -> %s", len(cfg.Loops), len(rows), dirs.ComparisonMD())
	return nil
}

type loopCoverage struct{ Pop, Jobs, Stud int }

// compareRow is one loop or stop counted both ways.
type compareRow struct {
	loop, stop, name string
	raw, cor         loopCoverage
	// People counted per block, for explaining the change.
	rawBlocks, corBlocks map[string]loopCoverage
}

func (r compareRow) delta() float64 {
	return float64(r.cor.Pop+r.cor.Jobs+r.cor.Stud) - float64(r.raw.Pop+r.raw.Jobs+r.raw.Stud)
}

// countShed counts block points within a walkshed result, in all and per block.
func countShed(g *walkshed.Graph, res *walkshed.Result, blocks []census.Block) (loopCoverage, map[string]loopCoverage) {
	var c loopCoverage
	per := map[string]loopCoverage{}
	for i := range blocks {
		b := &blocks[i]
		for _, p := range b.Points() {
			s, ok := g.Nearest(p.Pt, 300)
			if !ok || math.IsInf(res.DistAt(s), 1) {
				continue
			}
			c.Pop += p.Pop
			c.Jobs += p.Jobs
			c.Stud += p.Stud
			x := per[b.GEOID]
			x.Pop, x.Jobs, x.Stud = x.Pop+p.Pop, x.Jobs+p.Jobs, x.Stud+p.Stud
			per[b.GEOID] = x
		}
	}
	return c, per
}

// why explains a change block by block. Under raw counts a block is all in or all
// out, by its internal point. Its change splits in two: what the ledger did to it (its
// corrected total if the internal point is reached, less its raw count), shared over
// the ledger reasons on the block in proportion to their size; and the rest, which is
// the large-block split reaching some of its buildings and not others.
func why(r compareRow, ledger map[string][]layer.Entry, whole map[string]loopCoverage) string {
	total := func(c loopCoverage) float64 { return float64(c.Pop + c.Jobs + c.Stud) }
	sum := map[string]float64{}
	blocks := map[string]bool{}
	for b := range r.rawBlocks {
		blocks[b] = true
	}
	for b := range r.corBlocks {
		blocks[b] = true
	}
	for b := range blocks {
		raw, inRaw := r.rawBlocks[b]
		expected := 0.0
		if inRaw {
			expected = total(whole[b])
		}
		if d := total(r.corBlocks[b]) - expected; math.Abs(d) >= 0.5 {
			sum["large-block split: buildings reached, not the block centre"] += d
		}
		d := expected - total(raw)
		if math.Abs(d) < 0.5 {
			continue
		}
		parts := map[string]float64{}
		var mag float64
		for _, e := range ledger[b] {
			if e.Field != "JOBS" && e.Field != "POP" && !strings.HasPrefix(e.Field, "ENR_") {
				continue
			}
			reason := e.Reason
			switch {
			case strings.HasPrefix(reason, "control to COG"):
				reason = "control to COG TAZ totals"
			case e.Phase == "4c" && !strings.HasPrefix(reason, "PSS"):
				reason = "enrollment " + strings.TrimPrefix(e.Field, "ENR_")
			}
			parts[reason] += e.Delta
			mag += math.Abs(e.Delta)
		}
		if mag == 0 {
			sum["rounding"] += d
			continue
		}
		for k, v := range parts {
			sum[k] += d * math.Abs(v) / mag
		}
	}
	keys := make([]string, 0, len(sum))
	for k := range sum {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return math.Abs(sum[keys[i]]) > math.Abs(sum[keys[j]]) })
	var parts []string
	for _, k := range keys[:min(3, len(keys))] {
		parts = append(parts, fmt.Sprintf("%s (%+.0f)", strings.ReplaceAll(k, "|", "/"), sum[k]))
	}
	return strings.Join(parts, "; ")
}

func inArea(bs []census.Block, area geo.BBox) []census.Block {
	var out []census.Block
	for _, b := range bs {
		if area.Contains(b.Pt) {
			out = append(out, b)
		}
	}
	return out
}
