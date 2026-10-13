package layer

import (
	"os"
	"path/filepath"
	"testing"
)

// Rebuilding federal placement: LODES's federal jobs leave every block in the county,
// OPM's county total arrives at the sites (known headcounts first, the rest by floor
// area), Defense sites are skipped, and the ledger still reconciles.
func TestReplaceFederalPlacement(t *testing.T) {
	ids := []string{"110010001001000", "110010001001001", "110010001001002"}
	b := &Base{T: NewTable(ids), Geom: map[string]Polygon{}, Pt: map[string][2]float64{}}
	for i, id := range ids {
		b.Geom[id] = Polygon{square(float64(i), 0, 1, true)}
		b.Pt[id] = [2]float64{float64(i) + 0.5, 0.5}
		b.T.Text("CORRECTED")[i] = "1"
	}
	copy(b.T.Col(colJobs), []float64{500, 300, 50})
	copy(b.T.Col(colJobsFed), []float64{400, 0, 0}) // LODES piles federal jobs on block 0

	dir := t.TempDir()
	cfg := &Config{Vintage: "2020", StudyCounties: []string{"11001"}}
	os.WriteFile(filepath.Join(dir, "federal_campuses.csv"), []byte(
		"site_name,agency,lat,lon,location_source,sq_ft,known_headcount,headcount_source,confidence\n"+
			"Agency HQ,Commerce,0.5,1.5,,,120,annual report,high\n"+
			"Annex,Commerce,0.5,2.5,,100000,,,med\n"+
			"Base,Department of Defense,0.5,0.5,,,9999,x,high\n"), 0o644)
	r := &Run{Cfg: cfg, Inputs: dir, Logf: t.Logf}
	st := r.newStage(b)
	opm := &opmTotals{Month: "202301", ByCounty: map[string]map[string]float64{"11001": {"CM": 500}}}
	if err := r.replaceFederal(st, opm); err != nil {
		t.Fatal(err)
	}
	fed := st.t.Col(colJobsFed)
	if fed[0] != 0 || fed[1] != 120 || fed[2] != 380 {
		t.Errorf("federal jobs by block %v, want [0 120 380]", fed)
	}
	if st.t.Sum(colJobsFed) != 500 {
		t.Errorf("county federal total %g, want OPM's 500", st.t.Sum(colJobsFed))
	}
	if got := st.t.Get(ids[0], colJobs); got != 100 {
		t.Errorf("block 0 keeps %g jobs, want its 100 non-federal", got)
	}
	if st.t.Get(ids[1], "JOBS_FIXED") != 120 || st.t.Get(ids[2], "JOBS_FIXED") != 0 {
		t.Error("only known headcounts should be fixed")
	}
	if err := st.ledgered(); err != nil {
		t.Error(err)
	}
}

func TestNormNameIgnoresCaseAndPunctuation(t *testing.T) {
	for _, c := range [][2]string{
		{"St. Elizabeth's Campus West", "st elizabeths campus west"},
		{"Joint Base Anacostia-Bolling", "joint base anacostia bolling"},
		{"FORT  Belvoir", "fort belvoir"},
	} {
		if got := normName(c[0]); got != c[1] {
			t.Errorf("normName(%q) = %q, want %q", c[0], got, c[1])
		}
	}
	if normName("National Institutes of Health") == normName("National Institutes of Health Animal Center") {
		t.Error("exact names must not match a longer name")
	}
}
