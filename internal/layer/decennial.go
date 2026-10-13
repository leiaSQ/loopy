package layer

import (
	"archive/zip"
	"bufio"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

// plLayout says where each configured variable sits: segment number (1-based) and the
// field index within that segment's records.
type plLayout struct {
	pos    map[string][2]int // output column -> {segment, field}
	fields []int             // expected field count per segment, for checking each record
}

// plLayout counts table sizes from the dataset's variables.json. Within a group the
// cells are numbered P5_001N, P5_002N, ... and the summary file stores them in that
// order after the segment's identifier fields. Annotation variables (…NA) are API-only.
func (c *Config) plLayout(variablesJSON string) (*plLayout, error) {
	b, err := os.ReadFile(variablesJSON)
	if err != nil {
		return nil, err
	}
	var v struct {
		Variables map[string]struct {
			Group string `json:"group"`
		} `json:"variables"`
	}
	if err := json.Unmarshal(b, &v); err != nil {
		return nil, fmt.Errorf("%s: %w", variablesJSON, err)
	}
	groups := map[string][]string{}
	for name, x := range v.Variables {
		if x.Group != "" && x.Group != "N/A" && strings.HasSuffix(name, "N") && strings.HasPrefix(name, x.Group+"_") {
			groups[x.Group] = append(groups[x.Group], name)
		}
	}
	d := c.Decennial
	l := &plLayout{pos: map[string][2]int{}}
	where := map[string][2]int{}
	for si, seg := range d.Segments {
		f := d.SegmentHeader
		for _, g := range seg {
			names := groups[g]
			if len(names) == 0 {
				return nil, fmt.Errorf("%s: no group %s (decennial.segments names it)", variablesJSON, g)
			}
			slices.Sort(names)
			for _, n := range names {
				where[n] = [2]int{si + 1, f}
				f++
			}
		}
		l.fields = append(l.fields, f)
	}
	var missing []string
	for col, name := range d.Vars {
		p, ok := where[name]
		if !ok {
			missing = append(missing, fmt.Sprintf("%s=%s", col, name))
			continue
		}
		l.pos[col] = p
	}
	if len(missing) > 0 {
		slices.Sort(missing)
		return nil, fmt.Errorf("decennial.vars: %v are not in the segments' groups per %s", missing, variablesJSON)
	}
	return l, nil
}

// readPL returns, for every block in the state's summary file, the configured variables
// keyed by 15-digit block GEOID. Every record's field count is checked against the
// layout, so a shifted table cannot be read silently.
func (c *Config) readPL(zipPath string, s State, l *plLayout) (map[string][]float64, []string, error) {
	zr, err := zip.OpenReader(zipPath)
	if err != nil {
		return nil, nil, err
	}
	defer zr.Close()
	open := func(name string) (*bufio.Scanner, func(), error) {
		for _, f := range zr.File {
			if f.Name == name {
				rc, err := f.Open()
				if err != nil {
					return nil, nil, err
				}
				sc := bufio.NewScanner(rc)
				sc.Buffer(make([]byte, 1<<20), 1<<24)
				return sc, func() { rc.Close() }, nil
			}
		}
		return nil, nil, fmt.Errorf("%s: no %s", zipPath, name)
	}

	// Geo header: LOGRECNO of each block.
	g := c.Decennial.GeoFields
	sc, done, err := open(s.Abbr + "geo" + c.Vintage + ".pl")
	if err != nil {
		return nil, nil, err
	}
	blockOf := map[string]string{}
	for sc.Scan() {
		f := strings.Split(sc.Text(), "|")
		if len(f) <= max(g.Sumlev, g.Logrecno, g.Geocode) {
			done()
			return nil, nil, fmt.Errorf("%s geo header: %d fields, geo_fields wants more", zipPath, len(f))
		}
		if f[g.Sumlev] != c.Decennial.BlockSumlev {
			continue
		}
		id := f[g.Geocode]
		if len(id) != 15 || !strings.HasPrefix(id, s.FIPS) {
			done()
			return nil, nil, fmt.Errorf("%s geo header: block GEOCODE %q is not a 15-digit id in state %s; check geo_fields", zipPath, id, s.FIPS)
		}
		blockOf[f[g.Logrecno]] = id
	}
	done()
	if err := sc.Err(); err != nil {
		return nil, nil, err
	}
	if len(blockOf) == 0 {
		return nil, nil, fmt.Errorf("%s: no records with SUMLEV %s", zipPath, c.Decennial.BlockSumlev)
	}

	cols := slices.Sorted(maps.Keys(l.pos))
	out := make(map[string][]float64, len(blockOf))
	for _, id := range blockOf {
		out[id] = make([]float64, len(cols))
	}
	for seg := 1; seg <= len(c.Decennial.Segments); seg++ {
		var want []int // column indexes read from this segment
		for i, col := range cols {
			if l.pos[col][0] == seg {
				want = append(want, i)
			}
		}
		if len(want) == 0 {
			continue
		}
		sc, done, err := open(fmt.Sprintf("%s%05d%s.pl", s.Abbr, seg, c.Vintage))
		if err != nil {
			return nil, nil, err
		}
		logCol := c.Decennial.SegmentHeader - 1 // LOGRECNO is the last identifier field
		for sc.Scan() {
			f := strings.Split(sc.Text(), "|")
			if len(f) != l.fields[seg-1] {
				done()
				return nil, nil, fmt.Errorf("%s segment %d: %d fields, the layout expects %d; the tables differ from decennial.segments",
					zipPath, seg, len(f), l.fields[seg-1])
			}
			id, ok := blockOf[f[logCol]]
			if !ok {
				continue
			}
			row := out[id]
			for _, i := range want {
				v, err := strconv.ParseFloat(f[l.pos[cols[i]][1]], 64)
				if err != nil {
					done()
					return nil, nil, fmt.Errorf("%s segment %d, block %s, %s: %w", zipPath, seg, id, cols[i], err)
				}
				row[i] = v
			}
		}
		done()
		if err := sc.Err(); err != nil {
			return nil, nil, err
		}
	}
	return out, cols, nil
}
