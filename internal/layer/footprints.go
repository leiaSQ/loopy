package layer

import (
	"bufio"
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/leiaSQ/loopy/internal/osm"
)

// Building footprints come from OpenStreetMap: the same extracts loopy fetch osm reads
// for streets. Each building is placed on the block holding its centroid.

// residentialKinds are building=* values where people live. "yes" (unspecified) is
// neither residential nor not: it is used only when a block has no tagged building of
// the kind needed.
var residentialKinds = []string{"house", "residential", "apartments", "detached", "semidetached_house",
	"terrace", "bungalow", "dormitory", "farm", "houseboat", "static_caravan", "cabin", "townhouse"}

// nonJobKinds hold neither residents nor (meaningful) jobs.
var nonJobKinds = []string{"garage", "garages", "shed", "carport", "roof", "hut", "greenhouse", "parking", "ruins", "construction", "collapsed", "tent"}

func buildingClass(kind string) string {
	switch {
	case slices.Contains(residentialKinds, kind):
		return "res"
	case slices.Contains(nonJobKinds, kind):
		return "none"
	case kind == "yes":
		return "any"
	default:
		return "work"
	}
}

// footprints are the kept area's buildings, with the block each one is on.
type footprints struct {
	B     []osm.Building
	Block []string
}

func (r *Run) loadFootprints(ctx context.Context, b *Base) (*footprints, error) {
	c := r.Cfg
	if c.OSMURL == "" {
		return nil, nil
	}
	man, err := readManifest(r.dirs.Manifest())
	if err != nil {
		return nil, err
	}
	key := c.Hash()
	var paths []string
	for _, s := range c.States {
		u := c.Expand(c.OSMURL, map[string]string{"osmname": s.OSM})
		rel := filepath.Join("osm", filepath.Base(u))
		row, ok := man[rel]
		if !ok {
			return nil, fmt.Errorf("%s is not downloaded; run: loopy fetch layer", rel)
		}
		key += row.SHA256[:8]
		paths = append(paths, filepath.Join(r.dirs.Raw(""), rel))
	}
	cache := filepath.Join(r.dirs.Interim(), "buildings.gob")
	var fp footprints
	if err := readGob(cache, key, &fp); err == nil {
		return &fp, nil
	}

	ix := b.index()
	env := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, g := range b.Geom {
		extend(&env, envelope(g))
	}
	seen := map[string]bool{}
	for _, p := range paths {
		r.Logf("reading buildings from %s (three passes; a few minutes for a large state)", filepath.Base(p))
		bs, err := osm.Buildings(ctx, p, func(lon, lat float64) bool {
			return lon >= env[0] && lon <= env[2] && lat >= env[1] && lat <= env[3]
		})
		if err != nil {
			return nil, err
		}
		n := 0
		for _, x := range bs {
			// Extracts overlap at state lines.
			if seen[x.ID] {
				continue
			}
			blk := ix.At(x.Lon, x.Lat)
			if blk == "" {
				continue
			}
			seen[x.ID] = true
			fp.B = append(fp.B, x)
			fp.Block = append(fp.Block, blk)
			n++
		}
		r.Logf("%s: %d buildings on kept blocks", filepath.Base(p), n)
	}
	if err := writeGob(cache, key, &fp); err != nil {
		r.Logf("warning: could not cache buildings: %v", err)
	}
	return &fp, nil
}

// namedAreas are OSM's named campus-like polygons (landuse, military, amenity, office,
// government) in the kept area: where a federal campus or base is mapped as a site
// rather than as one building.
type namedAreas struct {
	A []osm.NamedArea
}

func (r *Run) loadAreas(ctx context.Context, b *Base) (*namedAreas, error) {
	c := r.Cfg
	if c.OSMURL == "" {
		return nil, nil
	}
	man, err := readManifest(r.dirs.Manifest())
	if err != nil {
		return nil, err
	}
	key := c.Hash()
	var paths []string
	for _, s := range c.States {
		u := c.Expand(c.OSMURL, map[string]string{"osmname": s.OSM})
		rel := filepath.Join("osm", filepath.Base(u))
		row, ok := man[rel]
		if !ok {
			return nil, fmt.Errorf("%s is not downloaded; run: loopy fetch layer", rel)
		}
		key += row.SHA256[:8]
		paths = append(paths, filepath.Join(r.dirs.Raw(""), rel))
	}
	cache := filepath.Join(r.dirs.Interim(), "areas.gob")
	key += "-v2" // v2: outlines kept
	var na namedAreas
	if err := readGob(cache, key, &na); err == nil {
		return &na, nil
	}
	env := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	for _, g := range b.Geom {
		extend(&env, envelope(g))
	}
	seen := map[string]bool{}
	for _, p := range paths {
		as, err := osm.Areas(ctx, p, func(lon, lat float64) bool {
			return lon >= env[0] && lon <= env[2] && lat >= env[1] && lat <= env[3]
		})
		if err != nil {
			return nil, err
		}
		for _, a := range as {
			if !seen[a.ID] {
				seen[a.ID] = true
				na.A = append(na.A, a)
			}
		}
	}
	r.Logf("OpenStreetMap: %d named campus-like areas", len(na.A))
	if err := writeGob(cache, key, &na); err != nil {
		r.Logf("warning: could not cache areas: %v", err)
	}
	return &na, nil
}

// blockBuildings summarizes footprints per block.
type blockBuildings struct {
	N, Res, Work, Any   int
	Area, Floor         float64
	WithLevels          int
	ResFloor, WorkFloor float64
}

func (fp *footprints) byBlock() map[string]*blockBuildings {
	out := map[string]*blockBuildings{}
	for i, x := range fp.B {
		s := out[fp.Block[i]]
		if s == nil {
			s = &blockBuildings{}
			out[fp.Block[i]] = s
		}
		f := floorArea(x)
		s.N++
		s.Area += x.Area
		s.Floor += f
		if x.Levels > 0 {
			s.WithLevels++
		}
		switch buildingClass(x.Kind) {
		case "res":
			s.Res++
			s.ResFloor += f
		case "work":
			s.Work++
			s.WorkFloor += f
		case "any":
			s.Any++
		}
	}
	return out
}

// floorArea is footprint x levels, one level where OSM has none.
func floorArea(x osm.Building) float64 { return x.Area * math.Max(x.Levels, 1) }

// coverage reports, per county, how complete OSM's buildings look: buildings per
// housing unit is a rough check (a county mapped from an import has about one building
// per single-family home), and the share with levels says how much of the floor area
// is real rather than one storey assumed.
func (r *Run) footprintCoverage(b *Base, fp *footprints, md *strings.Builder) map[string]bool {
	t := b.T
	type cov struct{ n, lv, hu, blocksJobs, blocksJobsNoBldg float64 }
	by := map[string]*cov{}
	for _, cty := range r.Cfg.StudyCounties {
		by[cty] = &cov{}
	}
	for i, x := range fp.B {
		if c := by[fp.Block[i][:5]]; c != nil {
			c.n++
			if x.Levels > 0 {
				c.lv++
			}
		}
	}
	per := fp.byBlock()
	for i, id := range t.IDs {
		c := by[id[:5]]
		if c == nil {
			continue
		}
		c.hu += t.Col("HU")[i]
		if t.Col(colJobs)[i] > 0 {
			c.blocksJobs++
			if per[id] == nil {
				c.blocksJobsNoBldg++
			}
		}
	}
	good := map[string]bool{}
	md.WriteString("\n## OpenStreetMap building coverage\n\n| county | buildings | with levels | buildings per housing unit | blocks with jobs | of which no building | usable |\n|---|---|---|---|---|---|---|\n")
	for _, cty := range r.Cfg.StudyCounties {
		c := by[cty]
		ratio := 0.0
		if c.hu > 0 {
			ratio = c.n / c.hu
		}
		// An import-quality county has well over one building per three housing units
		// even with dense apartments; far below that, missing outlines would read as
		// geocoding anomalies.
		ok := ratio >= 0.3
		good[cty] = ok
		lvShare := 0.0
		if c.n > 0 {
			lvShare = c.lv / c.n
		}
		fmt.Fprintf(md, "| %s | %.0f | %.0f%% | %.2f | %.0f | %.0f | %v |\n", cty, c.n, 100*lvShare, ratio, c.blocksJobs, c.blocksJobsNoBldg, ok)
	}
	md.WriteString("\nA county is usable for the no-building check when it has at least 0.3 buildings per housing unit; elsewhere a block without buildings says more about the map than about the jobs.\n")
	return good
}

// --------------------------------------------------------------------- gob cache

func readGob(path, key string, v any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := gob.NewDecoder(bufio.NewReader(f))
	var k string
	if err := dec.Decode(&k); err != nil {
		return err
	}
	if k != key {
		return errors.New("stale")
	}
	return dec.Decode(v)
}

func writeGob(path, key string, v any) error {
	f, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	enc := gob.NewEncoder(w)
	err = errors.Join(enc.Encode(key), enc.Encode(v), w.Flush(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}
