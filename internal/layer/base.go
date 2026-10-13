package layer

import (
	"bufio"
	"encoding/gob"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/leiaSQ/loopy/internal/census"
	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/osm"
)

// Base is the raw block table and its geometry: every block in a study county, plus
// blocks elsewhere whose internal point is in loopy's analysis area (osm.Area), so
// walksheds at the edges still count people. Those carry CORRECTED = 0 and keep raw
// values throughout.
type Base struct {
	T      *Table
	Geom   map[string]Polygon // lon/lat
	Pt     map[string][2]float64
	Checks []string // cross-checks run while building, for the report
}

// sectorCols are the LODES columns kept per job type: total and the 20 NAICS sectors.
func sectorCols() []string {
	out := []string{"C000"}
	for i := 1; i <= 20; i++ {
		out = append(out, fmt.Sprintf("CNS%02d", i))
	}
	return out
}

// Ledgered columns: the only ones stages change, and only through the Ledger.
const (
	colPop       = "POP"
	colJobs      = "JOBS"
	colJobsFed   = "JOBS_FED"
	colJobsSLGov = "JOBS_SLGOV"
)

func (r *Run) loadBase() (*Base, error) {
	man, err := readManifest(r.dirs.Manifest())
	if err != nil {
		return nil, err
	}
	if len(man) == 0 {
		return nil, fmt.Errorf("no downloads under %s; run: loopy fetch layer", r.dirs.Raw(""))
	}
	// The cache is keyed on the raw files' hashes and the config, so editing either
	// rebuilds it; deleting interim/ always does.
	key := r.Cfg.Hash()
	for _, k := range slices.Sorted(maps.Keys(man)) {
		if strings.HasPrefix(k, "tiger/") || strings.HasPrefix(k, "lodes/") || strings.HasPrefix(k, "decennial/") {
			key += man[k].SHA256[:8]
		}
	}
	cache := filepath.Join(r.dirs.Interim(), "base.gob")
	if b, err := readBaseCache(cache, key); err == nil {
		r.Logf("base table from %s (%d blocks)", cache, len(b.T.IDs))
		return b, nil
	}
	b, err := r.buildBase()
	if err != nil {
		return nil, err
	}
	if err := writeBaseCache(cache, key, b); err != nil {
		r.Logf("warning: could not cache base table: %v", err)
	}
	return b, nil
}

func (r *Run) buildBase() (*Base, error) {
	c := r.Cfg
	type blk struct {
		attrs map[string]float64
		geom  Polygon
		pt    [2]float64
	}
	blocks := map[string]*blk{}
	keep := func(geoid string, lon, lat float64) bool {
		return c.InStudyArea(geoid) || lon >= osm.Area[0] && lon <= osm.Area[2] && lat >= osm.Area[1] && lat <= osm.Area[3]
	}
	var checks []string
	for _, s := range c.States {
		kv := map[string]string{"fips": s.FIPS, "st": s.Abbr, "statename": s.Name}
		tiger := filepath.Join(r.dirs.Raw("tiger"), filepath.Base(c.Expand(c.TigerURL, kv)))
		n0 := len(blocks)
		err := census.EachBlock(tiger, c.Suffix(), []string{"ALAND", "AWATER", "POP", "HOUSING", "INTPTLAT", "INTPTLON"},
			func(attr func(string) string, rings [][][2]float64) error {
				lat, _ := strconv.ParseFloat(attr("INTPTLAT"), 64)
				lon, _ := strconv.ParseFloat(attr("INTPTLON"), 64)
				id := attr("GEOID")
				if !keep(id, lon, lat) {
					return nil
				}
				a := map[string]float64{}
				for _, f := range []string{"ALAND", "AWATER", "POP", "HOUSING"} {
					v, err := strconv.ParseFloat(attr(f), 64)
					if err != nil {
						return fmt.Errorf("%s: block %s %s%s %q: %w", tiger, id, f, c.Suffix(), attr(f), err)
					}
					a[f] = v
				}
				blocks[strings.Clone(id)] = &blk{attrs: a, geom: Polygon(rings), pt: [2]float64{lon, lat}}
				return nil
			})
		if err != nil {
			return nil, err
		}
		r.Logf("%s: %d blocks kept", filepath.Base(tiger), len(blocks)-n0)
	}

	ids := make([]string, 0, len(blocks))
	for id := range blocks {
		ids = append(ids, id)
	}
	t := NewTable(ids)
	county, corrected := t.Text("COUNTY"), t.Text("CORRECTED")
	for i, id := range t.IDs {
		b := blocks[id]
		county[i] = id[:5]
		corrected[i] = "0"
		if c.InStudyArea(id) {
			corrected[i] = "1"
		}
		t.Col(colPop)[i] = b.attrs["POP"]
		t.Col("HU")[i] = b.attrs["HOUSING"]
		t.Col("ALAND")[i] = b.attrs["ALAND"]
		t.Col("AWATER")[i] = b.attrs["AWATER"]
	}

	// Decennial group quarters, cross-checked against TIGER's own POP and HOUSING.
	layout, err := c.plLayout(filepath.Join(r.dirs.Raw("decennial"), "variables.json"))
	if err != nil {
		return nil, err
	}
	var popMismatch, huMismatch, plMissing int
	for _, s := range c.States {
		kv := map[string]string{"fips": s.FIPS, "st": s.Abbr, "statename": s.Name}
		zp := filepath.Join(r.dirs.Raw("decennial"), filepath.Base(c.Expand(c.Decennial.ZipURL, kv)))
		pl, cols, err := c.readPL(zp, s, layout)
		if err != nil {
			return nil, err
		}
		for i, id := range t.IDs {
			if id[:2] != s.FIPS {
				continue
			}
			row, ok := pl[id]
			if !ok {
				plMissing++
				continue
			}
			for j, col := range cols {
				t.Col(col)[i] = row[j]
			}
		}
	}
	if t.Has("POP_PL") {
		for i := range t.IDs {
			if t.Col("POP_PL")[i] != t.Col(colPop)[i] {
				popMismatch++
			}
			if t.Has("HU_PL") && t.Col("HU_PL")[i] != t.Col("HU")[i] {
				huMismatch++
			}
		}
	}
	if plMissing > 0 || popMismatch > 0 || huMismatch > 0 {
		return nil, fmt.Errorf("decennial file disagrees with TIGER: %d blocks missing from it, %d population and %d housing-unit mismatches; the layout or vintage is wrong",
			plMissing, popMismatch, huMismatch)
	}
	checks = append(checks, fmt.Sprintf("PL 94-171 block population and housing units equal TIGER POP%s and HOUSING%s for all %d blocks", c.Suffix(), c.Suffix(), len(t.IDs)))
	if t.Has("GQ_TOTAL") && t.Has("GQ_INST") && t.Has("GQ_NONINST") {
		bad := 0
		for i := range t.IDs {
			if t.Col("GQ_INST")[i]+t.Col("GQ_NONINST")[i] != t.Col("GQ_TOTAL")[i] {
				bad++
			}
		}
		if bad > 0 {
			return nil, fmt.Errorf("decennial: GQ_INST + GQ_NONINST != GQ_TOTAL on %d blocks; vars point at the wrong cells", bad)
		}
		checks = append(checks, "GQ_INST + GQ_NONINST = GQ_TOTAL on every block")
	}

	// LODES by job type.
	sectors := sectorCols()
	for _, s := range c.States {
		for _, jt := range c.LODES.JobTypes {
			kv := map[string]string{"st": s.Abbr, "jt": jt}
			p := filepath.Join(r.dirs.Raw("lodes"), filepath.Base(c.Expand(c.LODES.WACURL, kv)))
			cols := make([][]float64, len(sectors))
			for i, sc := range sectors {
				cols[i] = t.Col(jt + "_" + sc)
			}
			var stateTotal, kept float64
			err := census.EachWAC(p, func([]string) ([]string, error) { return sectors, nil }, func(g string, v []float64) {
				stateTotal += v[0]
				i, ok := t.Row(g)
				if !ok {
					return // a block outside the kept area
				}
				kept += v[0]
				for j := range v {
					cols[j][i] += v[j]
				}
			})
			if err != nil {
				return nil, err
			}
			if jt == c.LODES.CountBasis {
				r.Logf("%s: %.0f of %.0f %s jobs on kept blocks", filepath.Base(p), kept, stateTotal, s.Abbr)
			}
		}
	}
	// Every LODES job in a study county must land on a block: the geographies must match.
	for _, s := range c.States {
		kv := map[string]string{"st": s.Abbr, "jt": c.LODES.CountBasis}
		p := filepath.Join(r.dirs.Raw("lodes"), filepath.Base(c.Expand(c.LODES.WACURL, kv)))
		var orphan float64
		err := census.EachWAC(p, func([]string) ([]string, error) { return []string{"C000"}, nil }, func(g string, v []float64) {
			if _, ok := t.Row(g); !ok && c.InStudyArea(g) {
				orphan += v[0]
			}
		})
		if err != nil {
			return nil, err
		}
		if orphan > 0 {
			return nil, fmt.Errorf("%s: %.0f jobs in study counties are on blocks not in the %s TIGER file; LODES and block vintages differ", p, orphan, c.Vintage)
		}
	}
	checks = append(checks, fmt.Sprintf("every %s job in the study counties joins to a %s block", c.LODES.Version, c.Vintage))

	basis := c.LODES.CountBasis + "_C000"
	jobs, fed, slgov := t.Col(colJobs), t.Col(colJobsFed), t.Col(colJobsSLGov)
	all, priv, fedc := t.Col("JT00_C000"), t.Col("JT02_C000"), t.Col("JT04_C000")
	for i := range t.IDs {
		jobs[i] = t.Col(basis)[i]
		fed[i] = fedc[i]
		// Approximate state + local government: all jobs less private and federal. Noise
		// infusion can make it slightly negative; floor at 0.
		slgov[i] = math.Max(all[i]-priv[i]-fedc[i], 0)
	}

	b := &Base{T: t, Geom: map[string]Polygon{}, Pt: map[string][2]float64{}, Checks: checks}
	for id, x := range blocks {
		b.Geom[id], b.Pt[id] = x.geom, x.pt
	}
	return b, nil
}

// Acres of land.
func (b *Base) Acres(i int) float64 { return b.T.Col("ALAND")[i] / 4046.8564224 }

// ------------------------------------------------------------------ point lookup

// blockIndex finds the block containing a lon/lat point, through a grid of block
// bounding boxes.
type blockIndex struct {
	b     *Base
	cells map[[2]int][]string
}

const cellDeg = 0.01

func cellOf(lon, lat float64) [2]int {
	return [2]int{int(math.Floor(lon / cellDeg)), int(math.Floor(lat / cellDeg))}
}

func (b *Base) index() *blockIndex {
	ix := &blockIndex{b: b, cells: map[[2]int][]string{}}
	for _, id := range b.T.IDs {
		e := envelope(b.Geom[id])
		lo, hi := cellOf(e[0], e[1]), cellOf(e[2], e[3])
		for x := lo[0]; x <= hi[0]; x++ {
			for y := lo[1]; y <= hi[1]; y++ {
				ix.cells[[2]int{x, y}] = append(ix.cells[[2]int{x, y}], id)
			}
		}
	}
	return ix
}

// At returns the block containing the point, or "" if none of the kept blocks does.
func (ix *blockIndex) At(lon, lat float64) string {
	p := [2]float64{lon, lat}
	for _, id := range ix.cells[cellOf(lon, lat)] {
		if ix.b.Geom[id].Contains(p) {
			return id
		}
	}
	return ""
}

// dist is metres between two lon/lat points, via UTM 18N.
func dist(a, b [2]float64) float64 {
	return geo.Dist(geo.ToUTM(a[0], a[1]), geo.ToUTM(b[0], b[1]))
}

// ------------------------------------------------------------------- cache

type baseGob struct {
	Key    string
	IDs    []string
	Order  []string
	Cols   map[string][]float64
	Text   map[string][]string
	Geom   map[string]Polygon
	Pt     map[string][2]float64
	Checks []string
}

func readBaseCache(path, key string) (*Base, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var g baseGob
	if err := gob.NewDecoder(bufio.NewReader(f)).Decode(&g); err != nil {
		return nil, err
	}
	if g.Key != key {
		return nil, errors.New("stale")
	}
	t := NewTable(g.IDs)
	for _, c := range g.Order {
		copy(t.Col(c), g.Cols[c])
	}
	for c, v := range g.Text {
		copy(t.Text(c), v)
	}
	return &Base{T: t, Geom: g.Geom, Pt: g.Pt, Checks: g.Checks}, nil
}

func writeBaseCache(path, key string, b *Base) error {
	g := baseGob{Key: key, IDs: b.T.IDs, Order: b.T.order, Cols: b.T.cols, Text: b.T.text, Geom: b.Geom, Pt: b.Pt, Checks: b.Checks}
	f, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	w := bufio.NewWriter(f)
	err = errors.Join(gob.NewEncoder(w).Encode(g), w.Flush(), f.Close())
	if err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}
