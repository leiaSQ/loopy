package layer

import (
	"fmt"
	"strings"
)

// stage is the state the correction phases (4-7) share: the working table, the
// ledger every change goes through, the point-in-block index, and the run report.
type stage struct {
	b   *Base
	raw *Table // the base table as built, for reconciliation
	t   *Table
	l   *Ledger
	ix  *blockIndex
	md  strings.Builder

	split   []splitPoint // Phase 6: building shares of large blocks
	jobsAdj []float64    // JOBS after Phases 4-6, before control to COG
	taz     []string     // Phase 7: each block's TAZ
	opm     *opmTotals   // Phase 5, for the QA report
	fp      *footprints  // OSM buildings, for naming places in reports
}

func (r *Run) newStage(b *Base) *stage {
	st := &stage{b: b, raw: b.T, t: b.T.Clone(), l: &Ledger{RunID: r.id}, ix: b.index()}
	// Columns the corrections add start at zero in raw too, so reconciliation covers
	// them like any other.
	for _, c := range addedCols(r.Cfg) {
		st.raw.Col(c)
		st.t.Col(c)
	}
	return st
}

// addedCols are the ledgered columns that do not exist in the raw data.
func addedCols(c *Config) []string {
	out := []string{"JOBS_FIXED", "JOBS_MILITARY", "JOBS_NONUI"}
	for _, k := range sortedKeys(c.Education.GradeBands) {
		out = append(out, "ENR_"+k)
	}
	return append(out, "ENR_PRIVATE", "ENR_HIED_COMMUTE")
}

func (st *stage) section(title string) { fmt.Fprintf(&st.md, "\n## %s\n\n", title) }
func (st *stage) note(s string)        { fmt.Fprintf(&st.md, "- %s\n", s) }

// fixed marks jobs placed from a user input as fixed: Phase 7 controls only the rest
// (the flexible, LODES-placed jobs) to the COG totals.
func (st *stage) fixed(shares map[string]float64, e Entry) error {
	e.Field = "JOBS_FIXED"
	for _, b := range sortedKeys(shares) {
		e.Block, e.Delta = b, shares[b]
		if err := st.l.Adjust(st.t, e); err != nil {
			return err
		}
	}
	return nil
}
