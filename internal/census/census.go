// Package census builds the block-level residents + jobs layer: 2020 Decennial
// population from the TIGER/Line block shapefiles (which carry POP20 themselves, so no
// Census API key is needed) joined to LEHD LODES workplace job counts.
package census

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/csv"
	"encoding/gob"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jonas-p/go-shp"

	"github.com/leiaSQ/loopy/internal/download"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

// LODESYear is the newest LODES8 release published for DC, MD and VA as of 2026-10.
const LODESYear = 2023

type state struct{ fips, abbr string }

var states = []state{{"11", "dc"}, {"24", "md"}, {"51", "va"}}

func tigerURL(s state) string {
	return "https://www2.census.gov/geo/tiger/TIGER2020/TABBLOCK20/tl_2020_" + s.fips + "_tabblock20.zip"
}

// WAC = workplace area characteristics; S000 all workers, JT00 all jobs (a person with
// two jobs counts twice, which is right for "how many jobs are here").
func lodesURL(s state, year int) string {
	return fmt.Sprintf("https://lehd.ces.census.gov/data/lodes/LODES8/%s/wac/%s_wac_S000_JT00_%d.csv.gz", s.abbr, s.abbr, year)
}

func dir(data string) string { return filepath.Join(data, "census") }

// Fetch downloads the block shapefiles and job counts.
func Fetch(ctx context.Context, data string, force bool, rate int, logf func(string, ...any)) error {
	if err := os.MkdirAll(dir(data), 0o755); err != nil {
		return err
	}
	for _, s := range states {
		for _, u := range []string{tigerURL(s), lodesURL(s, LODESYear)} {
			dst := filepath.Join(dir(data), filepath.Base(u))
			if _, err := os.Stat(dst); err == nil && !force {
				logf("have %s", dst)
				continue
			}
			logf("downloading %s", u)
			if err := download.Get(ctx, u, dst, rate, logf); err != nil {
				return err
			}
		}
	}
	return nil
}

// Block is one 2020 Census block.
type Block struct {
	GEOID string
	Pop   int
	Jobs  int
	Stud  int        // enrolled students (corrected layer only)
	Land  float64    // ALAND20, m²
	Rings [][]geo.XY // outer and inner rings as the shapefile lists them
	Pt    geo.XY     // Census internal point: inside the block even when it is concave
	// Sub, when set, shares the block's people out over points (its buildings, for a
	// large block in the corrected layer); counts then go point by point. The sub
	// points' values sum to the block's.
	Sub []SubPoint
}

// SubPoint is part of a block's residents, jobs and students at one place.
type SubPoint struct {
	Pt              geo.XY
	Pop, Jobs, Stud int
}

// Points returns where the block's people are: its sub points, or the block's
// internal point holding everything.
func (b *Block) Points() []SubPoint {
	if len(b.Sub) > 0 {
		return b.Sub
	}
	return []SubPoint{{b.Pt, b.Pop, b.Jobs, b.Stud}}
}

// Density is residents + jobs per km² of land. Water-only blocks get 0.
func (b *Block) Density() float64 {
	if b.Land <= 0 {
		return 0
	}
	return float64(b.Pop+b.Jobs) / (b.Land / 1e6)
}

// ApplyLayer replaces residents and jobs with the corrected layer's (loopy layer):
// finalCSV is processed/blocks_final.csv, pointsCSV processed/allocation_points.csv.
// Values are rounded to whole people per block, and a split block's whole numbers are
// shared over its points by largest remainder, so points always sum to the block. It
// returns how many blocks it changed; blocks the layer lacks keep raw values.
func ApplyLayer(bs []Block, finalCSV, pointsCSV string) (int, error) {
	idx := make(map[string]int, len(bs))
	for i := range bs {
		idx[bs[i].GEOID] = i
	}
	n := 0
	err := eachCSV(finalCSV, []string{"block_geoid", "POP", "JOBS", "STUDENTS"}, func(v map[string]string) error {
		i, ok := idx[v["block_geoid"]]
		if !ok {
			return nil
		}
		b := &bs[i]
		var err error
		if b.Pop, err = roundInt(v["POP"]); err != nil {
			return err
		}
		if b.Jobs, err = roundInt(v["JOBS"]); err != nil {
			return err
		}
		if b.Stud, err = roundInt(v["STUDENTS"]); err != nil {
			return err
		}
		b.Sub = nil
		n++
		return nil
	})
	if err != nil {
		return 0, err
	}
	type w struct {
		pt        geo.XY
		pop, jobs float64
	}
	byBlock := map[int][]w{}
	err = eachCSV(pointsCSV, []string{"block_geoid", "lon", "lat", "pop_weight", "jobs_weight"}, func(v map[string]string) error {
		i, ok := idx[v["block_geoid"]]
		if !ok {
			return nil
		}
		var f [4]float64
		for k, c := range []string{"lon", "lat", "pop_weight", "jobs_weight"} {
			var err error
			if f[k], err = strconv.ParseFloat(v[c], 64); err != nil {
				return fmt.Errorf("%s: %s %q: %w", pointsCSV, c, v[c], err)
			}
		}
		byBlock[i] = append(byBlock[i], w{geo.ToUTM(f[0], f[1]), f[2], f[3]})
		return nil
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return 0, err
	}
	for i, pts := range byBlock {
		b := &bs[i]
		pw, jw := make([]float64, len(pts)), make([]float64, len(pts))
		for k, p := range pts {
			pw[k], jw[k] = p.pop, p.jobs
		}
		pop, jobs := shares(b.Pop, pw), shares(b.Jobs, jw)
		// Whatever has no building to go to (and all students) stays at the block point.
		rest := SubPoint{Pt: b.Pt, Pop: b.Pop, Jobs: b.Jobs, Stud: b.Stud}
		for k, p := range pts {
			if pop[k] == 0 && jobs[k] == 0 {
				continue
			}
			b.Sub = append(b.Sub, SubPoint{Pt: p.pt, Pop: pop[k], Jobs: jobs[k]})
			rest.Pop -= pop[k]
			rest.Jobs -= jobs[k]
		}
		if rest.Pop != 0 || rest.Jobs != 0 || rest.Stud != 0 {
			b.Sub = append(b.Sub, rest)
		}
	}
	return n, nil
}

// shares splits a whole number over weights by largest remainder; all-zero weights
// give all zeros (the block point keeps it).
func shares(total int, w []float64) []int {
	out := make([]int, len(w))
	var sum float64
	for _, x := range w {
		sum += x
	}
	if sum <= 0 || total == 0 {
		return out
	}
	type rem struct {
		k int
		r float64
	}
	rs := make([]rem, len(w))
	given := 0
	for k, x := range w {
		exact := float64(total) * x / sum
		out[k] = int(math.Floor(exact))
		given += out[k]
		rs[k] = rem{k, exact - math.Floor(exact)}
	}
	sort.SliceStable(rs, func(a, b int) bool { return rs[a].r > rs[b].r })
	for i := 0; given < total; i++ {
		out[rs[i].k]++
		given++
	}
	return out
}

func roundInt(s string) (int, error) {
	f, err := strconv.ParseFloat(s, 64)
	if err != nil {
		return 0, err
	}
	return int(math.Round(f)), nil
}

func eachCSV(path string, need []string, fn func(map[string]string) error) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	r := csv.NewReader(bufio.NewReader(f))
	r.ReuseRecord = true
	hdr, err := r.Read()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	hdr = slices.Clone(hdr)
	idx := make([]int, len(need))
	for k, n := range need {
		if idx[k] = slices.Index(hdr, n); idx[k] < 0 {
			return fmt.Errorf("%s: no %s column", path, n)
		}
	}
	v := make(map[string]string, len(need))
	for {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		for k, n := range need {
			v[n] = rec[idx[k]]
		}
		if err := fn(v); err != nil {
			return err
		}
	}
}

// Load returns every block whose internal point is in osm.Area, cached as gob.
func Load(data string, logf func(string, ...any)) ([]Block, error) {
	cache := filepath.Join(dir(data), fmt.Sprintf("blocks-%d.gob", LODESYear))
	if f, err := os.Open(cache); err == nil {
		defer f.Close()
		var bs []Block
		if err := gob.NewDecoder(bufio.NewReader(f)).Decode(&bs); err == nil {
			return bs, nil
		}
	}

	jobs := map[string]int{}
	var out []Block
	var missing []string
	for _, s := range states {
		wac := filepath.Join(dir(data), filepath.Base(lodesURL(s, LODESYear)))
		shp := filepath.Join(dir(data), filepath.Base(tigerURL(s)))
		_, e1 := os.Stat(wac)
		_, e2 := os.Stat(shp)
		if e1 != nil || e2 != nil {
			missing = append(missing, s.abbr)
			continue
		}
		if err := readWAC(wac, jobs); err != nil {
			return nil, err
		}
		t0 := time.Now()
		n0 := len(out)
		var err error
		if out, err = readBlocks(shp, jobs, out); err != nil {
			return nil, err
		}
		logf("%s: %d blocks in area (%s)", filepath.Base(shp), len(out)-n0, time.Since(t0).Round(time.Second))
	}
	if len(missing) == len(states) {
		return nil, fmt.Errorf("no Census files in %s; run: loopy fetch census", dir(data))
	}
	if len(missing) > 0 {
		// Usable, but not cached as if complete.
		logf("warning: Census files missing for %v; blocks there are not drawn or counted (loopy fetch census)", missing)
		return out, nil
	}

	if f, err := os.Create(cache + ".part"); err == nil {
		w := bufio.NewWriter(f)
		err = errors.Join(gob.NewEncoder(w).Encode(out), w.Flush(), f.Close())
		if err == nil {
			err = os.Rename(cache+".part", cache)
		}
		if err != nil {
			logf("warning: could not cache blocks: %v", err)
		}
	}
	return out, nil
}

func readWAC(path string, jobs map[string]int) error {
	return EachWAC(path, func(hdr []string) ([]string, error) {
		if !slices.Contains(hdr, "C000") {
			return nil, fmt.Errorf("%s: no C000 column", path)
		}
		return []string{"C000"}, nil
	}, func(geocode string, v []float64) {
		jobs[strings.Clone(geocode)] += int(v[0])
	})
}

// EachWAC reads a LODES WAC file (gzipped CSV). pick sees the header and names the
// numeric columns wanted; fn then gets each row's w_geocode (a 15-character string,
// never an int: leading zeros matter) and those columns' values. geocode is only valid
// during the call.
func EachWAC(path string, pick func(hdr []string) ([]string, error), fn func(geocode string, v []float64)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	cr := csv.NewReader(gz)
	cr.ReuseRecord = true
	hdr, err := cr.Read()
	if err != nil {
		return err
	}
	hdr = slices.Clone(hdr)
	geoCol := slices.Index(hdr, "w_geocode")
	if geoCol < 0 {
		return fmt.Errorf("%s: no w_geocode column", path)
	}
	want, err := pick(hdr)
	if err != nil {
		return err
	}
	idx := make([]int, len(want))
	for i, w := range want {
		if idx[i] = slices.Index(hdr, w); idx[i] < 0 {
			return fmt.Errorf("%s: no %s column", path, w)
		}
	}
	v := make([]float64, len(want))
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		if len(rec[geoCol]) != 15 {
			return fmt.Errorf("%s: w_geocode %q is not 15 characters", path, rec[geoCol])
		}
		for i, c := range idx {
			if v[i], err = strconv.ParseFloat(rec[c], 64); err != nil {
				return fmt.Errorf("%s: %s %s: %w", path, rec[geoCol], want[i], err)
			}
		}
		fn(rec[geoCol], v)
	}
}

func readBlocks(path string, jobs map[string]int, out []Block) ([]Block, error) {
	err := EachBlock(path, "20", []string{"ALAND", "POP", "INTPTLAT", "INTPTLON"}, func(attr func(string) string, rings [][][2]float64) error {
		lat, _ := strconv.ParseFloat(attr("INTPTLAT"), 64)
		lon, _ := strconv.ParseFloat(attr("INTPTLON"), 64)
		if lon < osm.Area[0] || lon > osm.Area[2] || lat < osm.Area[1] || lat > osm.Area[3] {
			return nil
		}
		b := Block{GEOID: attr("GEOID"), Pt: geo.ToUTM(lon, lat)}
		b.Pop, _ = strconv.Atoi(attr("POP"))
		b.Land, _ = strconv.ParseFloat(attr("ALAND"), 64)
		b.Jobs = jobs[b.GEOID]
		for _, r := range rings {
			ring := make([]geo.XY, len(r))
			for i, p := range r {
				ring[i] = geo.ToUTM(p[0], p[1])
			}
			b.Rings = append(b.Rings, ring)
		}
		out = append(out, b)
		return nil
	})
	return out, err
}

// EachBlock reads a TIGER/Line tabulation-block shapefile zip. Field names are given
// without the vintage suffix ("POP" reads POP20 when suffix is "20"); GEOID is always
// available. fn gets attribute lookup by those names and the polygon's rings in lon/lat
// as the shapefile lists them (outer rings clockwise, holes counter-clockwise). A
// missing field is an error before any record is read.
func EachBlock(path, suffix string, fields []string, fn func(attr func(string) string, rings [][][2]float64) error) error {
	zr, err := shp.OpenZip(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer zr.Close()
	col := map[string]int{}
	for i, f := range zr.Fields() {
		col[f.String()] = i
	}
	for _, c := range append([]string{"GEOID"}, fields...) {
		if _, ok := col[c+suffix]; !ok {
			return fmt.Errorf("%s: no %s field", path, c+suffix)
		}
	}
	attr := func(name string) string { return strings.TrimSpace(zr.Attribute(col[name+suffix])) }
	for zr.Next() {
		_, s := zr.Shape()
		poly, ok := s.(*shp.Polygon)
		if !ok {
			continue
		}
		rings := make([][][2]float64, 0, poly.NumParts)
		for i := range poly.NumParts {
			lo, hi := int(poly.Parts[i]), int(poly.NumPoints)
			if i+1 < poly.NumParts {
				hi = int(poly.Parts[i+1])
			}
			ring := make([][2]float64, 0, hi-lo)
			for _, p := range poly.Points[lo:hi] {
				ring = append(ring, [2]float64{p.X, p.Y})
			}
			rings = append(rings, ring)
		}
		if err := fn(attr, rings); err != nil {
			return err
		}
	}
	return zr.Err()
}
