package layer

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Input is one user-edited CSV. Every number the pipeline did not compute from a
// downloaded source comes from one of these, with its source and confidence beside it.
// Files keyed by lat/lon live directly under the inputs directory and carry over to the
// next block vintage; files keyed by block GEOID live under inputs/<vintage>/.
type Input struct {
	Name       string
	PerVintage bool
	Phase      string
	Header     []string
	Doc        string
}

var Inputs = []Input{
	{Name: "lump_registry.csv", PerVintage: true, Phase: "3, 4",
		Header: []string{"block_geoid", "employer_name", "employer_type", "nces_lea_id", "ipeds_unitid", "sector_col",
			"jobs_in_lump", "jobs_to_reallocate", "central_office_keep", "action", "notes", "source", "confidence"},
		Doc: "Blocks holding a multi-site employer's jobs. Phase 3 seeds block_geoid, sector_col, jobs_in_lump and a suggested employer_name. You set employer_type (school_district|college|county_gov|state_gov|other), the NCES LEA or IPEDS id, jobs_to_reallocate, central_office_keep and action (reallocate|keep|investigate)."},
	{Name: "college_campus_split.csv", Phase: "4b",
		Header: []string{"ipeds_unitid", "campus_name", "lat", "lon", "share_staff", "share_enrollment", "source", "confidence"},
		Doc:    "Campuses of institutions IPEDS reports as one unit (NOVA, Montgomery College, GMU, UDC...). Shares per unitid must sum to 1; take them from the institution's campus fact sheets."},
	{Name: "federal_campuses.csv", Phase: "5b",
		Header: []string{"site_name", "agency", "lat", "lon", "location_source", "sq_ft", "known_headcount", "headcount_source", "confidence"},
		Doc:    "Agency-owned federal sites missing from GSA IOLP (Pentagon, NIH Bethesda, ...). Fill or verify sq_ft and known_headcount."},
	{Name: "excluded_federal.csv", Phase: "5d",
		Header: []string{"site_name", "agency", "lat", "lon", "location_source", "headcount", "source", "confidence"},
		Doc:    "Federal employers OPM's data leaves out (intelligence agencies, Federal Reserve Board, courts, USPS...). Headcounts are yours to supply."},
	{Name: "military.csv", Phase: "5e",
		Header: []string{"installation", "lat", "lon", "location_source", "active_duty_headcount", "source", "confidence"},
		Doc:    "Active-duty military by installation; not in LODES."},
	{Name: "federal_2025_adjustments.csv", Phase: "5f",
		Header: []string{"site_name", "agency", "lat", "lon", "headcount_delta", "effective_date", "source", "confidence"},
		Doc:    "Known downsizing or relocation after the LODES year. Applied only when target_year is later than the LODES year."},
	{Name: "non_ui_employers.csv", Phase: "6",
		Header: []string{"site_name", "category", "lat", "lon", "location_source", "headcount", "source", "confidence"},
		Doc:    "Employers outside unemployment-insurance coverage: international organizations, embassies, Congress and the Capitol complex, railroads."},
	{Name: "validation_employers.csv", Phase: "9",
		Header: []string{"employer_name", "lat", "lon", "radius_m", "known_headcount", "source", "confidence"},
		Doc:    "Known major-employer headcounts to spot-check the final layer against; jobs within radius_m of the point are compared."},
}

// InputPath is where an input lives.
func (c *Config) InputPath(dir string, in Input) string {
	if in.PerVintage {
		return filepath.Join(dir, c.Vintage, in.Name)
	}
	return filepath.Join(dir, in.Name)
}

func inputByName(name string) Input {
	i := slices.IndexFunc(Inputs, func(in Input) bool { return in.Name == name })
	if i < 0 {
		panic("no input " + name)
	}
	return Inputs[i]
}

// EnsureInputs creates any input file that does not exist yet, with its header only,
// and rewrites the inputs README. It never touches a file that exists: those hold the
// user's numbers.
func (c *Config) EnsureInputs(dir string, logf func(string, ...any)) error {
	if err := os.MkdirAll(filepath.Join(dir, c.Vintage), 0o755); err != nil {
		return err
	}
	for _, in := range Inputs {
		p := c.InputPath(dir, in)
		if _, err := os.Stat(p); err == nil {
			// A file with only a header from an older version gets the new header; one
			// with rows is the user's and is never rewritten.
			rows, err := readRows(p, nil)
			if err != nil || len(rows) > 0 {
				continue
			}
			if hdr, _ := readHeader(p); slices.Equal(hdr, in.Header) {
				continue
			}
			if err := writeCSV(p, in.Header, nil); err != nil {
				return err
			}
			logf("updated the header of %s (it had no rows)", p)
			continue
		}
		if err := writeCSV(p, in.Header, nil); err != nil {
			return err
		}
		logf("created %s (header only)", p)
	}
	var b strings.Builder
	b.WriteString("# Layer inputs\n\nUser-edited CSVs read by `loopy layer`. Written by `loopy layer -phase 1` with headers only;\n")
	b.WriteString("the pipeline seeds names and locations where the plan says to, but never numbers. Every row needs\n")
	b.WriteString("`source` and `confidence` (high|med|low). Files in a vintage subdirectory are keyed by that\nvintage's block GEOIDs; the rest are keyed by lat/lon and carry over to the next Census.\n\n")
	b.WriteString("## Locations\n\nRows the pipeline seeds get lat/lon from OpenStreetMap, read from the same extracts as `loopy fetch osm`:\n\n")
	b.WriteString("- Campuses and bases (NIH, Fort Belvoir, Goddard, Joint Base Andrews...) are located at the centroid of the OSM outline with exactly that name, mapped as landuse, military, amenity, office or government areas (multipolygon or boundary relations included). A campus spans many blocks: the Phase 5 placement test counts every block inside the outline as on the campus, while a headcount you enter goes to the block holding the centroid.\n")
	b.WriteString("- Single-building sites (courthouses, headquarters) are located at the largest OSM building whose name contains the site's name.\n")
	b.WriteString("- Either way the match must lie in the expected county. `location_source` cites the OSM element (w = way, r = relation) so it can be checked at openstreetmap.org/way/ID or /relation/ID.\n")
	b.WriteString("- Blank lat/lon means OSM had no match: fill it by hand. Each run also fills blank lat/lon of seeded names in files you have already edited, and never changes a location you entered.\n")
	b.WriteString("- Locations added by hand (2026-10-13: the DC VA Medical Center, the Capitol grounds and the Fairfax County Government Center in federal_campuses.csv; the Mark Center, ATF, DEA, ODNI, the Greenbelt courthouse and three USPS processing plants in excluded_federal.csv) come from a web search: `location_source` names the page each address came from, and the coordinates are that address run through the U.S. Census Geocoder (geocoding.geo.census.gov, Public_AR_Current benchmark), which interpolates along the street, so the point can sit at the curb rather than on the building. Exceptions are noted in the row: ODNI's private campus road has no Census address ranges, so the OSM building tagged with that address is used; the Capitol is the National Geodetic Survey point of the Statue of Freedom. The two USPS plant addresses marked UNVERIFIED come from third-party listings and should be confirmed.\n")
	b.WriteString("- USPS facilities could also come from USPS itself: the Web Tools Post Office Locator V2 API (needs USPS to grant extra permissions to a Web Tools user ID; it covers retail post offices, likely not processing plants) or the paid PostalPro Post Office and blue collection box datasets (postalpro.usps.com/gis). Neither is wired in.\n\n")
	b.WriteString("The pipeline never seeds a number: headcounts, square feet and shares are yours, each with its source and confidence.\n\n")
	b.WriteString("| file | phase | what |\n|---|---|---|\n")
	for _, in := range Inputs {
		name := in.Name
		if in.PerVintage {
			name = "<vintage>/" + name
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s |\n", name, in.Phase, in.Doc)
	}
	return os.WriteFile(filepath.Join(dir, "README.md"), []byte(b.String()), 0o644)
}

// Row is one input row by column name.
type Row map[string]string

// Num parses a numeric cell. Blank is (0, false, nil): not filled in yet.
func (r Row) Num(col string) (float64, bool, error) {
	s := strings.TrimSpace(r[col])
	if s == "" {
		return 0, false, nil
	}
	v, err := strconv.ParseFloat(strings.ReplaceAll(s, ",", ""), 64)
	if err != nil {
		return 0, false, fmt.Errorf("%s %q: %w", col, s, err)
	}
	return v, true, nil
}

// ReadInput reads an input, checking its header has every column the pipeline uses.
// Extra columns are allowed (notes of the user's own).
func (c *Config) ReadInput(dir, name string) ([]Row, error) {
	in := inputByName(name)
	return readRows(c.InputPath(dir, in), in.Header)
}

func readRows(path string, need []string) ([]Row, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	hdr, err := r.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	for i := range hdr {
		hdr[i] = strings.TrimSpace(strings.TrimPrefix(hdr[i], "\uFEFF"))
	}
	for _, n := range need {
		if !slices.Contains(hdr, n) {
			return nil, fmt.Errorf("%s: no %q column (want %v)", path, n, need)
		}
	}
	var out []Row
	for line := 2; ; line++ {
		rec, err := r.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		row := Row{"_line": strconv.Itoa(line)}
		empty := true
		for i, v := range rec {
			if i < len(hdr) {
				row[hdr[i]] = strings.TrimSpace(v)
				empty = empty && strings.TrimSpace(v) == ""
			}
		}
		if !empty {
			out = append(out, row)
		}
	}
}

func readHeader(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return csv.NewReader(f).Read()
}

// readCSVRecords reads a CSV whole, header first, every row padded to the header's
// width so cells can be filled in place.
func readCSVRecords(path string) ([][]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	r := csv.NewReader(f)
	r.FieldsPerRecord = -1
	recs, err := r.ReadAll()
	if err != nil || len(recs) == 0 {
		return recs, err
	}
	for i := range recs {
		for len(recs[i]) < len(recs[0]) {
			recs[i] = append(recs[i], "")
		}
	}
	return recs, nil
}

// writeCSV writes header + rows atomically.
func writeCSV(path string, header []string, rows [][]string) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	f, err := os.Create(path + ".part")
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write(header)
	_ = w.WriteAll(rows)
	if err := errors.Join(w.Error(), f.Close()); err != nil {
		return err
	}
	return os.Rename(path+".part", path)
}
