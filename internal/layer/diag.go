package layer

import (
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"
)

// Phase 3: read-only diagnostics. Nothing here changes a value; it finds the lumps and
// holes the later phases fix, and seeds lump_registry.csv for the user to decide on.

// place is a named point used to say what is on or near a block.
type place struct {
	Kind, Name, ID string
	Pt             [2]float64
	// Group is a school's LEA id and GroupName its name.
	Group, GroupName string
}

// diagSectors are the top-N lists: (table column, label, plan's name for it).
var diagSectors = []struct{ Col, Key, Label string }{
	{colJobsSLGov, "slgov", "state + local government (JT00 - JT02 - JT04)"},
	{"JT00_CNS15", "cns15", "CNS15 educational services"},
	{"JT00_CNS20", "cns20", "CNS20 public administration"},
	{"JT00_CNS14", "cns14", "CNS14 administrative, support and staffing"},
	{"JT00_CNS04", "cns04", "CNS04 construction"},
}

func (r *Run) diagnostics(b *Base, fp *footprints) error {
	c := r.Cfg
	t := b.T
	ix := b.index()
	places, notes, err := r.namedPlaces()
	if err != nil {
		return err
	}
	byBlock := map[string][]place{}
	for _, p := range places {
		if id := ix.At(p.Pt[0], p.Pt[1]); id != "" {
			byBlock[id] = append(byBlock[id], p)
		}
	}
	describe := func(id string) (inside, nearest string) {
		var names []string
		for _, p := range byBlock[id] {
			names = append(names, p.Kind+": "+p.Name)
		}
		slices.Sort(names)
		inside = strings.Join(slices.Compact(names), "; ")
		best, bd := place{}, math.Inf(1)
		for _, p := range places {
			if d := dist(b.Pt[id], p.Pt); d < bd {
				best, bd = p, d
			}
		}
		if bd <= 1000 {
			nearest = fmt.Sprintf("%s: %s (%.0f m)", best.Kind, best.Name, bd)
		}
		return
	}

	study := func(i int) bool { return t.Text("CORRECTED")[i] == "1" }
	var md strings.Builder
	fmt.Fprintf(&md, "# Phase 3 diagnostics\n\nRun %s, config `%s`. %s %d, %d blocks (%d in the study counties, %d edge blocks kept uncorrected for walksheds).\n\n",
		r.id, c.Path(), c.LODES.Version, c.LODES.Year, len(t.IDs), countIf(len(t.IDs), study), len(t.IDs)-countIf(len(t.IDs), study))
	md.WriteString("## Checks passed while building the base table\n\n")
	for _, s := range b.Checks {
		fmt.Fprintf(&md, "- %s\n", s)
	}
	for _, n := range notes {
		fmt.Fprintf(&md, "- note: %s\n", n)
	}

	g, err := CreateGPKG(filepath.Join(r.dirs.Diagnostics(), "diagnostics.gpkg"))
	if err != nil {
		return err
	}
	defer func() {
		if g != nil {
			g.db.Close()
		}
	}()
	blockFields := []Field{{"rank", "INTEGER"}, {"block_geoid", "TEXT"}, {"county", "TEXT"}, {"value", "REAL"},
		{"JOBS", "REAL"}, {"JOBS_SLGOV", "REAL"}, {"JOBS_FED", "REAL"}, {"acres", "REAL"}, {"inside", "TEXT"}, {"nearest", "TEXT"}}

	// --- Top-N lists, and the lump registry seed.
	type seedRow struct {
		id, col string
		v       float64
	}
	var seeds []seedRow
	for _, s := range diagSectors {
		ids := topN(t, s.Col, c.Diagnostics.TopN, study)
		fmt.Fprintf(&md, "\n## Top %d blocks: %s\n\n| # | block | county | jobs in sector | all jobs | on the block | nearest named place |\n|---|---|---|---|---|---|---|\n", len(ids), s.Label)
		err := g.Layer("top_"+s.Key, "Top blocks by "+s.Label, "MULTIPOLYGON", blockFields, func(yield func(Geometry, []any) bool) error {
			for k, id := range ids {
				i, _ := t.Row(id)
				in, near := describe(id)
				v := t.Col(s.Col)[i]
				fmt.Fprintf(&md, "| %d | %s | %s | %.0f | %.0f | %s | %s |\n", k+1, id, id[:5], v, t.Col(colJobs)[i], mdEsc(in), mdEsc(near))
				if !yield(b.Geom[id], []any{k + 1, id, id[:5], v, t.Col(colJobs)[i], t.Col(colJobsSLGov)[i], t.Col(colJobsFed)[i], b.Acres(i), in, near}) {
					return nil
				}
				if v >= c.Diagnostics.LumpMinJobs && (s.Key == "slgov" || s.Key == "cns15" || s.Key == "cns20") {
					seeds = append(seeds, seedRow{id: id, col: s.Col, v: v})
				}
			}
			return nil
		})
		if err != nil {
			return err
		}
	}

	// --- Federal placement test: is a county's federal employment piled on a few
	// blocks with no known federal building?
	fedSites, fedNote := r.federalSites()
	md.WriteString("\n## Federal placement test\n\nShare of each county's LODES federal jobs (JT04) on its 3 largest federal blocks, and the known federal sites on them.\n\n")
	if fedNote != "" {
		fmt.Fprintf(&md, "**Incomplete:** %s\n\n", fedNote)
	}
	md.WriteString("| county | JT04 jobs | top-3 share | block | JT04 | federal sites on block | flag |\n|---|---|---|---|---|---|---|\n")
	fedBlocks := map[string][]string{}
	for _, s := range fedSites {
		if id := ix.At(s.Pt[0], s.Pt[1]); id != "" {
			fedBlocks[id] = append(fedBlocks[id], s.Name)
		}
	}
	type fedRow struct {
		county, id    string
		total, v, shr float64
		sites, flag   string
	}
	var fedRows []fedRow
	for _, county := range c.StudyCounties {
		inCounty := func(i int) bool { return t.IDs[i][:5] == county }
		var total float64
		for i := range t.IDs {
			if inCounty(i) {
				total += t.Col("JT04_C000")[i]
			}
		}
		top := topN(t, "JT04_C000", 3, inCounty)
		var topSum float64
		for _, id := range top {
			topSum += t.Get(id, "JT04_C000")
		}
		for k, id := range top {
			v := t.Get(id, "JT04_C000")
			sites := strings.Join(fedBlocks[id], "; ")
			flag := ""
			if sites == "" && v >= c.Diagnostics.LumpMinJobs {
				flag = "no known federal site"
				if fedNote != "" {
					flag += " (unverified)"
				}
			}
			share := 0.0
			if total > 0 {
				share = topSum / total
			}
			row := fedRow{county, id, total, v, share, sites, flag}
			fedRows = append(fedRows, row)
			cnty, tot, shr := "", "", ""
			if k == 0 {
				cnty, tot, shr = county, fmt.Sprintf("%.0f", total), fmt.Sprintf("%.0f%%", 100*share)
			}
			fmt.Fprintf(&md, "| %s | %s | %s | %s | %.0f | %s | %s |\n", cnty, tot, shr, id, v, mdEsc(sites), flag)
		}
	}
	err = g.Layer("federal_top3", "Each county's 3 largest JT04 blocks", "MULTIPOLYGON",
		[]Field{{"county", "TEXT"}, {"block_geoid", "TEXT"}, {"county_jt04", "REAL"}, {"jt04", "REAL"}, {"top3_share", "REAL"}, {"federal_sites", "TEXT"}, {"flag", "TEXT"}},
		func(yield func(Geometry, []any) bool) error {
			for _, f := range fedRows {
				if !yield(b.Geom[f.id], []any{f.county, f.id, f.total, f.v, f.shr, f.sites, f.flag}) {
					return nil
				}
			}
			return nil
		})
	if err != nil {
		return err
	}

	// --- Differential-privacy artifacts: people where there is no housing at all.
	var dp []string
	for i, id := range t.IDs {
		if study(i) && t.Col(colPop)[i] > 0 && t.Col("HU")[i] == 0 && t.Col("GQ_TOTAL")[i] == 0 {
			dp = append(dp, id)
		}
	}
	var dpPop float64
	for _, id := range dp {
		dpPop += t.Get(id, colPop)
	}
	fmt.Fprintf(&md, "\n## Population without housing (differential-privacy artifacts)\n\n%d study-area blocks have residents but no housing units and no group quarters, %.0f residents in all (layer `dp_artifacts`).", len(dp), dpPop)
	if len(dp) == 0 {
		md.WriteString(" None is expected for 2020: housing-unit and group-quarters counts are invariant at block level, and the disclosure-avoidance system forces blocks with neither to zero population. Noise still affects how many people a block with housing has, which no block-level check can see; block-group and larger totals are much closer to true counts.\n")
	} else {
		md.WriteString(" Phase 6 proposes moving them within the block group, only on approval.\n")
	}
	err = g.Layer("dp_artifacts", "POP > 0, HU = 0, GQ = 0", "MULTIPOLYGON",
		[]Field{{"block_geoid", "TEXT"}, {"POP", "REAL"}, {"acres", "REAL"}},
		func(yield func(Geometry, []any) bool) error {
			for _, id := range dp {
				i, _ := t.Row(id)
				if !yield(b.Geom[id], []any{id, t.Col(colPop)[i], b.Acres(i)}) {
					return nil
				}
			}
			return nil
		})
	if err != nil {
		return err
	}

	// --- Jobs on blocks without buildings: a geocoding anomaly, where OSM's map of the
	// county is complete enough to tell.
	var orphans []string
	if fp == nil {
		md.WriteString("\n## Jobs on blocks without buildings\n\nSkipped: no building footprints configured (osm_url).\n")
	} else {
		good := r.footprintCoverage(b, fp, &md)
		per := fp.byBlock()
		for i, id := range t.IDs {
			if study(i) && good[id[:5]] && per[id] == nil && t.Col(colJobs)[i] >= 25 {
				orphans = append(orphans, id)
			}
		}
		sort.SliceStable(orphans, func(a, c int) bool { return t.Get(orphans[a], colJobs) > t.Get(orphans[c], colJobs) })
		var jobsOn float64
		for _, id := range orphans {
			jobsOn += t.Get(id, colJobs)
		}
		fmt.Fprintf(&md, "\n## Jobs on blocks without buildings\n\n%d blocks in well-mapped counties have at least 25 jobs and no OSM building, %.0f jobs in all (layer `no_buildings`). Some are real (parks, rail yards, construction sites, a building OSM lacks); others are geocoding anomalies. Phase 6 moves jobs only for rows you approve in block_moves.csv.\n\n| block | jobs | largest sector | nearest named place |\n|---|---|---|---|\n", len(orphans), jobsOn)
		for k, id := range orphans {
			if k == 25 {
				fmt.Fprintf(&md, "\n(%d more in the layer)\n", len(orphans)-25)
				break
			}
			_, near := describe(id)
			fmt.Fprintf(&md, "| %s | %.0f | %s | %s |\n", id, t.Get(id, colJobs), topSector(t, id), mdEsc(near))
		}
		err = g.Layer("no_buildings", "Blocks with jobs and no OSM building", "MULTIPOLYGON",
			[]Field{{"block_geoid", "TEXT"}, {"JOBS", "REAL"}, {"top_sector", "TEXT"}, {"acres", "REAL"}},
			func(yield func(Geometry, []any) bool) error {
				for _, id := range orphans {
					i, _ := t.Row(id)
					if !yield(b.Geom[id], []any{id, t.Col(colJobs)[i], topSector(t, id), b.Acres(i)}) {
						return nil
					}
				}
				return nil
			})
		if err != nil {
			return err
		}
	}

	// --- County totals.
	md.WriteString("\n## County totals\n\nCOG Round " + c.Raking.COGRound + " comparison: ")
	if files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "cog_taz"))); len(files) == 0 {
		md.WriteString("not available (COG forecast not downloaded).\n\n")
	} else {
		md.WriteString("added in Phase 7, once the forecast's layout is inspected.\n\n")
	}
	md.WriteString("| county | blocks | POP | HU | GQ | JT00 | JT02 private | JT04 federal | state+local |\n|---|---|---|---|---|---|---|---|---|\n")
	counties := append(slices.Clone(c.StudyCounties), "edge")
	type tot struct{ n, pop, hu, gq, jt00, jt02, jt04, sl float64 }
	tots := map[string]*tot{}
	for _, k := range counties {
		tots[k] = &tot{}
	}
	for i, id := range t.IDs {
		k := id[:5]
		if !study(i) {
			k = "edge"
		}
		x := tots[k]
		x.n++
		x.pop += t.Col(colPop)[i]
		x.hu += t.Col("HU")[i]
		x.gq += t.Col("GQ_TOTAL")[i]
		x.jt00 += t.Col("JT00_C000")[i]
		x.jt02 += t.Col("JT02_C000")[i]
		x.jt04 += t.Col("JT04_C000")[i]
		x.sl += t.Col(colJobsSLGov)[i]
	}
	for _, k := range counties {
		x := tots[k]
		fmt.Fprintf(&md, "| %s | %.0f | %.0f | %.0f | %.0f | %.0f | %.0f | %.0f | %.0f |\n", k, x.n, x.pop, x.hu, x.gq, x.jt00, x.jt02, x.jt04, x.sl)
	}
	err = g.Layer("county_totals", "Raw totals by county", "", []Field{{"county", "TEXT"}, {"blocks", "INTEGER"}, {"POP", "REAL"}, {"HU", "REAL"},
		{"GQ", "REAL"}, {"JT00", "REAL"}, {"JT02", "REAL"}, {"JT04", "REAL"}, {"SLGOV", "REAL"}}, func(yield func(Geometry, []any) bool) error {
		for _, k := range counties {
			x := tots[k]
			if !yield(nil, []any{k, int(x.n), x.pop, x.hu, x.gq, x.jt00, x.jt02, x.jt04, x.sl}) {
				return nil
			}
		}
		return nil
	})
	if err != nil {
		return err
	}

	// --- Named places as points, for orientation in QGIS.
	err = g.Layer("places", "Schools, district offices and colleges", "POINT", []Field{{"kind", "TEXT"}, {"name", "TEXT"}, {"id", "TEXT"}, {"block_geoid", "TEXT"}},
		func(yield func(Geometry, []any) bool) error {
			for _, p := range places {
				if !yield(Point(p.Pt), []any{p.Kind, p.Name, p.ID, ix.At(p.Pt[0], p.Pt[1])}) {
					return nil
				}
			}
			return nil
		})
	if err != nil {
		return err
	}
	if err := g.Close(); err != nil {
		return err
	}
	g = nil

	// --- Seed the lump registry, never over the user's edits. One row per block: the
	// reallocation acts on the block's state/local government jobs, whichever list
	// found it.
	tops := map[string][]string{}
	for _, sd := range seeds {
		tops[sd.id] = append(tops[sd.id], fmt.Sprintf("%s %.0f", sd.col, sd.v))
	}
	ids := slices.Collect(maps.Keys(tops))
	sort.Slice(ids, func(a, b int) bool {
		va, vb := t.Get(ids[a], colJobsSLGov), t.Get(ids[b], colJobsSLGov)
		if va != vb {
			return va > vb
		}
		return ids[a] < ids[b]
	})
	var rows [][]string
	for _, id := range ids {
		name, lea, unit, why := suggestEmployer(byBlock[id], places, b.Pt[id])
		notes := []string{"top in " + strings.Join(tops[id], ", ")}
		if adm, edu := t.Get(id, "JT00_CNS20"), t.Get(id, "JT00_CNS15"); adm > edu && strings.HasPrefix(why, "nearest") {
			// A district office down the street says little about a block that is
			// mostly public administration: more likely a county or city government.
			name, lea = "", ""
			why = fmt.Sprintf("mostly public administration (CNS20 %.0f vs education %.0f): likely county_gov or state_gov", adm, edu)
		}
		if why != "" {
			notes = append(notes, why)
		}
		col, v := colJobsSLGov, t.Get(id, colJobsSLGov)
		if fed := t.Get(id, "JT04_C000"); fed >= 0.5*t.Get(id, "JT00_C000") {
			col, v = "JT04_C000", fed
			notes = append(notes, fmt.Sprintf("mostly federal (JT04 %.0f of %.0f): federal placement is Phase 5, so likely action=keep here", fed, t.Get(id, "JT00_C000")))
		}
		row := make([]string, len(inputByName("lump_registry.csv").Header))
		row[0], row[1], row[3], row[4], row[5], row[6], row[10] = id, name, lea, unit, col, fmt.Sprintf("%.0f", v), strings.Join(notes, "; ")
		rows = append(rows, row)
	}
	reg := c.InputPath(r.Inputs, inputByName("lump_registry.csv"))
	existing, err := c.ReadInput(r.Inputs, "lump_registry.csv")
	if err != nil {
		return err
	}
	dst := reg
	if len(existing) > 0 {
		dst = filepath.Join(r.dirs.Diagnostics(), "lump_registry_suggested.csv")
	}
	if err := writeCSV(dst, inputByName("lump_registry.csv").Header, rows); err != nil {
		return err
	}
	fmt.Fprintf(&md, "\n## Lump registry\n\n%d candidate rows (blocks at or above %.0f jobs in state/local government, education or public administration) written to `%s`.", len(rows), c.Diagnostics.LumpMinJobs, dst)
	if dst != reg {
		md.WriteString(" Your registry already has rows, so it was left alone; merge from the suggested file by hand.")
	}
	md.WriteString(" For each, set employer_type, the NCES LEA id or IPEDS unitid, jobs_to_reallocate, central_office_keep and action (reallocate|keep|investigate), with source and confidence. employer_name is only a suggestion from what is on or near the block.\n")

	p := filepath.Join(r.dirs.Diagnostics(), "summary.md")
	if err := os.WriteFile(p, []byte(md.String()), 0o644); err != nil {
		return err
	}
	r.Logf("phase 3: %s, %s; %d lump candidates -> %s", p, filepath.Join(r.dirs.Diagnostics(), "diagnostics.gpkg"), len(rows), dst)
	return nil
}

// namedPlaces gathers schools, district offices and colleges with locations.
func (r *Run) namedPlaces() ([]place, []string, error) {
	var out []place
	var notes []string
	schools, districts, err := r.loadSchools()
	if err != nil {
		return nil, nil, err
	}
	for _, s := range sortedVals(schools) {
		if s.Open && s.Lon != 0 {
			out = append(out, place{Kind: "school", Name: s.Name + " (" + s.LEAName + ")", ID: s.NCESSCH, Pt: [2]float64{s.Lon, s.Lat}, Group: s.LEAID, GroupName: s.LEAName})
		}
	}
	for _, d := range sortedVals(districts) {
		if d.Lon != 0 {
			out = append(out, place{Kind: "district office", Name: d.Name, ID: d.LEAID, Pt: [2]float64{d.Lon, d.Lat}})
		}
	}
	colleges, err := r.loadColleges()
	if err != nil {
		return nil, nil, err
	}
	for _, c := range sortedVals(colleges) {
		if c.Lon != 0 {
			out = append(out, place{Kind: "college", Name: c.Name, ID: c.UnitID, Pt: [2]float64{c.Lon, c.Lat}})
		}
	}
	fed, note := r.federalSites()
	out = append(out, fed...)
	if note != "" {
		notes = append(notes, note)
	}
	return out, notes, nil
}

// federalSites are the federal locations known so far: the user's campus and
// excluded-agency lists where lat/lon are filled. IOLP is added once its layout is
// inspected (Phase 5); the note says what is missing.
func (r *Run) federalSites() ([]place, string) {
	var out []place
	for _, name := range []string{"federal_campuses.csv", "excluded_federal.csv"} {
		rows, err := r.Cfg.ReadInput(r.Inputs, name)
		if err != nil {
			continue
		}
		for _, row := range rows {
			lat, ok1, _ := row.Num("lat")
			lon, ok2, _ := row.Num("lon")
			if ok1 && ok2 {
				out = append(out, place{Kind: "federal", Name: row["site_name"] + " (" + row["agency"] + ")", Pt: [2]float64{lon, lat}})
			}
		}
	}
	var missing []string
	if files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "gsa_iolp"))); len(files) == 0 {
		missing = append(missing, "GSA IOLP is not downloaded")
	} else {
		missing = append(missing, "GSA IOLP buildings are read in Phase 5")
	}
	if len(out) == 0 {
		missing = append(missing, "federal_campuses.csv has no located sites yet")
	}
	return out, "federal buildings known only from your input CSVs: " + strings.Join(missing, "; ")
}

// suggestEmployer guesses who a lump belongs to from what is on the block: a district
// office, else the district most of the block's schools belong to, else a college,
// else the nearest district office within 2 km. It returns the suggested name (marked
// with "?"), the NCES LEA id or IPEDS unitid it implies, and how it was chosen; the
// user confirms or replaces all of it.
func suggestEmployer(on []place, all []place, pt [2]float64) (name, lea, unit, why string) {
	for _, p := range on {
		if p.Kind == "district office" {
			return p.Name + "?", p.ID, "", "district office on the block"
		}
	}
	count := map[string]int{}
	leaName := map[string]string{}
	for _, p := range on {
		if p.Kind == "school" {
			count[p.Group]++
			leaName[p.Group] = p.GroupName
		}
	}
	if len(count) > 0 {
		best := ""
		for _, k := range sortedKeys(count) {
			if best == "" || count[k] > count[best] {
				best = k
			}
		}
		return leaName[best] + "?", best, "", fmt.Sprintf("%d of its schools on the block", count[best])
	}
	for _, p := range on {
		if p.Kind == "college" {
			return p.Name + "?", "", p.ID, "college on the block"
		}
	}
	bestD, best := 2000.0, place{}
	for _, p := range all {
		if p.Kind == "district office" {
			if d := dist(pt, p.Pt); d < bestD {
				bestD, best = d, p
			}
		}
	}
	if best.Name != "" {
		return best.Name + "?", best.ID, "", fmt.Sprintf("nearest district office, %.0f m away", bestD)
	}
	return "", "", "", ""
}

func topN(t *Table, col string, n int, keep func(int) bool) []string {
	var idx []int
	v := t.Col(col)
	for i := range t.IDs {
		if keep(i) && v[i] > 0 {
			idx = append(idx, i)
		}
	}
	sort.SliceStable(idx, func(a, b int) bool { return v[idx[a]] > v[idx[b]] })
	if len(idx) > n {
		idx = idx[:n]
	}
	out := make([]string, len(idx))
	for k, i := range idx {
		out[k] = t.IDs[i]
	}
	return out
}

// topSector names the block's largest LODES sector.
func topSector(t *Table, id string) string {
	best, bv := "", 0.0
	for k := 1; k <= 20; k++ {
		col := fmt.Sprintf("JT00_CNS%02d", k)
		if v := t.Get(id, col); v > bv {
			best, bv = col[5:], v
		}
	}
	return best
}

func countIf(n int, f func(int) bool) int {
	k := 0
	for i := range n {
		if f(i) {
			k++
		}
	}
	return k
}

func mdEsc(s string) string { return strings.ReplaceAll(s, "|", "\\|") }

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sortedVals[V any](m map[string]V) []V {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]V, len(keys))
	for i, k := range keys {
		out[i] = m[k]
	}
	return out
}

// writeBlocksGPKG writes the whole table with geometry, for QGIS.
func writeBlocksGPKG(path, layer, desc string, b *Base, t *Table) error {
	g, err := CreateGPKG(path)
	if err != nil {
		return err
	}
	text := t.TextColumns()
	cols := t.Columns()
	fields := []Field{{"block_geoid", "TEXT"}}
	for _, c := range text {
		fields = append(fields, Field{c, "TEXT"})
	}
	for _, c := range cols {
		fields = append(fields, Field{c, "REAL"})
	}
	err = g.Layer(layer, desc, "MULTIPOLYGON", fields, func(yield func(Geometry, []any) bool) error {
		vals := make([]any, len(fields))
		for i, id := range t.IDs {
			vals[0] = id
			for k, c := range text {
				vals[1+k] = t.Text(c)[i]
			}
			for k, c := range cols {
				vals[1+len(text)+k] = t.Col(c)[i]
			}
			if !yield(b.Geom[id], vals) {
				return nil
			}
		}
		return nil
	})
	if err != nil {
		g.db.Close()
		return err
	}
	return g.Close()
}
