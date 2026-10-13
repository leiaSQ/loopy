package layer

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Phase 5: federal jobs. LODES places OPM-reported civilians; it has no military, and
// the agencies OPM leaves out (or, for the Defense Department, reports without a duty
// station) are missing or misplaced. 5a weighs the evidence for rebuilding placement,
// 5c rebuilds it if the config says so, and 5d-5f add what is missing from the inputs.

// opmTotals is the employment file aggregated: located civilians by county and
// agency, and those with a redacted duty station, nationally by agency.
type opmTotals struct {
	Month      string
	ByCounty   map[string]map[string]float64 // county FIPS -> agency code -> count
	AgencyName map[string]string
	Redacted   map[string]float64 // agency code -> count with no usable duty station
}

func (o *opmTotals) county(c string) float64 {
	var s float64
	for _, v := range o.ByCounty[c] {
		s += v
	}
	return s
}

func (r *Run) loadOPM() (*opmTotals, error) {
	files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "opm_fwd")))
	if len(files) == 0 {
		return nil, nil
	}
	man, err := readManifest(r.dirs.Manifest())
	if err != nil {
		return nil, err
	}
	key := r.Cfg.Hash()
	for _, f := range files {
		rel, _ := filepath.Rel(r.dirs.Raw(""), f)
		row, ok := man[rel]
		if !ok {
			return nil, fmt.Errorf("%s is not in the manifest; run: loopy fetch layer", rel)
		}
		key += row.SHA256[:8]
	}
	cache := filepath.Join(r.dirs.Interim(), "opm.gob")
	var o opmTotals
	if err := readGob(cache, key, &o); err == nil {
		return &o, nil
	}
	o = opmTotals{ByCounty: map[string]map[string]float64{}, AgencyName: map[string]string{}, Redacted: map[string]float64{}}
	col := r.Cfg.Federal.OPMCols
	stateFIPS := map[string]string{}
	for _, s := range r.Cfg.States {
		stateFIPS[strings.ToUpper(s.Abbr)] = s.FIPS
	}
	for _, path := range files {
		r.Logf("reading %s", filepath.Base(path))
		f, err := os.Open(path)
		if err != nil {
			return nil, err
		}
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 1<<24)
		var idx map[string]int
		for sc.Scan() {
			fld := strings.Split(sc.Text(), "|")
			if idx == nil {
				idx = map[string]int{}
				for i, h := range fld {
					idx[strings.TrimSpace(h)] = i
				}
				for _, k := range []string{"agency", "agency_name", "state", "county", "count", "month"} {
					if _, ok := idx[col[k]]; !ok {
						f.Close()
						return nil, fmt.Errorf("%s: no %q column (federal.opm_cols.%s)", path, col[k], k)
					}
				}
				continue
			}
			get := func(k string) string {
				if i := idx[col[k]]; i < len(fld) {
					return strings.TrimSpace(fld[i])
				}
				return ""
			}
			n, err := strconv.ParseFloat(get("count"), 64)
			if err != nil {
				continue
			}
			ag := get("agency")
			o.AgencyName[ag] = get("agency_name")
			if m := get("month"); o.Month == "" {
				o.Month = m
			} else if m != o.Month {
				f.Close()
				return nil, fmt.Errorf("%s: snapshots %s and %s mixed; keep one month's file in opm_fwd", path, o.Month, m)
			}
			cty := get("county")
			if _, err := strconv.Atoi(cty); err != nil || len(cty) != 3 {
				o.Redacted[ag] += n
				continue
			}
			st, ok := stateFIPS[get("state")]
			if !ok {
				continue
			}
			c := st + cty
			if o.ByCounty[c] == nil {
				o.ByCounty[c] = map[string]float64{}
			}
			o.ByCounty[c][ag] += n
		}
		f.Close()
		if err := sc.Err(); err != nil {
			return nil, err
		}
	}
	if err := writeGob(cache, key, &o); err != nil {
		r.Logf("warning: could not cache OPM totals: %v", err)
	}
	return &o, nil
}

// ------------------------------------------------------------------ input seeds

// seed is a named site the plan lists. Locations come only from OpenStreetMap: a
// building with a matching name in the expected county; otherwise lat/lon stay blank.
type seed struct {
	name, agency, county string
	osm                  []string // building name fragments to look for
	area                 []string // exact names of a campus or base outline, tried first
}

var federalCampusSeeds = []seed{
	{"Pentagon", "Department of Defense", "51013", []string{"The Pentagon"}, []string{"The Pentagon"}},
	{"NIH Bethesda campus", "HHS / National Institutes of Health", "24031", []string{"Clinical Center"}, []string{"National Institutes of Health"}},
	{"Walter Reed National Military Medical Center", "Department of Defense", "24031", []string{"Walter Reed National Military Medical Center"}, []string{"Walter Reed National Military Medical Center", "Naval Support Activity Bethesda"}},
	{"FDA White Oak campus", "HHS / Food and Drug Administration", "24031", []string{"Food and Drug Administration"}, []string{"FDA White Oak Campus", "Federal Research Center"}},
	{"Suitland Federal Center", "Commerce / Census Bureau, NOAA", "24033", []string{"Census Bureau", "Suitland Federal Center"}, nil},
	{"USPTO Alexandria campus", "Commerce / Patent and Trademark Office", "51510", []string{"Patent and Trademark", "Madison Building"}, nil},
	{"Fort Belvoir", "Department of Defense", "51059", nil, []string{"Fort Belvoir"}},
	{"Joint Base Anacostia-Bolling", "Department of Defense", "11001", nil, []string{"Joint Base Anacostia-Bolling"}},
	{"Washington Navy Yard", "Department of Defense", "11001", nil, []string{"Washington Navy Yard"}},
	{"Joint Base Myer-Henderson Hall", "Department of Defense", "51013", nil, []string{"Joint Base Myer-Henderson Hall"}},
	{"NASA Goddard Space Flight Center", "NASA", "24033", []string{"Goddard Space Flight Center"}, []string{"Goddard Space Flight Center"}},
	{"NIST Gaithersburg", "Commerce / NIST", "24031", []string{"National Institute of Standards"}, []string{"National Institute of Standards and Technology"}},
	{"Beltsville Agricultural Research Center", "USDA", "24033", nil, []string{"Beltsville Agricultural Research Center"}},
	{"St. Elizabeths West campus", "Homeland Security", "11001", []string{"St. Elizabeths", "Coast Guard Headquarters"}, []string{"St. Elizabeth's Campus West"}},
	{"Silver Spring Metro Center", "Commerce / NOAA", "24031", []string{"Silver Spring Metro Center"}, nil},
}

var excludedFederalSeeds = []seed{
	{"NGA Campus East", "National Geospatial-Intelligence Agency", "51059", []string{"National Geospatial"}, []string{"National Geospatial-Intelligence Agency", "Fort Belvoir North Area"}},
	{"CIA Langley", "Central Intelligence Agency", "51059", []string{"Central Intelligence Agency", "Original Headquarters Building"}, nil},
	{"DIA headquarters (JBAB)", "Defense Intelligence Agency", "11001", []string{"Defense Intelligence"}, nil},
	{"FBI headquarters (J. Edgar Hoover Building)", "Federal Bureau of Investigation", "11001", []string{"J. Edgar Hoover"}, nil},
	{"FBI Washington Field Office", "Federal Bureau of Investigation", "11001", []string{"FBI Washington Field Office", "Federal Bureau of Investigation Washington Field Office"}, nil},
	{"Secret Service headquarters", "U.S. Secret Service", "11001", []string{"Secret Service"}, nil},
	{"ATF headquarters", "Bureau of Alcohol, Tobacco, Firearms and Explosives", "11001", []string{"Alcohol, Tobacco"}, nil},
	{"DEA headquarters", "Drug Enforcement Administration", "51013", []string{"Drug Enforcement"}, nil},
	{"ODNI Liberty Crossing", "Office of the Director of National Intelligence", "51059", []string{"Liberty Crossing"}, nil},
	{"Federal Reserve Board (Eccles Building)", "Federal Reserve Board", "11001", []string{"Eccles"}, nil},
	{"Supreme Court", "Judicial Branch", "11001", []string{"Supreme Court of the United States", "Supreme Court Building"}, nil},
	{"E. Barrett Prettyman Courthouse", "Judicial Branch", "11001", []string{"Prettyman"}, nil},
	{"Thurgood Marshall Federal Judiciary Building", "Judicial Branch", "11001", []string{"Thurgood Marshall"}, nil},
	{"Albert V. Bryan Courthouse", "Judicial Branch", "51510", []string{"Albert V. Bryan"}, nil},
	{"U.S. Courthouse Greenbelt", "Judicial Branch", "24033", nil, nil},
	{"White House Office (Eisenhower Executive Office Building)", "Executive Office of the President", "11001", []string{"Eisenhower Executive Office"}, nil},
	{"USPS headquarters (L'Enfant Plaza)", "U.S. Postal Service", "11001", []string{"Postal Service"}, nil},
	{"USPS Curseen-Morris processing and distribution center", "U.S. Postal Service", "11001", []string{"Curseen"}, nil},
	{"USPS Southern Maryland processing and distribution center", "U.S. Postal Service", "24033", nil, nil},
	{"USPS Northern Virginia processing and distribution center", "U.S. Postal Service", "51059", nil, nil},
	// OPM reports Defense Department civilians with a redacted duty station, so they
	// cannot be placed from OPM and LODES appears to lack them (Phase 5 report).
	{"Pentagon (DoD civilians)", "Department of Defense civilians", "51013", []string{"The Pentagon"}, []string{"The Pentagon"}},
	{"Mark Center (DoD civilians)", "Department of Defense civilians", "51510", []string{"Mark Center Building", "Washington Headquarters Services"}, nil},
	{"Fort Belvoir (DoD civilians)", "Department of Defense civilians", "51059", nil, []string{"Fort Belvoir"}},
	{"Washington Navy Yard (DoD civilians)", "Department of Defense civilians", "11001", nil, []string{"Washington Navy Yard"}},
	{"Joint Base Anacostia-Bolling (DoD civilians)", "Department of Defense civilians", "11001", nil, []string{"Joint Base Anacostia-Bolling"}},
	{"Walter Reed NMMC (DoD civilians)", "Department of Defense civilians", "24031", []string{"Walter Reed National Military Medical Center"}, []string{"Walter Reed National Military Medical Center", "Naval Support Activity Bethesda"}},
	{"Joint Base Andrews (DoD civilians)", "Department of Defense civilians", "24033", nil, []string{"Joint Base Andrews"}},
	{"Joint Base Myer-Henderson Hall (DoD civilians)", "Department of Defense civilians", "51013", nil, []string{"Joint Base Myer-Henderson Hall"}},
}

var militarySeeds = []seed{
	{"Pentagon", "", "51013", []string{"The Pentagon"}, []string{"The Pentagon"}},
	{"Fort Belvoir", "", "51059", nil, []string{"Fort Belvoir"}},
	{"Joint Base Anacostia-Bolling", "", "11001", nil, []string{"Joint Base Anacostia-Bolling"}},
	{"Washington Navy Yard", "", "11001", nil, []string{"Washington Navy Yard"}},
	{"Walter Reed National Military Medical Center", "", "24031", []string{"Walter Reed National Military Medical Center"}, []string{"Walter Reed National Military Medical Center", "Naval Support Activity Bethesda"}},
	{"Joint Base Andrews", "", "24033", nil, []string{"Joint Base Andrews"}},
	{"Joint Base Myer-Henderson Hall", "", "51013", nil, []string{"Joint Base Myer-Henderson Hall"}},
	{"Fort Lesley J. McNair", "", "11001", nil, []string{"Fort Lesley J. McNair"}},
}

// seedInput writes names (and OSM-found locations) into an input that has no rows
// yet. It never touches a file with rows in it.
func (r *Run) seedInput(name string, seeds []seed, loc *locator, row func(s seed, lat, lon, src string) []string) error {
	rows, err := r.Cfg.ReadInput(r.Inputs, name)
	if err != nil {
		return err
	}
	if len(rows) > 0 {
		return r.fillLocations(name, seeds, loc)
	}
	var out [][]string
	found := 0
	for _, s := range seeds {
		lat, lon, src := loc.find(s)
		if src != "" {
			found++
		}
		out = append(out, row(s, lat, lon, src))
	}
	p := r.Cfg.InputPath(r.Inputs, inputByName(name))
	r.Logf("seeded %s: %d names, %d located from OpenStreetMap", p, len(out), found)
	return writeCSV(p, inputByName(name).Header, out)
}

// locator finds seed sites in OpenStreetMap: a campus or base outline with exactly one
// of the seed's area names (case and punctuation aside; earlier names preferred), else
// the largest building whose name contains one of its fragments. Both must lie in the
// seed's county.
type locator struct {
	fp *footprints
	na *namedAreas
	ix *blockIndex
}

func normName(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			b.WriteRune(r)
			space = false
		case r == '\'' || r == '\u2019' || r == '.':
			// St. Elizabeth's = St Elizabeths
		default:
			space = true
		}
	}
	return b.String()
}

func (l *locator) find(s seed) (lat, lon, src string) {
	if l == nil {
		return "", "", ""
	}
	// Names in order of preference; among outlines with the same name, the largest.
	for _, name := range s.area {
		if l.na == nil {
			break
		}
		want := normName(name)
		best := -1
		for i, a := range l.na.A {
			if normName(a.Name) != want {
				continue
			}
			if b := l.ix.At(a.Lon, a.Lat); b == "" || b[:5] != s.county {
				continue
			}
			if best < 0 || a.Area > l.na.A[best].Area {
				best = i
			}
		}
		if best >= 0 {
			a := l.na.A[best]
			return strconv.FormatFloat(a.Lat, 'f', 6, 64), strconv.FormatFloat(a.Lon, 'f', 6, 64),
				fmt.Sprintf("OpenStreetMap %s %s %q (centroid of the campus outline, %.0f ha; check it)", a.ID, a.Kind, a.Name, a.Area/1e4)
		}
	}
	return locateByName(l.fp, s)
}

// fillLocations fills lat, lon and location_source for rows whose lat and lon are both
// blank and whose name is a seed's, leaving every other cell as the user has it.
func (r *Run) fillLocations(name string, seeds []seed, loc *locator) error {
	path := r.Cfg.InputPath(r.Inputs, inputByName(name))
	recs, err := readCSVRecords(path)
	if err != nil || len(recs) < 2 {
		return err
	}
	hdr := recs[0]
	col := func(n string) int { return slices.Index(hdr, n) }
	nameCol := col("site_name")
	if nameCol < 0 {
		nameCol = col("installation")
	}
	lat, lon, src := col("lat"), col("lon"), col("location_source")
	if nameCol < 0 || lat < 0 || lon < 0 || src < 0 {
		return nil
	}
	byName := map[string]seed{}
	for _, s := range seeds {
		byName[s.name] = s
	}
	filled := 0
	for _, rec := range recs[1:] {
		if len(rec) <= max(lat, lon, src, nameCol) || strings.TrimSpace(rec[lat]) != "" || strings.TrimSpace(rec[lon]) != "" {
			continue
		}
		s, ok := byName[rec[nameCol]]
		if !ok {
			continue
		}
		if a, o, how := loc.find(s); how != "" {
			rec[lat], rec[lon], rec[src] = a, o, how
			filled++
		}
	}
	if filled == 0 {
		return nil
	}
	r.Logf("%s: located %d rows that had no lat/lon, from OpenStreetMap", path, filled)
	return writeCSV(path, hdr, recs[1:])
}

func (r *Run) seedFederal(loc *locator) error {
	err := r.seedInput("federal_campuses.csv", federalCampusSeeds, loc, func(s seed, lat, lon, src string) []string {
		return []string{s.name, s.agency, lat, lon, src, "", "", "", ""}
	})
	if err != nil {
		return err
	}
	err = r.seedInput("excluded_federal.csv", excludedFederalSeeds, loc, func(s seed, lat, lon, src string) []string {
		return []string{s.name, s.agency, lat, lon, src, "", "", ""}
	})
	if err != nil {
		return err
	}
	return r.seedInput("military.csv", militarySeeds, loc, func(s seed, lat, lon, src string) []string {
		return []string{s.name, lat, lon, src, "", "", ""}
	})
}

// --------------------------------------------------------------------- phase 5

func (r *Run) federal(st *stage, loc *locator) error {
	c := r.Cfg
	t := st.t
	if err := r.seedFederal(loc); err != nil {
		return err
	}
	opm, err := r.loadOPM()
	if err != nil {
		return err
	}
	st.opm = opm

	// --- 5a: evidence on placement.
	st.section("5a Federal placement: evidence")
	if opm == nil {
		st.note("No OPM file: the county comparison is skipped.")
	} else {
		st.note(fmt.Sprintf("OPM Federal Workforce Data, snapshot %s.", opm.Month))
		var red []string
		var redTotal float64
		for _, ag := range sortedKeys(opm.Redacted) {
			if opm.Redacted[ag] >= 1000 {
				red = append(red, fmt.Sprintf("%s %s %.0f", ag, opm.AgencyName[ag], opm.Redacted[ag]))
			}
			redTotal += opm.Redacted[ag]
		}
		st.note(fmt.Sprintf("%.0f civilians nationally have no usable duty station (redacted or invalid), so OPM cannot place them: %s. Defense civilians at the Pentagon, Fort Belvoir, the Navy Yard and other installations are therefore missing from OPM's county totals; excluded_federal.csv has rows for them.", redTotal, strings.Join(red, "; ")))
		st.md.WriteString("\n| county | LODES JT04 | OPM located | OPM / LODES | JT04 on top 3 blocks |\n|---|---|---|---|---|\n")
		for _, cty := range c.StudyCounties {
			var lodes float64
			for i, id := range t.IDs {
				if id[:5] == cty {
					lodes += st.raw.Col("JT04_C000")[i]
				}
			}
			var top float64
			for _, id := range topN(st.raw, "JT04_C000", 3, func(i int) bool { return st.raw.IDs[i][:5] == cty }) {
				top += st.raw.Get(id, "JT04_C000")
			}
			o := opm.county(cty)
			ratio := "-"
			if lodes > 0 {
				ratio = fmt.Sprintf("%.2f", o/lodes)
			}
			fmt.Fprintf(&st.md, "| %s | %.0f | %.0f | %s | %.0f%% |\n", cty, lodes, o, ratio, 100*top/math.Max(lodes, 1))
		}
	}
	st.note(r.iolpStatus())
	iolp, err := r.loadIOLP()
	if err != nil {
		return err
	}
	cover, err := r.federalCoverage(st, iolp, opm)
	if err != nil {
		return err
	}
	decision := "not decided (federal.replace_lodes_placement is null): LODES federal placement is kept"
	if p := c.Federal.ReplaceLODESPlacement; p != nil && *p {
		decision = "replace: federal placement is rebuilt from buildings (5c)"
	} else if p != nil {
		decision = "keep: LODES federal placement stays; only missing agencies are added"
	}
	st.note("Decision: " + decision + ".")
	st.note("Recommendation: " + cover + ".")

	// --- 5b: the sites, and what LODES already has on their blocks (so an added
	// headcount does not double what LODES placed).
	st.section("5b Federal sites")
	for _, name := range []string{"federal_campuses.csv", "excluded_federal.csv", "military.csv", "non_ui_employers.csv"} {
		rows, err := c.ReadInput(r.Inputs, name)
		if err != nil {
			return err
		}
		var lines []string
		for _, row := range rows {
			lat, ok1, _ := row.Num("lat")
			lon, ok2, _ := row.Num("lon")
			if !ok1 || !ok2 {
				continue
			}
			b := st.ix.At(lon, lat)
			if b == "" {
				lines = append(lines, fmt.Sprintf("%s: outside the table's blocks", firstNonEmpty(row["site_name"], row["installation"])))
				continue
			}
			lines = append(lines, fmt.Sprintf("%s: block %s has %.0f LODES federal jobs of %.0f (within 200 m: %.0f of %.0f)", firstNonEmpty(row["site_name"], row["installation"]), b, st.raw.Get(b, "JT04_C000"), st.raw.Get(b, "JT00_C000"), r.nearSum(st, lon, lat, "JT04_C000"), r.nearSum(st, lon, lat, "JT00_C000")))
		}
		if len(lines) == 0 {
			st.note(name + ": no located rows yet.")
			continue
		}
		st.note(name + ":")
		for _, l := range lines {
			st.note("  " + l)
		}
	}

	// --- 5c: rebuild placement, only when decided.
	if p := c.Federal.ReplaceLODESPlacement; p != nil && *p {
		st.section("5c Federal placement rebuilt")
		if err := r.replaceFederal(st, opm); err != nil {
			return err
		}
	}

	// --- 5d, 5e: additions.
	st.section("5d Agencies OPM leaves out")
	if err := r.addSites(st, "excluded_federal.csv", "site_name", "headcount", "source", "5d", []string{colJobs, colJobsFed, "JOBS_FIXED"}); err != nil {
		return err
	}
	st.section("5e Military")
	if err := r.addSites(st, "military.csv", "installation", "active_duty_headcount", "source", "5e", []string{colJobs, "JOBS_MILITARY", "JOBS_FIXED"}); err != nil {
		return err
	}

	// --- 5f: changes after the LODES year.
	st.section("5f Federal changes after the LODES year")
	if c.TargetYear <= c.LODES.Year {
		st.note(fmt.Sprintf("target_year %d is not after the LODES year %d: federal_2025_adjustments.csv is not applied.", c.TargetYear, c.LODES.Year))
		return nil
	}
	return r.addSites(st, "federal_2025_adjustments.csv", "site_name", "headcount_delta", "source", "5f", []string{colJobs, colJobsFed})
}

// addSites adds each row's headcount at its location. Rows without a headcount are
// skipped (not filled in yet); a filled row must have a location, source and
// confidence.
func (r *Run) addSites(st *stage, name, nameCol, countCol, srcCol, phase string, fields []string) error {
	rows, err := r.Cfg.ReadInput(r.Inputs, name)
	if err != nil {
		return err
	}
	var added float64
	var n, blank int
	for _, row := range rows {
		v, ok, err := row.Num(countCol)
		if err != nil {
			return fmt.Errorf("%s line %s: %w", name, row["_line"], err)
		}
		if !ok {
			blank++
			continue
		}
		lat, ok1, err1 := row.Num("lat")
		lon, ok2, err2 := row.Num("lon")
		if err := firstErr(err1, err2); err != nil || !ok1 || !ok2 {
			return fmt.Errorf("%s line %s: %s has a %s but no usable lat/lon", name, row["_line"], row[nameCol], countCol)
		}
		if !validConfidence(row["confidence"]) || row[srcCol] == "" {
			return fmt.Errorf("%s line %s: %s and confidence (high|med|low) are required", name, row["_line"], srcCol)
		}
		b := st.ix.At(lon, lat)
		if b == "" {
			return fmt.Errorf("%s line %s: %s is not inside any block in the table", name, row["_line"], row[nameCol])
		}
		for _, f := range fields {
			d := v
			if f == "JOBS_FIXED" && d < 0 {
				continue // a reduction is not a placed job
			}
			if d < 0 && st.t.Get(b, f)+d < 0 {
				return fmt.Errorf("%s line %s: %s %+.0f would take block %s's %s below zero", name, row["_line"], row[nameCol], d, b, f)
			}
			err := st.l.Adjust(st.t, Entry{Block: b, Phase: phase, Field: f, Delta: d,
				Reason: fmt.Sprintf("%s: %s", strings.TrimSuffix(name, ".csv"), row[nameCol]), Source: row[srcCol], Confidence: row["confidence"]})
			if err != nil {
				return err
			}
		}
		added += v
		n++
	}
	st.note(fmt.Sprintf("%s: %d rows applied, %+.0f jobs; %d rows have no %s yet.", name, n, added, blank, countCol))
	return nil
}

// replaceFederal rebuilds federal placement per county: OPM's located civilians spread
// over the county's federal sites, known headcounts first and the rest by floor area,
// replacing LODES's JT04 placement.
func (r *Run) replaceFederal(st *stage, opm *opmTotals) error {
	if opm == nil {
		return fmt.Errorf("replace_lodes_placement is true but there is no OPM file")
	}
	rows, err := r.Cfg.ReadInput(r.Inputs, "federal_campuses.csv")
	if err != nil {
		return err
	}
	type site struct {
		name, block, conf, src string
		sqft, known            float64
		hasKnown               bool
	}
	byCounty := map[string][]site{}
	var calib []string
	for _, row := range rows {
		if isDefense(row["agency"]) {
			continue // OPM cannot place Defense civilians; 5d adds them
		}
		lat, ok1, _ := row.Num("lat")
		lon, ok2, _ := row.Num("lon")
		if !ok1 || !ok2 {
			continue
		}
		b := st.ix.At(lon, lat)
		if b == "" || !r.Cfg.InStudyArea(b) {
			continue
		}
		s := site{name: row["site_name"], block: b, conf: row["confidence"], src: row["headcount_source"]}
		s.sqft, _, _ = row.Num("sq_ft")
		s.known, s.hasKnown, _ = row.Num("known_headcount")
		if s.hasKnown && s.sqft > 0 {
			calib = append(calib, fmt.Sprintf("%s %.0f sq ft per worker", s.name, s.sqft/s.known))
		}
		byCounty[b[:5]] = append(byCounty[b[:5]], s)
	}
	iolp, err := r.loadIOLP()
	if err != nil {
		return err
	}
	for _, x := range iolp {
		if x.Occupied() <= 0 {
			continue
		}
		b := st.ix.At(x.Lon, x.Lat)
		if b == "" || !r.Cfg.InStudyArea(b) {
			continue
		}
		byCounty[b[:5]] = append(byCounty[b[:5]], site{name: "IOLP " + x.ID, block: b, conf: "med", sqft: x.Occupied()})
	}
	if len(calib) > 0 {
		st.note(fmt.Sprintf("Implied floor area per worker at sites with known headcounts (config usf_per_worker %.0f): %s.", r.Cfg.Federal.USFPerWorker, strings.Join(calib, "; ")))
	}
	if iolp == nil {
		st.note("No IOLP buildings, so only federal_campuses.csv sites receive jobs.")
	}
	src := "OPM Federal Workforce Data " + opm.Month
	for _, cty := range r.Cfg.StudyCounties {
		total := math.Round(opm.county(cty))
		sites := byCounty[cty]
		if len(sites) == 0 {
			st.note(fmt.Sprintf("%s: no located non-Defense federal sites; LODES placement kept.", cty))
			continue
		}
		// Remove LODES's placement.
		var removed float64
		for i, id := range st.t.IDs {
			if id[:5] != cty {
				continue
			}
			v := st.t.Col(colJobsFed)[i]
			if v <= 0 {
				continue
			}
			for _, f := range []string{colJobs, colJobsFed} {
				if err := st.l.Adjust(st.t, Entry{Block: id, Phase: "5c", Field: f, Delta: -v, Reason: "remove LODES federal placement (rebuilt from sites)", Source: "LODES JT04", Confidence: "med"}); err != nil {
					return err
				}
			}
			removed += v
		}
		// Known headcounts first, then the rest by floor area.
		var known float64
		weights := map[string]float64{}
		fixed := map[string]float64{}
		for _, s := range sites {
			if s.hasKnown {
				fixed[s.block] += s.known
				known += s.known
			} else if s.sqft > 0 {
				weights[s.block] += s.sqft
			}
		}
		rest := math.Max(total-known, 0)
		spread := map[string]float64{}
		if rest > 0 {
			if len(weights) == 0 {
				return fmt.Errorf("%s: %.0f OPM civilians beyond known headcounts, but no site there has sq_ft to spread them by", cty, rest)
			}
			if spread, err = largestRemainder(rest, weights); err != nil {
				return err
			}
		}
		for _, part := range []struct {
			m      map[string]float64
			reason string
			fix    bool
		}{{fixed, "known headcount at federal site", true}, {spread, "OPM county total less known headcounts, by site floor area", false}} {
			for _, b := range sortedKeys(part.m) {
				for _, f := range []string{colJobs, colJobsFed} {
					if err := st.l.Adjust(st.t, Entry{Block: b, Phase: "5c", Field: f, Delta: part.m[b], Reason: part.reason, Source: src, SourceDate: opm.Month, Confidence: "med"}); err != nil {
						return err
					}
				}
				if part.fix {
					if err := st.l.Adjust(st.t, Entry{Block: b, Phase: "5c", Field: "JOBS_FIXED", Delta: part.m[b], Reason: part.reason, Source: src, SourceDate: opm.Month, Confidence: "med"}); err != nil {
						return err
					}
				}
			}
		}
		st.note(fmt.Sprintf("%s: removed %.0f LODES federal jobs; placed %.0f (OPM %s located civilians, %.0f at known headcounts).", cty, removed, math.Max(total, known), opm.Month, known))
	}
	return nil
}

func isDefense(agency string) bool {
	a := strings.ToLower(agency)
	for _, k := range []string{"defense", "army", "navy", "air force", "marine", "dod"} {
		if strings.Contains(a, k) {
			return true
		}
	}
	return false
}

// iolpStatus says whether IOLP can be used.
func (r *Run) iolpStatus() string {
	files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "gsa_iolp")))
	if !hasData(files) {
		return "GSA IOLP: only the catalog's metadata record is in raw/manual/gsa_iolp (no properties), so no federal building layer beyond federal_campuses.csv. See outputs/acquire_report.md."
	}
	if len(r.Cfg.Federal.IOLPCols) == 0 {
		var names []string
		for _, f := range files {
			names = append(names, filepath.Base(f))
		}
		slices.Sort(names)
		return "GSA IOLP files are present (" + strings.Join(names, ", ") + ") but federal.iolp_cols is empty: inspect their columns and map them before Phase 5 uses them."
	}
	b, err := r.loadIOLP()
	if err != nil {
		return "GSA IOLP: " + err.Error()
	}
	var known int
	for _, x := range b {
		if x.VacantKnown {
			known++
		}
	}
	return fmt.Sprintf("GSA IOLP: %d buildings with coordinates (vacancy known for %d; elsewhere all rentable area counts as occupied). IOLP has no agency or tenant field, and agency-owned campuses are not in it.", len(b), known)
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// federalCoverage measures, per county, how much of LODES's federal employment sits on
// or next to a known federal building (IOLP or a located input site), and how IOLP's
// floor area compares with OPM's workers. It writes the table and returns the
// recommendation the numbers support.
func (r *Run) federalCoverage(st *stage, iolp []iolpBuilding, opm *opmTotals) (string, error) {
	c := r.Cfg
	sites, _ := r.federalSites()
	if len(sites) == 0 {
		return "keep (false): no federal buildings are known yet, so there is nothing to rebuild placement from", nil
	}
	pts := make([]geo.XY, len(sites))
	for i, s := range sites {
		pts[i] = geo.ToUTM(s.Pt[0], s.Pt[1])
	}
	onSite := map[string]bool{}
	for _, s := range sites {
		if b := st.ix.At(s.Pt[0], s.Pt[1]); b != "" {
			onSite[b] = true
		}
	}
	// Campuses located from an OSM outline cover every block whose internal point is
	// inside the outline, not just the block at the centroid.
	for _, cp := range r.campusOutlines() {
		for _, id := range st.raw.IDs {
			if cp.Contains(st.b.Pt[id]) {
				onSite[id] = true
			}
		}
	}
	const near = 200.0 // m: a campus's workers can sit on the blocks around its point
	rsf := map[string]float64{}
	nb := map[string]int{}
	for _, x := range iolp {
		if b := st.ix.At(x.Lon, x.Lat); b != "" {
			rsf[b[:5]] += x.Occupied()
			nb[b[:5]]++
		}
	}
	st.md.WriteString("\n| county | IOLP buildings | IOLP occupied RSF | LODES JT04 | share of JT04 inside a located campus outline, on a federal site's block, or within 200 m of one | RSF per OPM located worker |\n|---|---|---|---|---|---|\n")
	var worst []string
	for _, cty := range c.StudyCounties {
		var all, covered float64
		for i, id := range st.raw.IDs {
			v := st.raw.Col("JT04_C000")[i]
			if id[:5] != cty || v <= 0 {
				continue
			}
			all += v
			if onSite[id] {
				covered += v
				continue
			}
			p := geo.ToUTM(st.b.Pt[id][0], st.b.Pt[id][1])
			for _, q := range pts {
				if geo.Dist(p, q) <= near {
					covered += v
					break
				}
			}
		}
		share := covered / max(all, 1)
		per := "-"
		if opm != nil && opm.county(cty) > 0 {
			per = fmt.Sprintf("%.0f", rsf[cty]/opm.county(cty))
		}
		fmt.Fprintf(&st.md, "| %s | %d | %.0f | %.0f | %.0f%% | %s |\n", cty, nb[cty], rsf[cty], all, 100*share, per)
		if all >= 1000 && share < 0.6 {
			worst = append(worst, fmt.Sprintf("%s (%.0f%%)", cty, 100*share))
		}
	}
	r.uncoveredFederal(st, onSite, pts)
	st.note("RSF per OPM worker is only indicative: OPM's county total includes workers on agency-owned campuses that IOLP does not list, and IOLP rentable area includes common space.")
	if len(worst) == 0 {
		return "keep (false). In every county with 1,000+ LODES federal jobs, at least 60% of them sit on or within 200 m of a known federal building, so LODES's placement agrees with where the buildings are; the gaps are agencies and workers LODES lacks altogether, which 5d adds", nil
	}
	return "look at " + strings.Join(worst, ", ") + " before deciding: there, under 60% of LODES federal jobs sit on or near a known federal building (IOLP plus your located campuses). Locate the missing campuses in federal_campuses.csv first; if the share stays low, replace (true) moves those counties' federal jobs onto buildings by floor area", nil
}

// locateByName finds the largest OSM building in the seed's county whose name contains
// one of its fragments. Parking, hotels and schools are skipped unless the fragment
// names one: "Goddard" should not find a middle school.
func locateByName(fp *footprints, s seed) (lat, lon, src string) {
	if fp == nil {
		return "", "", ""
	}
	best, bestA := -1, 0.0
	for i, b := range fp.B {
		if b.Name == "" || fp.Block[i][:5] != s.county {
			continue
		}
		name := strings.ToLower(b.Name)
		for _, frag := range s.osm {
			frag = strings.ToLower(frag)
			if !strings.Contains(name, frag) || floorArea(b) <= bestA || buildingClass(b.Kind) == "none" {
				continue
			}
			if slices.ContainsFunc([]string{"parking", "garage", "hotel", "hilton", "marriott", "school"}, func(w string) bool {
				return strings.Contains(name, w) && !strings.Contains(frag, w)
			}) {
				continue
			}
			best, bestA = i, floorArea(b)
		}
	}
	if best < 0 {
		return "", "", ""
	}
	b := fp.B[best]
	return strconv.FormatFloat(b.Lat, 'f', 6, 64), strconv.FormatFloat(b.Lon, 'f', 6, 64),
		fmt.Sprintf("OpenStreetMap %s %q (largest building with that name; check it)", b.ID, b.Name)
}

var osmRef = regexp.MustCompile(`OpenStreetMap ([wr]\d+) `)

// campusOutlines are the OSM outlines the input CSVs' sites were located from, as cited
// in their location_source.
func (r *Run) campusOutlines() []Polygon {
	if r.areas == nil {
		return nil
	}
	ids := map[string]bool{}
	for _, name := range []string{"federal_campuses.csv", "excluded_federal.csv", "military.csv"} {
		rows, err := r.Cfg.ReadInput(r.Inputs, name)
		if err != nil {
			continue
		}
		for _, row := range rows {
			if m := osmRef.FindStringSubmatch(row["location_source"]); m != nil {
				ids[m[1]] = true
			}
		}
	}
	var out []Polygon
	for _, a := range r.areas.A {
		if ids[a.ID] && len(a.Rings) > 0 {
			out = append(out, Polygon(a.Rings))
		}
	}
	return out
}

// uncoveredFederal lists the biggest LODES federal blocks that no known site covers,
// with what OpenStreetMap has there, so the missing campus can be named and added.
func (r *Run) uncoveredFederal(st *stage, onSite map[string]bool, sites []geo.XY) {
	type blk struct {
		id string
		v  float64
	}
	var list []blk
	for i, id := range st.raw.IDs {
		v := st.raw.Col("JT04_C000")[i]
		if v < 500 || onSite[id] || !r.Cfg.InStudyArea(id) {
			continue
		}
		p := geo.ToUTM(st.b.Pt[id][0], st.b.Pt[id][1])
		near := false
		for _, q := range sites {
			if geo.Dist(p, q) <= 200 {
				near = true
				break
			}
		}
		if !near {
			list = append(list, blk{id, v})
		}
	}
	if len(list) == 0 {
		return
	}
	sort.Slice(list, func(i, j int) bool { return list[i].v > list[j].v })
	st.md.WriteString("\nLargest LODES federal blocks (500+ jobs) not covered by a known site, and what OpenStreetMap has there. A campus named here can be added to federal_campuses.csv (its outline then covers its blocks):\n\n| block | LODES JT04 | of all jobs | OSM area containing the block's centre | nearest named OSM building |\n|---|---|---|---|---|\n")
	for k, b := range list {
		if k == 20 {
			break
		}
		pt := st.b.Pt[b.id]
		in := ""
		if r.areas != nil {
			best := -1
			for i, a := range r.areas.A {
				if (best < 0 || a.Area < r.areas.A[best].Area) && Polygon(a.Rings).Contains(pt) {
					best = i
				}
			}
			if best >= 0 {
				a := r.areas.A[best]
				in = fmt.Sprintf("%s %s %q", a.ID, a.Kind, a.Name)
			}
		}
		near := ""
		if fp := st.fp; fp != nil {
			bd := 300.0
			for _, x := range fp.B {
				if x.Name == "" || math.Abs(x.Lat-pt[1]) > 0.004 || math.Abs(x.Lon-pt[0]) > 0.005 {
					continue
				}
				if d := dist(pt, [2]float64{x.Lon, x.Lat}); d < bd {
					bd, near = d, fmt.Sprintf("%s %q (%.0f m)", x.ID, x.Name, d)
				}
			}
		}
		fmt.Fprintf(&st.md, "| %s | %.0f | %.0f | %s | %s |\n", b.id, b.v, st.raw.Get(b.id, "JT00_C000"), mdEsc(in), mdEsc(near))
	}
}

// nearSum totals a raw column over blocks whose internal point is within 200 m of a
// point: what LODES already places around a site, so an added headcount is not counted
// twice.
func (r *Run) nearSum(st *stage, lon, lat float64, col string) float64 {
	p := [2]float64{lon, lat}
	var s float64
	for i, id := range st.raw.IDs {
		q := st.b.Pt[id]
		if math.Abs(q[1]-lat) > 0.003 || math.Abs(q[0]-lon) > 0.004 {
			continue
		}
		if dist(p, q) <= 200 {
			s += st.raw.Col(col)[i]
		}
	}
	return s
}
