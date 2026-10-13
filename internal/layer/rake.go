package layer

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
)

// Phase 7: control to the COG Cooperative Forecast. Jobs placed from user inputs
// (JOBS_FIXED) are kept; the rest, LODES-placed, are scaled per TAZ so each TAZ meets
// COG's employment interpolated to target_year. TAZs where that takes an implausible
// factor are flagged and, unless taz_overrides.csv says otherwise, left unscaled.

type taz struct {
	ID, County string
	Geom       Polygon
	Emp, Pop   float64 // interpolated to target_year
}

func (r *Run) loadTAZ(ctx context.Context) ([]*taz, string, error) {
	files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "cog_taz")))
	if len(files) != 1 {
		return nil, "", fmt.Errorf("want exactly one COG file in raw/manual/cog_taz, have %d", len(files))
	}
	gj, err := r.ogrConvert(ctx, files[0], "cog_taz.geojson", "GeoJSON", "-t_srs", "EPSG:4326", "-lco", "COORDINATE_PRECISION=6")
	if err != nil {
		return nil, "", err
	}
	b, err := os.ReadFile(gj)
	if err != nil {
		return nil, "", err
	}
	var fc struct {
		Features []struct {
			Properties map[string]any `json:"properties"`
			Geometry   struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return nil, "", fmt.Errorf("%s: %w", gj, err)
	}
	if len(fc.Features) == 0 {
		return nil, "", fmt.Errorf("%s: no features", gj)
	}
	cols := r.Cfg.Raking.COGCols
	years, err := forecastYears(fc.Features[0].Properties, cols["emp"])
	if err != nil {
		return nil, "", err
	}
	lo, hi, w := bracket(years, r.Cfg.TargetYear)
	how := fmt.Sprintf("COG Round %s, %s interpolated between %d and %d (weight %.2f on %d)", r.Cfg.Raking.COGRound, strings.ReplaceAll(cols["emp"], "{year}", ""), lo, hi, w, hi)
	field := func(tmpl string, y int) string { return strings.ReplaceAll(tmpl, "{year}", strconv.Itoa(y)) }
	var out []*taz
	for _, f := range fc.Features {
		p := f.Properties
		num := func(k string) (float64, error) {
			switch v := p[k].(type) {
			case float64:
				return v, nil
			case nil:
				return 0, fmt.Errorf("no %s", k)
			default:
				return strconv.ParseFloat(fmt.Sprint(v), 64)
			}
		}
		x := &taz{ID: fmt.Sprint(p[cols["taz"]]), County: fmt.Sprint(p[cols["county"]])}
		for _, k := range []string{"emp", "pop"} {
			a, err1 := num(field(cols[k], lo))
			c, err2 := num(field(cols[k], hi))
			if err := firstErr(err1, err2); err != nil {
				return nil, "", fmt.Errorf("COG TAZ %s: %w", x.ID, err)
			}
			v := a + w*(c-a)
			if k == "emp" {
				x.Emp = v
			} else {
				x.Pop = v
			}
		}
		switch f.Geometry.Type {
		case "Polygon":
			var rings [][][2]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &rings); err != nil {
				return nil, "", err
			}
			x.Geom = rings
		case "MultiPolygon":
			var polys [][][][2]float64
			if err := json.Unmarshal(f.Geometry.Coordinates, &polys); err != nil {
				return nil, "", err
			}
			for _, pg := range polys {
				x.Geom = append(x.Geom, pg...)
			}
		default:
			continue
		}
		out = append(out, x)
	}
	return out, how, nil
}

// forecastYears lists the years a field template has columns for (EMP2020, EMP2025...).
func forecastYears(props map[string]any, tmpl string) ([]int, error) {
	re := regexp.MustCompile("^" + strings.ReplaceAll(regexp.QuoteMeta(tmpl), `\{year\}`, `(\d{4})`) + "$")
	var ys []int
	for k := range props {
		if m := re.FindStringSubmatch(k); m != nil {
			y, _ := strconv.Atoi(m[1])
			ys = append(ys, y)
		}
	}
	if len(ys) == 0 {
		return nil, fmt.Errorf("COG layer has no fields matching %q (raking.cog_cols.emp)", tmpl)
	}
	sort.Ints(ys)
	return ys, nil
}

// bracket returns the forecast years around y and the weight on the later one. A year
// outside the forecast's range uses the nearest two (extrapolation, reported as such).
func bracket(ys []int, y int) (lo, hi int, w float64) {
	if len(ys) == 1 {
		return ys[0], ys[0], 0
	}
	i := sort.SearchInts(ys, y)
	switch {
	case i == 0:
		lo, hi = ys[0], ys[1]
	case i >= len(ys):
		lo, hi = ys[len(ys)-2], ys[len(ys)-1]
	case ys[i] == y:
		return y, y, 0
	default:
		lo, hi = ys[i-1], ys[i]
	}
	return lo, hi, float64(y-lo) / float64(hi-lo)
}

// assignTAZ gives each block the TAZ holding most of it, judged by sample points on a
// grid over the block (plus its internal point). It also returns, per block, the share
// of samples in its second TAZ.
func assignTAZ(b *Base, tazs []*taz) (map[string]string, map[string]float64) {
	cells := map[[2]int][]int{}
	for i, z := range tazs {
		e := envelope(z.Geom)
		lo, hi := cellOf(e[0], e[1]), cellOf(e[2], e[3])
		for x := lo[0]; x <= hi[0]; x++ {
			for y := lo[1]; y <= hi[1]; y++ {
				cells[[2]int{x, y}] = append(cells[[2]int{x, y}], i)
			}
		}
	}
	at := func(p [2]float64) int {
		for _, i := range cells[cellOf(p[0], p[1])] {
			if tazs[i].Geom.Contains(p) {
				return i
			}
		}
		return -1
	}
	assign := map[string]string{}
	second := map[string]float64{}
	const n = 6
	for _, id := range b.T.IDs {
		g := b.Geom[id]
		e := envelope(g)
		count := map[int]int{}
		total := 0
		samples := [][2]float64{b.Pt[id]}
		for i := range n {
			for j := range n {
				p := [2]float64{e[0] + (float64(i)+0.5)/n*(e[2]-e[0]), e[1] + (float64(j)+0.5)/n*(e[3]-e[1])}
				if g.Contains(p) {
					samples = append(samples, p)
				}
			}
		}
		for _, p := range samples {
			if k := at(p); k >= 0 {
				count[k]++
				total++
			}
		}
		if total == 0 {
			continue
		}
		best, bc, sc := -1, 0, 0
		keys := make([]int, 0, len(count))
		for k := range count {
			keys = append(keys, k)
		}
		sort.Ints(keys)
		for _, k := range keys {
			if c := count[k]; c > bc {
				best, sc, bc = k, bc, c
			} else if c > sc {
				sc = c
			}
		}
		assign[id] = tazs[best].ID
		second[id] = float64(sc) / float64(total)
	}
	return assign, second
}

func (r *Run) rake(ctx context.Context, st *stage) error {
	c := r.Cfg
	t := st.t
	st.jobsAdj = append([]float64(nil), t.Col(colJobs)...)
	st.taz = make([]string, len(t.IDs))
	st.section("7 Control to COG TAZ totals")
	if !c.Raking.Enabled {
		st.note("raking.enabled is false: jobs are not controlled.")
		return nil
	}
	files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "cog_taz")))
	if len(files) == 0 {
		st.note("No COG forecast in raw/manual/cog_taz: jobs are not controlled.")
		return nil
	}
	tazs, how, err := r.loadTAZ(ctx)
	if err != nil {
		return err
	}
	assign, second := assignTAZ(st.b, tazs)
	for i, id := range t.IDs {
		st.taz[i] = assign[id]
	}
	t.Text("TAZ")
	copy(t.Text("TAZ"), st.taz)
	var split []string
	for _, id := range t.IDs {
		if second[id] > 0.2 && c.InStudyArea(id) {
			split = append(split, id)
		}
	}
	st.note(how + ".")
	st.note(fmt.Sprintf("Blocks are assigned to the TAZ holding most of them (sampled on a 6x6 grid). %d study-area blocks have more than 20%% of their area in a second TAZ (listed in outputs/diagnostics/taz_split_blocks.csv).", len(split)))
	if err := writeCSV(filepath.Join(r.dirs.Diagnostics(), "taz_split_blocks.csv"), []string{"block_geoid", "taz", "second_taz_share"}, func() [][]string {
		var rows [][]string
		for _, id := range split {
			rows = append(rows, []string{id, assign[id], fmt.Sprintf("%.2f", second[id])})
		}
		return rows
	}()); err != nil {
		return err
	}

	// Per TAZ: fixed and flexible jobs.
	byID := map[string]*taz{}
	for _, z := range tazs {
		byID[z.ID] = z
	}
	type agg struct{ fixed, flex, pop float64 }
	sums := map[string]*agg{}
	for i, id := range t.IDs {
		z := assign[id]
		if z == "" || t.Text("CORRECTED")[i] != "1" {
			continue
		}
		a := sums[z]
		if a == nil {
			a = &agg{}
			sums[z] = a
		}
		fx := t.Col("JOBS_FIXED")[i]
		a.fixed += fx
		a.flex += t.Col(colJobs)[i] - fx
		a.pop += t.Col(colPop)[i]
	}
	overrides := map[string]Row{}
	if rows, err := readRows(r.Cfg.InputPath(r.Inputs, tazOverridesInput), tazOverridesInput.Header); err == nil {
		for _, row := range rows {
			overrides[row["taz"]] = row
		}
	} else {
		return err
	}

	type result struct {
		id, county, flag, action string
		cog, fixed, flex, factor float64
	}
	var res []result
	factor := map[string]float64{}
	for _, id := range sortedKeys(sums) {
		z, a := byID[id], sums[id]
		if z == nil || !c.InStudyArea(z.County+"000000000") {
			continue // a TAZ outside the study counties
		}
		x := result{id: id, county: z.County, cog: z.Emp, fixed: a.fixed, flex: a.flex, factor: 1}
		switch {
		case a.flex == 0 && z.Emp-a.fixed > 0.5:
			x.flag = "flexible = 0 but COG has more jobs than the fixed ones"
		case a.flex == 0:
		case a.fixed > z.Emp:
			x.flag = "fixed jobs exceed the COG total"
		default:
			x.factor = (z.Emp - a.fixed) / a.flex
			if x.factor < c.Raking.FactorFlagLow || x.factor > c.Raking.FactorFlagHigh {
				x.flag = fmt.Sprintf("factor outside [%.2f, %.2f]", c.Raking.FactorFlagLow, c.Raking.FactorFlagHigh)
			}
		}
		x.action = "rake"
		if x.flag != "" {
			x.action = "skip"
		}
		if o, ok := overrides[id]; ok {
			switch o["action"] {
			case "rake":
				x.action = "rake (override)"
			case "skip":
				x.action = "skip (override)"
			case "factor":
				v, ok, err := o.Num("factor")
				if err != nil || !ok || v <= 0 {
					return fmt.Errorf("taz_overrides.csv line %s: action factor needs a positive factor", o["_line"])
				}
				x.factor, x.action = v, "factor (override)"
			default:
				return fmt.Errorf("taz_overrides.csv line %s: action %q, want rake, factor or skip", o["_line"], o["action"])
			}
		}
		if strings.HasPrefix(x.action, "skip") || a.flex == 0 {
			factor[id] = 1
		} else {
			factor[id] = x.factor
		}
		res = append(res, x)
	}

	// Apply. The federal and state/local columns are parts of JOBS, so their flexible
	// parts scale by the same factor; their fixed parts (placed from your inputs, traced
	// through the ledger) stay as entered. Otherwise a block scaled down would show more
	// federal jobs than jobs.
	fixedPart := fixedComponents(st.l.Entries)
	src := fmt.Sprintf("MWCOG Cooperative Forecast Round %s", c.Raking.COGRound)
	for i, id := range t.IDs {
		z := assign[id]
		f, ok := factor[z]
		if !ok || f == 1 || t.Text("CORRECTED")[i] != "1" {
			continue
		}
		flex := t.Col(colJobs)[i] - t.Col("JOBS_FIXED")[i]
		if flex <= 0 {
			continue
		}
		reason := fmt.Sprintf("control to COG: TAZ %s factor %.4f on flexible jobs", z, f)
		for _, col := range []string{colJobs, colJobsFed, colJobsSLGov} {
			part := flex
			if col != colJobs {
				part = t.Col(col)[i] - fixedPart[[2]string{id, col}]
			}
			if part <= 0 {
				continue
			}
			err := st.l.Adjust(t, Entry{Block: id, Phase: "7", Field: col, Delta: part * (f - 1),
				Reason: reason, Source: src, SourceDate: strconv.Itoa(c.TargetYear), Confidence: "med"})
			if err != nil {
				return err
			}
		}
	}

	// Report: table, histogram, flags.
	rows := [][]string{}
	var flagged []result
	hist := map[int]int{}
	for _, x := range res {
		rows = append(rows, []string{x.id, x.county, fmt.Sprintf("%.1f", x.cog), fmt.Sprintf("%.0f", x.fixed), fmt.Sprintf("%.0f", x.flex), fmt.Sprintf("%.4f", x.factor), x.flag, x.action})
		if x.flex > 0 && x.fixed <= x.cog {
			hist[int(math.Min(math.Floor(x.factor/0.25), 16))]++
		}
		if x.flag != "" {
			flagged = append(flagged, x)
		}
	}
	if err := writeCSV(filepath.Join(r.dirs.Diagnostics(), "taz_factors.csv"), []string{"taz", "county", "cog_emp_target_year", "fixed", "flexible", "factor", "flag", "action"}, rows); err != nil {
		return err
	}
	st.note(fmt.Sprintf("%d TAZs in the study counties; %d flagged. Full table: outputs/diagnostics/taz_factors.csv; flagged TAZs are the layer taz_flags in outputs/diagnostics/control.gpkg.", len(res), len(flagged)))
	st.md.WriteString("\nFactor histogram (TAZs with flexible jobs):\n\n```\n")
	var maxN int
	for _, n := range hist {
		maxN = max(maxN, n)
	}
	for k := 0; k <= 16; k++ {
		label := fmt.Sprintf("%.2f-%.2f", float64(k)*0.25, float64(k+1)*0.25)
		if k == 16 {
			label = "4.00+    "
		}
		fmt.Fprintf(&st.md, "%s %5d %s\n", label, hist[k], strings.Repeat("#", int(math.Ceil(60*float64(hist[k])/math.Max(float64(maxN), 1)))))
	}
	st.md.WriteString("```\n")
	reasons := map[string]int{}
	for _, x := range flagged {
		reasons[x.flag]++
	}
	for _, k := range sortedKeys(reasons) {
		st.note(fmt.Sprintf("%d TAZs: %s.", reasons[k], k))
	}
	st.note("Proposed treatment: flagged TAZs stay unscaled (their LODES jobs kept) unless taz_overrides.csv says rake or gives a factor. Factors above the band mostly mean COG counts jobs LODES places elsewhere (a lump this pipeline has not moved yet, or a non-UI employer not entered); below it, jobs LODES piles on a headquarters block. Check the biggest flagged TAZs first; fixing the lump upstream beats overriding the factor.")

	g, err := CreateGPKG(filepath.Join(r.dirs.Diagnostics(), "control.gpkg"))
	if err != nil {
		return err
	}
	fields := []Field{{"taz", "TEXT"}, {"county", "TEXT"}, {"cog_emp", "REAL"}, {"fixed", "REAL"}, {"flexible", "REAL"}, {"factor", "REAL"}, {"flag", "TEXT"}, {"action", "TEXT"}}
	write := func(layer, desc string, only bool) error {
		return g.Layer(layer, desc, "MULTIPOLYGON", fields, func(yield func(Geometry, []any) bool) error {
			for _, x := range res {
				if only && x.flag == "" {
					continue
				}
				if !yield(byID[x.id].Geom, []any{x.id, x.county, x.cog, x.fixed, x.flex, x.factor, x.flag, x.action}) {
					return nil
				}
			}
			return nil
		})
	}
	if err := write("taz_factors", "Control factor per TAZ", false); err != nil {
		g.db.Close()
		return err
	}
	if err := write("taz_flags", "TAZs flagged for review", true); err != nil {
		g.db.Close()
		return err
	}
	if err := g.Close(); err != nil {
		return err
	}

	// Jurisdiction view, by the COG jurisdiction of each block's TAZ: COG folds some
	// independent cities into their county (Fairfax city and Falls Church are in
	// Fairfax County's TAZs).
	st.md.WriteString("\nBy COG jurisdiction (each block counted with its TAZ's jurisdiction):\n\n| COG jurisdiction | Census counties in it | LODES JT00 | after phases 4-6 | COG target year | after control |\n|---|---|---|---|---|---|\n")
	type jur struct {
		raw, adj, fin, cog float64
		counties           map[string]bool
	}
	jurs := map[string]*jur{}
	for _, z := range tazs {
		if c.InStudyArea(z.County + "000000000") {
			if jurs[z.County] == nil {
				jurs[z.County] = &jur{counties: map[string]bool{}}
			}
			jurs[z.County].cog += z.Emp
		}
	}
	for i, id := range t.IDs {
		z := byID[assign[id]]
		if z == nil || jurs[z.County] == nil || t.Text("CORRECTED")[i] != "1" {
			continue
		}
		j := jurs[z.County]
		j.raw += st.raw.Col("JT00_C000")[i]
		j.adj += st.jobsAdj[i]
		j.fin += t.Col(colJobs)[i]
		j.counties[id[:5]] = true
	}
	for _, k := range sortedKeys(jurs) {
		j := jurs[k]
		fmt.Fprintf(&st.md, "| %s | %s | %.0f | %.0f | %.0f | %.0f |\n", k, strings.Join(sortedKeys(j.counties), " "), j.raw, j.adj, j.cog, j.fin)
	}
	st.note("Totals short of COG after control are flagged TAZs left unscaled, and fixed inputs not filled in yet: COG counts federal, military and non-UI jobs that enter here only from the input CSVs, so fill those (Phases 5-6) before overriding flags.")
	if c.Raking.ControlPopulation {
		st.note("raking.control_population is true, but population control is not built: 2020 block counts are kept. Set it to false, or ask for it to be added.")
	}
	return nil
}

// fixedComponents is, per block, how much of JOBS_FED and JOBS_SLGOV was placed from
// user inputs: each JOBS_FIXED delta counts toward the component that changed with it
// (same block, phase and reason). Using the JOBS_FIXED amount, not the component's own
// delta, matters on a lump's own block, where the component's move-out row shares the
// reason with the small fixed share its own schools get back.
func fixedComponents(entries []Entry) map[[2]string]float64 {
	type key struct{ block, phase, reason string }
	// Move prefixes its reason with MovePrefix; the JOBS_FIXED row of the same move does
	// not carry it.
	norm := func(r string) string { return strings.TrimPrefix(r, MovePrefix) }
	comps := map[key][]string{}
	for _, e := range entries {
		if e.Field == colJobsFed || e.Field == colJobsSLGov {
			k := key{e.Block, e.Phase, norm(e.Reason)}
			if !slices.Contains(comps[k], e.Field) {
				comps[k] = append(comps[k], e.Field)
			}
		}
	}
	out := map[[2]string]float64{}
	for _, e := range entries {
		if e.Field != "JOBS_FIXED" {
			continue
		}
		for _, f := range comps[key{e.Block, e.Phase, norm(e.Reason)}] {
			out[[2]string{e.Block, f}] += e.Delta
		}
	}
	return out
}
