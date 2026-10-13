package layer

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
)

// Phase 8 writes the final layer; Phase 9 checks it and writes the QA report.

// FinalCSV is where the final block table lands; loopy loop and map read it.
func (d Dirs) FinalCSV() string     { return filepath.Join(d.Processed(), "blocks_final.csv") }
func (d Dirs) PointsCSV() string    { return filepath.Join(d.Processed(), "allocation_points.csv") }
func (d Dirs) FinalGPKG() string    { return filepath.Join(d.Processed(), "blocks_final.gpkg") }
func (d Dirs) PointsGPKG() string   { return filepath.Join(d.Processed(), "allocation_points.gpkg") }
func (d Dirs) RunReport() string    { return filepath.Join(d.Root, "outputs", "run_report.md") }
func (d Dirs) QAReport() string     { return filepath.Join(d.QA(), "QA_REPORT.md") }
func (d Dirs) Comparison() string   { return filepath.Join(d.QA(), "served_before_after.csv") }
func (d Dirs) ComparisonMD() string { return filepath.Join(d.QA(), "served_before_after.md") }

// ledgered checks the invariants every run must keep: final = raw + Σ ledger, moves
// net to zero, and no ledgered value below zero.
func (st *stage) ledgered() error {
	if err := Reconcile(st.raw, st.t, st.l.Entries); err != nil {
		return err
	}
	if err := Conservation(st.l.Entries); err != nil {
		return err
	}
	fields := map[string]bool{}
	for _, e := range st.l.Entries {
		fields[e.Field] = true
	}
	for f := range fields {
		for i, v := range st.t.Col(f) {
			if v < -1e-9 {
				return fmt.Errorf("%s %s is %g", st.t.IDs[i], f, v)
			}
		}
	}
	return nil
}

// finalTable is the published schema, one row per block.
func (r *Run) finalTable(st *stage) (*Table, error) {
	c := r.Cfg
	t := st.t
	out := NewTable(t.IDs)
	copy(out.Text("COUNTY"), t.Text("COUNTY"))
	copy(out.Text("CORRECTED"), t.Text("CORRECTED"))
	copy(out.Text("TAZ"), st.taz)
	set := func(name string, f func(i int) float64) {
		col := out.Col(name)
		for i := range col {
			col[i] = f(i)
		}
	}
	src := func(name string) func(int) float64 { return func(i int) float64 { return t.Col(name)[i] } }
	set("POP", src(colPop))
	set("POP_GQ_INST", src("GQ_INST"))
	set("POP_GQ_NONINST", src("GQ_NONINST"))
	set("HU", src("HU"))
	set("JOBS_LODES_RAW", func(i int) float64 { return st.raw.Col(colJobs)[i] })
	set("JOBS_ADJ", func(i int) float64 { return st.jobsAdj[i] })
	set("JOBS_FIXED", src("JOBS_FIXED"))
	set("JOBS_FLEX_RAKED", func(i int) float64 { return t.Col(colJobs)[i] - t.Col("JOBS_FIXED")[i] })
	set("JOBS", src(colJobs))
	if c.Presence.Enabled {
		set("JOBS_PRESENT", func(i int) float64 {
			all := st.raw.Col("JT00_C000")[i]
			if all <= 0 {
				return t.Col(colJobs)[i]
			}
			var f float64
			for k := 1; k <= 20; k++ {
				col := fmt.Sprintf("CNS%02d", k)
				w := 1.0
				if v, ok := c.Presence.Factors[col]; ok {
					w = v
				}
				f += st.raw.Col("JT00_" + col)[i] / all * w
			}
			return t.Col(colJobs)[i] * f
		})
	}
	set("JOBS_FED", src(colJobsFed))
	set("JOBS_SLGOV", src(colJobsSLGov))
	set("JOBS_MILITARY", src("JOBS_MILITARY"))
	set("JOBS_NONUI", src("JOBS_NONUI"))
	var enr []string
	for _, k := range sortedKeys(c.Education.GradeBands) {
		enr = append(enr, "ENR_"+k)
	}
	enr = append(enr, "ENR_PRIVATE", "ENR_HIED_COMMUTE")
	for _, e := range enr {
		set(e, src(e))
	}
	set("STUDENTS", func(i int) float64 {
		var s float64
		for _, e := range enr {
			s += t.Col(e)[i]
		}
		return s
	})
	for k := range c.Weights {
		if !out.Has(k) {
			return nil, fmt.Errorf("people_served_weights: %q is not a final column", k)
		}
	}
	set("PEOPLE_SERVED", func(i int) float64 {
		var s float64
		for k, w := range c.Weights {
			s += w * out.Col(k)[i]
		}
		return s
	})
	n := map[string]float64{}
	for _, e := range st.l.Entries {
		n[e.Block]++
	}
	set("n_ledger_adjustments", func(i int) float64 { return n[t.IDs[i]] })
	return out, nil
}

func (r *Run) final(st *stage) error {
	st.section("8 Final layer")
	if err := st.ledgered(); err != nil {
		return fmt.Errorf("the ledger does not reconcile, so nothing is written: %w", err)
	}
	out, err := r.finalTable(st)
	if err != nil {
		return err
	}
	if err := writeTableCSV(r.dirs.FinalCSV(), out); err != nil {
		return err
	}
	if err := writeBlocksGPKG(r.dirs.FinalGPKG(), "blocks_final", "Corrected residents, jobs and students per 2020 block", st.b, out); err != nil {
		return err
	}
	st.note(fmt.Sprintf("%s and %s: %d blocks; POP %.0f, JOBS %.0f, STUDENTS %.0f.", r.dirs.FinalCSV(), r.dirs.FinalGPKG(), len(out.IDs), out.Sum("POP"), out.Sum("JOBS"), out.Sum("STUDENTS")))

	// Allocation points for split blocks, at the final values.
	var rows [][]string
	type pt struct {
		p         splitPoint
		pop, jobs float64
	}
	var pts []pt
	sums := map[string][2]float64{}
	for _, p := range st.split {
		pop, jobs := out.Get(p.Block, "POP")*p.PopW, out.Get(p.Block, "JOBS")*p.JobW
		pts = append(pts, pt{p, pop, jobs})
		s := sums[p.Block]
		sums[p.Block] = [2]float64{s[0] + pop, s[1] + jobs}
		rows = append(rows, []string{p.Block, p.Building, strconv.FormatFloat(p.Lon, 'f', 6, 64), strconv.FormatFloat(p.Lat, 'f', 6, 64),
			strconv.FormatFloat(p.PopW, 'g', 8, 64), strconv.FormatFloat(p.JobW, 'g', 8, 64), fmt.Sprintf("%.3f", pop), fmt.Sprintf("%.3f", jobs)})
	}
	for b, s := range sums {
		// Each split block's points must carry its totals, or none of a kind when the
		// block has no building of that kind (then the block point keeps it).
		for k, col := range []string{"POP", "JOBS"} {
			if v := out.Get(b, col); s[k] > 0 && math.Abs(s[k]-v) > 1e-6*math.Max(v, 1) {
				return fmt.Errorf("allocation points of block %s carry %s %g, the block %g", b, col, s[k], v)
			}
		}
	}
	if err := writeCSV(r.dirs.PointsCSV(), []string{"block_geoid", "building", "lon", "lat", "pop_weight", "jobs_weight", "POP", "JOBS"}, rows); err != nil {
		return err
	}
	g, err := CreateGPKG(r.dirs.PointsGPKG())
	if err != nil {
		return err
	}
	err = g.Layer("allocation_points", "Building points sharing out large blocks", "POINT",
		[]Field{{"block_geoid", "TEXT"}, {"building", "TEXT"}, {"POP", "REAL"}, {"JOBS", "REAL"}},
		func(yield func(Geometry, []any) bool) error {
			for _, x := range pts {
				if !yield(Point{x.p.Lon, x.p.Lat}, []any{x.p.Block, x.p.Building, x.pop, x.jobs}) {
					return nil
				}
			}
			return nil
		})
	if err != nil {
		g.db.Close()
		return err
	}
	if err := g.Close(); err != nil {
		return err
	}
	st.note(fmt.Sprintf("%s: %d points in %d split blocks. loopy loop and map count those blocks point by point.", r.dirs.PointsCSV(), len(pts), len(sums)))
	return nil
}

func writeTableCSV(path string, t *Table) error {
	text := t.TextColumns()
	cols := t.Columns()
	hdr := append(append([]string{"block_geoid"}, text...), cols...)
	rows := make([][]string, len(t.IDs))
	for i, id := range t.IDs {
		row := make([]string, 0, len(hdr))
		row = append(row, id)
		for _, c := range text {
			row = append(row, t.Text(c)[i])
		}
		for _, c := range cols {
			row = append(row, strconv.FormatFloat(t.Col(c)[i], 'f', -1, 64))
		}
		rows[i] = row
	}
	return writeCSV(path, hdr, rows)
}

// ---------------------------------------------------------------------- phase 9

func (r *Run) qa(st *stage, opm *opmTotals) error {
	c := r.Cfg
	t := st.t
	var md strings.Builder
	fmt.Fprintf(&md, "# QA report\n\nRun %s, config `%s` (vintage %s, %s %d, target year %d).\n\n## Checks\n\n", r.id, c.Path(), c.Vintage, c.LODES.Version, c.LODES.Year, c.TargetYear)
	check := func(name string, err error) {
		if err != nil {
			fmt.Fprintf(&md, "- FAIL %s: %v\n", name, err)
		} else {
			fmt.Fprintf(&md, "- pass: %s\n", name)
		}
	}
	check("ledger reconciles (final = raw + sum of ledger deltas, every block and field)", Reconcile(st.raw, st.t, st.l.Entries))
	check("every reallocation nets to zero", Conservation(st.l.Entries))
	check("no negative values in ledgered fields", st.ledgered())
	seen := map[string]bool{}
	var dup error
	for _, id := range t.IDs {
		if seen[id] {
			dup = fmt.Errorf("duplicate block %s", id)
		}
		seen[id] = true
	}
	check("block ids unique", dup)
	var over error
	for i, id := range t.IDs {
		if sum := t.Col(colJobsFed)[i] + t.Col(colJobsSLGov)[i] + t.Col("JOBS_MILITARY")[i] + t.Col("JOBS_NONUI")[i]; sum > t.Col(colJobs)[i]+0.5 {
			over = fmt.Errorf("block %s: federal + state/local + military + non-UI jobs %.1f exceed JOBS %.1f", id, sum, t.Col(colJobs)[i])
			break
		}
	}
	check("job components never exceed total JOBS", over)
	written, err := readRows(r.dirs.Ledger(), ledgerHeader)
	if err == nil && len(written) != len(st.l.Entries) {
		err = fmt.Errorf("written ledger has %d rows, the run %d", len(written), len(st.l.Entries))
	}
	check("written ledger matches the run", err)
	md.WriteString("- CRS: geometry stored in EPSG:4326 (lon/lat); areas and distances computed in UTM zone 18N (EPSG:32618, metres), which differs from NAD83 / UTM 18N (EPSG:26918) by under 2 m.\n")

	// Ledger summary.
	md.WriteString("\n## Ledger by phase and field\n\n| phase | field | rows | net change | moved |\n|---|---|---|---|---|\n")
	type k struct{ phase, field string }
	type v struct{ n, net, moved float64 }
	agg := map[k]*v{}
	for _, e := range st.l.Entries {
		x := agg[k{e.Phase, e.Field}]
		if x == nil {
			x = &v{}
			agg[k{e.Phase, e.Field}] = x
		}
		x.n++
		x.net += e.Delta
		if strings.HasPrefix(e.Reason, MovePrefix) && e.Delta > 0 {
			x.moved += e.Delta
		}
	}
	var keys []k
	for x := range agg {
		keys = append(keys, x)
	}
	sort.Slice(keys, func(a, b int) bool {
		if keys[a].phase != keys[b].phase {
			return keys[a].phase < keys[b].phase
		}
		return keys[a].field < keys[b].field
	})
	for _, x := range keys {
		a := agg[x]
		fmt.Fprintf(&md, "| %s | %s | %.0f | %+.0f | %.0f |\n", x.phase, x.field, a.n, a.net, a.moved)
	}

	// County totals.
	md.WriteString("\n## County totals\n\n| county | LODES JT00 | adjusted (4-6) | final JOBS | LODES JT04 | final JOBS_FED | OPM located | POP | STUDENTS |\n|---|---|---|---|---|---|---|---|---|\n")
	for _, cty := range append(append([]string{}, c.StudyCounties...), "edge") {
		var raw, adj, fin, jt04, fed, pop, stud float64
		for i, id := range t.IDs {
			in := id[:5] == cty || (cty == "edge" && t.Text("CORRECTED")[i] == "0")
			if !in {
				continue
			}
			raw += st.raw.Col("JT00_C000")[i]
			adj += st.jobsAdj[i]
			fin += t.Col(colJobs)[i]
			jt04 += st.raw.Col("JT04_C000")[i]
			fed += t.Col(colJobsFed)[i]
			pop += t.Col(colPop)[i]
			for _, e := range addedCols(c) {
				if strings.HasPrefix(e, "ENR_") {
					stud += t.Col(e)[i]
				}
			}
		}
		o := "-"
		if opm != nil && cty != "edge" {
			o = fmt.Sprintf("%.0f", opm.county(cty))
		}
		fmt.Fprintf(&md, "| %s | %.0f | %.0f | %.0f | %.0f | %.0f | %s | %.0f | %.0f |\n", cty, raw, adj, fin, jt04, fed, o, pop, stud)
	}
	md.WriteString("\nCOG targets per county are in the run report's Phase 7 section.\n")

	// Validation employers.
	md.WriteString("\n## Spot checks against known employers\n\n")
	vrows, err := c.ReadInput(r.Inputs, "validation_employers.csv")
	if err != nil {
		return err
	}
	if len(vrows) == 0 {
		md.WriteString("validation_employers.csv has no rows yet.\n")
	} else {
		md.WriteString("| employer | known | final JOBS within radius | ratio |\n|---|---|---|---|\n")
		for _, row := range vrows {
			lat, ok1, _ := row.Num("lat")
			lon, ok2, _ := row.Num("lon")
			rad, ok3, _ := row.Num("radius_m")
			known, ok4, _ := row.Num("known_headcount")
			if !ok1 || !ok2 || !ok3 || !ok4 {
				fmt.Fprintf(&md, "| %s | (incomplete row) | | |\n", row["employer_name"])
				continue
			}
			var jobs float64
			for i, id := range t.IDs {
				if dist(st.b.Pt[id], [2]float64{lon, lat}) <= rad {
					jobs += t.Col(colJobs)[i]
				}
			}
			fmt.Fprintf(&md, "| %s | %.0f | %.0f | %.2f |\n", row["employer_name"], known, jobs, jobs/math.Max(known, 1))
		}
	}

	// Low-confidence inputs.
	md.WriteString("\n## Low-confidence inputs, for follow-up\n\n")
	var low []string
	for _, in := range Inputs {
		rows, err := readRows(c.InputPath(r.Inputs, in), nil)
		if err != nil {
			continue
		}
		for _, row := range rows {
			if row["confidence"] == "low" {
				low = append(low, fmt.Sprintf("%s line %s: %s", in.Name, row["_line"], firstNonEmpty(row["site_name"], row["installation"], row["employer_name"], row["block_geoid"], row["campus_name"], row["taz"])))
			}
		}
	}
	var lowLedger int
	for _, e := range st.l.Entries {
		if e.Confidence == "low" {
			lowLedger++
		}
	}
	if len(low) == 0 {
		md.WriteString("No input row is marked low confidence.\n")
	}
	for _, l := range low {
		fmt.Fprintf(&md, "- %s\n", l)
	}
	fmt.Fprintf(&md, "\n%d ledger rows carry low confidence.\n", lowLedger)

	md.WriteString(`
## Known limitations

- Noise: 2020 block population carries differential-privacy noise, and LODES block job counts carry noise infusion; both are least reliable for small blocks. Sums over many blocks (a walkshed) are much better than any one block.
- Data years: LODES is ` + strconv.Itoa(c.LODES.Year) + `, block population 2020, enrollment CCD ` + strconv.Itoa(c.Education.CCDYear) + ` and IPEDS ` + strconv.Itoa(c.Education.IPEDSYear) + `; COG control interpolates to ` + strconv.Itoa(c.TargetYear) + `. Building footprints are today's OpenStreetMap, so buildings built since the LODES year can make a block look occupied.
- Federal coverage: OPM reports no duty station for Defense civilians and omits intelligence agencies, the courts, the White House Office and the Postal Service; those enter only through excluded_federal.csv headcounts. Federal placement is LODES's unless replace_lodes_placement is true.
- Enrollment is where students study, counted at the school's block; it is a separate column and never added to POP. ENR_HIED_COMMUTE subtracts dorm capacity (dorm residents are already in Census group-quarters population) and exclusively-online students. Private enrollment is unweighted PSS counts.
- Footprints: buildings are placed by centroid, so a large building spanning blocks counts on one. Floor area is footprint x building:levels, one storey where OSM has no levels (most suburban buildings), which flattens differences between towers and low buildings.
- TAZ assignment samples a 6x6 grid per block rather than intersecting polygons.
- People-served weights are the config's placeholders until chosen deliberately.
`)
	return os.WriteFile(r.dirs.QAReport(), []byte(md.String()), 0o644)
}
