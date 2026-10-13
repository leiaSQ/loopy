package layer

import (
	"os"
	"path/filepath"
	"testing"
)

// The PL 94-171 reader, on the real DC file: 689,545 residents, and the group-quarters
// cells add up. Runs only after loopy fetch layer, since the files are not committed.
func TestDCSummaryFileMatches2020Count(t *testing.T) {
	c, err := LoadConfig("../../layer.json")
	if err != nil {
		t.Fatal(err)
	}
	d := c.Dirs("../../data")
	zp := filepath.Join(d.Raw("decennial"), "dc"+c.Vintage+".pl.zip")
	vars := filepath.Join(d.Raw("decennial"), "variables.json")
	if _, err := os.Stat(zp); err != nil {
		t.Skip("no PL file; run loopy fetch layer")
	}
	l, err := c.plLayout(vars)
	if err != nil {
		t.Fatal(err)
	}
	var dc State
	for _, s := range c.States {
		if s.FIPS == "11" {
			dc = s
		}
	}
	rows, cols, err := c.readPL(zp, dc, l)
	if err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, c := range cols {
		at[c] = i
	}
	var pop, gq, inst, noninst float64
	for _, r := range rows {
		pop += r[at["POP_PL"]]
		gq += r[at["GQ_TOTAL"]]
		inst += r[at["GQ_INST"]]
		noninst += r[at["GQ_NONINST"]]
	}
	if len(rows) != 6012 || pop != 689545 {
		t.Errorf("%d blocks, %.0f residents; want 6012 and 689545", len(rows), pop)
	}
	// DC's 2020 group-quarters population (state-level P5_001N).
	if gq != 40682 || inst+noninst != gq {
		t.Errorf("GQ %.0f (inst %.0f + noninst %.0f); want 40682", gq, inst, noninst)
	}
}
