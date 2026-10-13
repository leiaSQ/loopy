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
	"os"
	"path/filepath"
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
	Land  float64    // ALAND20, m²
	Rings [][]geo.XY // outer and inner rings as the shapefile lists them
	Pt    geo.XY     // Census internal point: inside the block even when it is concave
}

// Density is residents + jobs per km² of land. Water-only blocks get 0.
func (b *Block) Density() float64 {
	if b.Land <= 0 {
		return 0
	}
	return float64(b.Pop+b.Jobs) / (b.Land / 1e6)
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
	geoCol, totCol := -1, -1
	for i, h := range hdr {
		switch h {
		case "w_geocode":
			geoCol = i
		case "C000":
			totCol = i
		}
	}
	if geoCol < 0 || totCol < 0 {
		return fmt.Errorf("%s: no w_geocode/C000 columns", path)
	}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		n, _ := strconv.Atoi(rec[totCol])
		jobs[strings.Clone(rec[geoCol])] += n
	}
}

func readBlocks(path string, jobs map[string]int, out []Block) ([]Block, error) {
	zr, err := shp.OpenZip(path)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	defer zr.Close()
	col := map[string]int{}
	for i, f := range zr.Fields() {
		col[f.String()] = i
	}
	for _, c := range []string{"GEOID20", "ALAND20", "POP20", "INTPTLAT20", "INTPTLON20"} {
		if _, ok := col[c]; !ok {
			return nil, fmt.Errorf("%s: no %s field", path, c)
		}
	}
	attr := func(name string) string { return strings.TrimSpace(zr.Attribute(col[name])) }

	for zr.Next() {
		lat, _ := strconv.ParseFloat(attr("INTPTLAT20"), 64)
		lon, _ := strconv.ParseFloat(attr("INTPTLON20"), 64)
		if lon < osm.Area[0] || lon > osm.Area[2] || lat < osm.Area[1] || lat > osm.Area[3] {
			continue
		}
		_, s := zr.Shape()
		poly, ok := s.(*shp.Polygon)
		if !ok {
			continue
		}
		b := Block{GEOID: attr("GEOID20"), Pt: geo.ToUTM(lon, lat)}
		b.Pop, _ = strconv.Atoi(attr("POP20"))
		b.Land, _ = strconv.ParseFloat(attr("ALAND20"), 64)
		b.Jobs = jobs[b.GEOID]
		for i := range poly.NumParts {
			lo, hi := int(poly.Parts[i]), int(poly.NumPoints)
			if i+1 < poly.NumParts {
				hi = int(poly.Parts[i+1])
			}
			ring := make([]geo.XY, 0, hi-lo)
			for _, p := range poly.Points[lo:hi] {
				ring = append(ring, geo.ToUTM(p.X, p.Y))
			}
			b.Rings = append(b.Rings, ring)
		}
		out = append(out, b)
	}
	return out, zr.Err()
}
