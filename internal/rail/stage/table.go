package stage

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
)

// Table holds the headline pairs of every buildable set of projects at knot years, so
// a schedule can be scored without the network model. Between knots pairs are
// interpolated linearly (residents grow linearly on the census trend, so this is
// nearly exact).
type Table struct {
	Fingerprint string             `json:"fingerprint"` // of the inputs that decide pairs
	Projects    []string           `json:"projects"`    // bit i of a mask
	Knots       []int              `json:"knot_years"`  // the first is the census base year: no growth
	Unit        float64            `json:"unit"`        // pairs per stored integer
	Headline    float64            `json:"headline_min"`
	Today       []int64            `json:"today"` // today's network, kept as is
	Sets        map[string][]int64 `json:"sets"`  // mask (decimal) -> pairs at each knot
	Total       int                `json:"total"` // buildable sets; the table is complete when Sets has them all
	// NoGrowth scores every year with the base year's residents and jobs.
	NoGrowth bool `json:"-"`
	sets     map[uint32][]int64
}

// Masks lists every set of projects that respects prerequisites (after[i] are the
// projects i needs).
func Masks(after [][]int) []uint32 {
	n := len(after)
	var out []uint32
	for m := uint32(0); m < 1<<n; m++ {
		ok := true
		for i := 0; i < n && ok; i++ {
			if m&(1<<i) == 0 {
				continue
			}
			for _, a := range after[i] {
				if m&(1<<a) == 0 {
					ok = false
				}
			}
		}
		if ok {
			out = append(out, m)
		}
	}
	return out
}

// After is each project's prerequisites by index.
func (pl *Planner) After() [][]int { return pl.after }

func (t *Table) index() error {
	t.sets = make(map[uint32][]int64, len(t.Sets))
	for k, v := range t.Sets {
		m, err := strconv.ParseUint(k, 10, 32)
		if err != nil {
			return fmt.Errorf("staging table: bad set %q", k)
		}
		if len(v) != len(t.Knots) {
			return fmt.Errorf("staging table: set %s has %d values for %d knots", k, len(v), len(t.Knots))
		}
		t.sets[uint32(m)] = v
	}
	return nil
}

// Put stores one set's pairs at each knot.
func (t *Table) Put(mask uint32, pairs []float64) {
	v := make([]int64, len(pairs))
	for i, p := range pairs {
		v[i] = int64(p/t.Unit + 0.5)
	}
	if t.Sets == nil {
		t.Sets = map[string][]int64{}
	}
	t.Sets[strconv.FormatUint(uint64(mask), 10)] = v
	if t.sets != nil {
		t.sets[mask] = v
	}
}

// Has says whether a set is stored.
func (t *Table) Has(mask uint32) bool {
	_, ok := t.Sets[strconv.FormatUint(uint64(mask), 10)]
	return ok
}

// Complete says whether every buildable set is stored.
func (t *Table) Complete() bool { return t.Total > 0 && len(t.Sets) >= t.Total }

func (t *Table) at(v []int64, year int) float64 {
	if t.NoGrowth || len(t.Knots) == 1 {
		return float64(v[0]) * t.Unit
	}
	k := len(t.Knots) - 2
	for i := 0; i+1 < len(t.Knots); i++ {
		if year <= t.Knots[i+1] {
			k = i
			break
		}
	}
	f := float64(year-t.Knots[k]) / float64(t.Knots[k+1]-t.Knots[k])
	return (float64(v[k]) + f*float64(v[k+1]-v[k])) * t.Unit
}

func (t *Table) Pairs(mask uint32, year int) (float64, error) {
	if t.sets == nil {
		if err := t.index(); err != nil {
			return 0, err
		}
	}
	v, ok := t.sets[mask]
	if !ok {
		return 0, fmt.Errorf("staging table: no entry for set %b (run: loopy rail table)", mask)
	}
	return t.at(v, year), nil
}

// TodayPairs is today's network kept as is, in a year.
func (t *Table) TodayPairs(year int) float64 {
	if len(t.Today) != len(t.Knots) {
		return 0
	}
	return t.at(t.Today, year)
}

func ReadTable(path string) (*Table, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return ParseTable(b)
}

func ParseTable(b []byte) (*Table, error) {
	t := &Table{}
	if err := json.Unmarshal(b, t); err != nil {
		return nil, fmt.Errorf("staging table: %w", err)
	}
	return t, t.index()
}

// Write saves the table (via a temporary file, so an interrupted save keeps the old).
func (t *Table) Write(path string) error {
	b, err := json.Marshal(t)
	if err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}
