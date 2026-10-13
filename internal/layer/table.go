package layer

import (
	"fmt"
	"slices"
	"sort"
)

// Table is the block-level working table: one row per block GEOID, named float columns.
// Counts are whole numbers until raking (Phase 7) scales them. Stages change values only
// through a Ledger, which is what makes the final table reconcilable against raw.
type Table struct {
	IDs   []string // sorted block GEOIDs
	index map[string]int
	cols  map[string][]float64
	order []string
	// Text columns (county, TAZ, flags) are not ledgered.
	text map[string][]string
}

func NewTable(ids []string) *Table {
	ids = slices.Clone(ids)
	sort.Strings(ids)
	ids = slices.Compact(ids)
	t := &Table{IDs: ids, index: make(map[string]int, len(ids)), cols: map[string][]float64{}, text: map[string][]string{}}
	for i, id := range ids {
		t.index[id] = i
	}
	return t
}

// Row is the row index of a GEOID.
func (t *Table) Row(id string) (int, bool) {
	i, ok := t.index[id]
	return i, ok
}

// Col returns a column, creating it zero-filled the first time.
func (t *Table) Col(name string) []float64 {
	c, ok := t.cols[name]
	if !ok {
		c = make([]float64, len(t.IDs))
		t.cols[name] = c
		t.order = append(t.order, name)
	}
	return c
}

func (t *Table) Has(name string) bool { _, ok := t.cols[name]; return ok }

func (t *Table) Get(id, col string) float64 {
	i, ok := t.index[id]
	if !ok || !t.Has(col) {
		return 0
	}
	return t.cols[col][i]
}

// Columns lists numeric columns in creation order.
func (t *Table) Columns() []string { return slices.Clone(t.order) }

// Text returns a string column, creating it the first time.
func (t *Table) Text(name string) []string {
	c, ok := t.text[name]
	if !ok {
		c = make([]string, len(t.IDs))
		t.text[name] = c
	}
	return c
}

func (t *Table) TextColumns() []string {
	out := make([]string, 0, len(t.text))
	for k := range t.text {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// Sum is a column total.
func (t *Table) Sum(col string) float64 {
	var s float64
	for _, v := range t.cols[col] {
		s += v
	}
	return s
}

// Clone copies the table deeply, so a stage can keep its input for comparison.
func (t *Table) Clone() *Table {
	c := &Table{IDs: t.IDs, index: t.index, cols: map[string][]float64{}, order: slices.Clone(t.order), text: map[string][]string{}}
	for k, v := range t.cols {
		c.cols[k] = slices.Clone(v)
	}
	for k, v := range t.text {
		c.text[k] = slices.Clone(v)
	}
	return c
}

// check is a guard for programming errors in stage code: an unknown block id.
func (t *Table) mustRow(id string) (int, error) {
	i, ok := t.index[id]
	if !ok {
		return 0, fmt.Errorf("block %q is not in the table", id)
	}
	return i, nil
}
