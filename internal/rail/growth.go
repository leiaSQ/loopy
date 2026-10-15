package rail

import (
	"archive/zip"
	"bufio"
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/download"
	"github.com/leiaSQ/loopy/internal/geo"
)

// Growth extrapolates residents from the 2010 and 2020 censuses: each square cell keeps
// its 2010-2020 change per year (linear, not compounding, so a fast-growing exurb does
// not run away over fifty years). Jobs have no census series, so they grow with the
// region's residents.
type Growth struct {
	Cell      float64  `json:"cell_m"`
	States    []string `json:"states"` // PL 94-171 2010 zips: "District_of_Columbia/dc", ...
	MinFactor float64  `json:"min_factor"`
	MaxFactor float64  `json:"max_factor"`
	BaseYear  int      `json:"base_year"` // the people layer's year (2020)
	cells     map[[2]int32]*growthCell
	Pop10     float64 // study area, 2010
	Pop20     float64 // study area, 2020
}

type growthCell struct{ p10, p20 float64 }

const plURL = "https://www2.census.gov/census_2010/01-Redistricting_File--PL_94-171/%s2010.pl.zip"

func (g *Growth) zip(data, st string) string {
	return filepath.Join(data, "census", "2010", filepath.Base(st)+"2010.pl.zip")
}

// Fetch downloads the 2010 redistricting files (only their geographic headers are
// read: they carry every block's population and internal point).
func (g *Growth) Fetch(ctx context.Context, data string, rate int, logf func(string, ...any)) error {
	for _, st := range g.States {
		dst := g.zip(data, st)
		if _, err := os.Stat(dst); err == nil {
			continue
		}
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := download.Get(ctx, fmt.Sprintf(plURL, st), dst, rate, logf); err != nil {
			return err
		}
	}
	return nil
}

func (g *Growth) key(p geo.XY) [2]int32 {
	return [2]int32{int32(math.Floor(p.X / g.Cell)), int32(math.Floor(p.Y / g.Cell))}
}

// Load reads 2010 block populations and adds 2020's from the raw blocks (the trend
// compares like with like; the corrected layer is then scaled by it).
func (g *Growth) Load(data string, raw []census.Block, area geo.BBox) error {
	g.cells = map[[2]int32]*growthCell{}
	cell := func(p geo.XY) *growthCell {
		k := g.key(p)
		c := g.cells[k]
		if c == nil {
			c = &growthCell{}
			g.cells[k] = c
		}
		return c
	}
	for _, st := range g.States {
		path := g.zip(data, st)
		zr, err := zip.OpenReader(path)
		if err != nil {
			return fmt.Errorf("%w (run: loopy rail fetch)", err)
		}
		var geoFile *zip.File
		for _, f := range zr.File {
			if strings.HasSuffix(f.Name, "geo2010.pl") {
				geoFile = f
			}
		}
		if geoFile == nil {
			zr.Close()
			return fmt.Errorf("%s: no geo2010.pl", path)
		}
		rc, err := geoFile.Open()
		if err != nil {
			zr.Close()
			return err
		}
		sc := bufio.NewScanner(rc)
		sc.Buffer(make([]byte, 1<<16), 1<<20)
		for sc.Scan() {
			// Fixed width, 1-based columns from the 2010 PL 94-171 technical
			// documentation: SUMLEV 9-11, POP100 319-327, INTPTLAT 337-347,
			// INTPTLON 348-359.
			l := sc.Text()
			if len(l) < 359 || l[8:11] != "750" {
				continue
			}
			pop, err1 := strconv.Atoi(strings.TrimSpace(l[318:327]))
			lat, err2 := strconv.ParseFloat(strings.TrimSpace(l[336:347]), 64)
			lon, err3 := strconv.ParseFloat(strings.TrimSpace(l[347:359]), 64)
			if err1 != nil || err2 != nil || err3 != nil {
				rc.Close()
				zr.Close()
				return fmt.Errorf("%s: unreadable block row", path)
			}
			p := geo.ToUTM(lon, lat)
			cell(p).p10 += float64(pop)
			if area.Contains(p) {
				g.Pop10 += float64(pop)
			}
		}
		rc.Close()
		zr.Close()
		if err := sc.Err(); err != nil {
			return err
		}
	}
	// 2020 over the same area: cells the 2010 states cover.
	for _, b := range raw {
		if c := g.cells[g.key(b.Pt)]; c != nil {
			c.p20 += float64(b.Pop)
			if area.Contains(b.Pt) {
				g.Pop20 += float64(b.Pop)
			}
		}
	}
	return nil
}

// Factor is residents in year y over residents in the base year at p.
func (g *Growth) Factor(p geo.XY, y int) float64 {
	c := g.cells[g.key(p)]
	if c == nil || c.p20 <= 0 {
		return g.Regional(y)
	}
	f := (c.p20 + (c.p20-c.p10)/10*float64(y-g.BaseYear)) / c.p20
	return math.Min(math.Max(f, g.MinFactor), g.MaxFactor)
}

// Regional is the study area's factor, the same linear trend.
func (g *Growth) Regional(y int) float64 {
	if g.Pop20 <= 0 {
		return 1
	}
	return (g.Pop20 + (g.Pop20-g.Pop10)/10*float64(y-g.BaseYear)) / g.Pop20
}
