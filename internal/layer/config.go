// Package layer builds the corrected block-level people layer: residents, jobs and
// students per Census block, starting from LODES and the decennial counts and changing
// them only through an adjustment ledger, so final = raw + Σ ledger deltas always holds.
//
// Every value that changes with a data release lives in the layer config (layer.json),
// not in code: when the 2030 blocks and LODES9 arrive, a new config file is the rerun.
// The phases follow LODES_CORRECTIONS_PLAN.md; `loopy -h layer` is the user's guide.
package layer

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type Config struct {
	// Vintage is the decennial block geography ("2020"). Its last two digits are the
	// TIGER field suffix (GEOID20, POP20, ...), and data/layer/<Vintage> holds the run.
	Vintage string `json:"vintage"`
	// TigerURL is the per-state tabulation-block shapefile; see Expand for placeholders.
	TigerURL string `json:"tiger_url"`
	// OSMURL is the per-state OpenStreetMap extract; its buildings are the footprint
	// layer (Phases 3 and 6). loopy fetch osm downloads the same files.
	OSMURL        string    `json:"osm_url"`
	Decennial     Decennial `json:"decennial"`
	LODES         LODES     `json:"lodes"`
	States        []State   `json:"states"`
	StudyCounties []string  `json:"study_counties"`
	// TargetYear is the year the final numbers represent.
	TargetYear  int         `json:"target_year"`
	Education   Education   `json:"education"`
	Diagnostics Diagnostics `json:"diagnostics"`
	Schools     Schools     `json:"schools"`
	Federal     Federal     `json:"federal"`
	Raking      Raking      `json:"raking"`
	// Weights turn the block's columns into PEOPLE_SERVED. Keys are final column names.
	Weights  map[string]float64 `json:"people_served_weights"`
	Presence Presence           `json:"presence_factor"`

	path string
	hash string
}

// Decennial is the redistricting (PL 94-171) summary file: per-state pipe-delimited
// segments joined on LOGRECNO. Bulk files need no API key, and cover every block in the
// state. Column positions are not hard-coded: they are counted from the dataset's
// variables.json (which serves without a key) using Segments, so a 2030 file with a
// renamed or resized table fails loudly instead of reading the wrong column.
type Decennial struct {
	ZipURL       string `json:"zip_url"`       // placeholders as Expand, plus {statename}
	VariablesURL string `json:"variables_url"` // Census API variables.json for the dataset
	// Segments lists the table groups in each segment file, in order (segment 1 first).
	Segments [][]string `json:"segments"`
	// SegmentHeader is the count of leading identifier fields in a segment record
	// (FILEID, STUSAB, CHARITER, CIFSN, LOGRECNO for 2020).
	SegmentHeader int `json:"segment_header"`
	// GeoFields are 0-based positions in the geographic header file.
	GeoFields   GeoFields `json:"geo_fields"`
	BlockSumlev string    `json:"block_sumlev"`
	// Vars maps an output column to a variable name, e.g. "GQ_INST": "P5_002N".
	Vars map[string]string `json:"vars"`
}

type GeoFields struct {
	Sumlev   int `json:"sumlev"`
	Logrecno int `json:"logrecno"`
	Geocode  int `json:"geocode"`
}

type LODES struct {
	Version  string   `json:"version"` // LODES8
	Year     int      `json:"year"`
	JobTypes []string `json:"job_types"`
	// CountBasis is the job type the JOBS columns count: JT00 all jobs (a person with two
	// jobs counts twice) or JT01 primary jobs (people).
	CountBasis string `json:"count_basis"`
	WACURL     string `json:"wac_url"`
	XwalkURL   string `json:"xwalk_url"`
}

type State struct {
	FIPS string `json:"fips"`
	Abbr string `json:"abbr"`
	Name string `json:"name"` // as in Census directory names: "District_of_Columbia"
	OSM  string `json:"osm"`  // Geofabrik extract name: "district-of-columbia"
}

// Education sources. The Urban Institute Education Data API mirrors NCES CCD and
// IPEDS with stable URLs; private schools (PSS) and IPEDS distance-education counts are
// not in it, so those come from NCES files named here. Phase 2 reports when a newer
// year than the configured one is available, but never switches on its own.
type Education struct {
	API       string `json:"api"`
	CCDYear   int    `json:"ccd_year"`   // fall of the school year: 2023 = 2023-24
	IPEDSYear int    `json:"ipeds_year"` // fall enrollment year
	// Endpoints are API paths under API, keyed by the raw file stem they are saved as.
	// Placeholders: {ccd_year} {ipeds_year} {fips} {grade}; {grade} entries are fetched
	// once per value in Grades.
	Endpoints map[string]string `json:"endpoints"`
	Grades    []string          `json:"grades"`
	PSSURL    string            `json:"pss_url"`
	// PSSCols names the private-school file's columns; coordinates carry the survey
	// year (LATITUDE24), so they change with every edition. Keys: id name state lat
	// lon enrollment.
	PSSCols map[string]string `json:"pss_cols"`
	// IPEDSDistanceURL: the EF "A_DIST" file, exclusively-distance-education counts.
	IPEDSDistanceURL string `json:"ipeds_distance_url"`
	// DistCols: unitid, level (and LevelTotal, the code of the all-students row),
	// exclusive (students enrolled exclusively in distance education).
	DistCols       map[string]string `json:"distance_cols"`
	DistLevelTotal string            `json:"distance_level_total"`
	// GradeBands: ENR_<key> column -> [first, last] CCD grade code (-1 = PK, 0 = K).
	GradeBands map[string][2]int `json:"grade_bands"`
}

type Diagnostics struct {
	TopN        int     `json:"top_n_blocks"`
	LumpMinJobs float64 `json:"lump_min_jobs"`
	// LargeBlockAcres: blocks above this are split by building footprint (Phase 6).
	// 0 disables the split.
	LargeBlockAcres float64 `json:"large_block_acres"`
}

type Schools struct {
	// CentralOfficeShareDefault applies where the lump registry leaves a district's
	// central_office_keep blank. nil means a blank is an error, not a silent default.
	CentralOfficeShareDefault *float64 `json:"central_office_share_default"`
}

type Federal struct {
	USFPerWorker float64 `json:"usf_per_worker"`
	// ReplaceLODESPlacement is decided at checkpoint 5a; nil means not decided yet,
	// and federal placement is left as LODES has it.
	ReplaceLODESPlacement *bool `json:"replace_lodes_placement"`
	// OPMCols names the Federal Workforce Data employment file's columns. Keys:
	// agency (code), agency_name, state (abbreviation), county (3-digit code), count,
	// month (snapshot yyyymm).
	OPMCols map[string]string `json:"opm_cols"`
	// IOLPCols names the GSA IOLP map export's columns (one CSV per state in
	// raw/manual/gsa_iolp). Keys: id, address, lat, lon, sqft (rentable), vacant_sqft,
	// occupancy (owned/leased). Empty means not mapped: only federal_campuses.csv is
	// used.
	IOLPCols map[string]string `json:"iolp_cols"`
}

type Raking struct {
	Enabled        bool    `json:"enabled"`
	COGRound       string  `json:"cog_round"`
	FactorFlagLow  float64 `json:"factor_flag_low"`
	FactorFlagHigh float64 `json:"factor_flag_high"`
	// COGCols names the forecast layer's fields; {year} is a forecast year. Keys: taz,
	// county (5-digit FIPS), emp, pop.
	COGCols map[string]string `json:"cog_cols"`
	// ControlPopulation also rakes POP to COG (the plan's optional step). Off by
	// default: 2020 block population is a count, not a forecast.
	ControlPopulation bool `json:"control_population"`
}

type Presence struct {
	Enabled bool `json:"enabled"`
	// Factors by LODES CNS column; JOBS_PRESENT is a separate column, never JOBS.
	Factors map[string]float64 `json:"factors"`
}

// LoadConfig reads and validates a layer config. Unknown keys are errors, so a typo in
// a hand-edited file cannot silently fall back to a default.
func LoadConfig(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	c := &Config{path: path}
	if err := dec.Decode(c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	sum := sha256.Sum256(b)
	c.hash = hex.EncodeToString(sum[:4])
	if err := c.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, nil
}

func (c *Config) validate() error {
	var errs []string
	bad := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }
	if !regexp.MustCompile(`^\d{4}$`).MatchString(c.Vintage) {
		bad("vintage %q: want a four-digit decennial year", c.Vintage)
	}
	if len(c.States) == 0 {
		bad("states: none listed")
	}
	for _, s := range c.States {
		if len(s.FIPS) != 2 || s.Abbr == "" {
			bad("states: %+v needs a 2-digit fips and an abbr", s)
		}
	}
	if len(c.StudyCounties) == 0 {
		bad("study_counties: none listed")
	}
	for _, f := range c.StudyCounties {
		if len(f) != 5 || !slices.ContainsFunc(c.States, func(s State) bool { return s.FIPS == f[:2] }) {
			bad("study_counties: %q is not a 5-digit county FIPS in one of the listed states", f)
		}
	}
	d := c.Decennial
	if d.ZipURL == "" || d.VariablesURL == "" || len(d.Segments) == 0 || len(d.Vars) == 0 || d.SegmentHeader < 1 || d.BlockSumlev == "" {
		bad("decennial: zip_url, variables_url, segments, segment_header, block_sumlev and vars are required")
	}
	for _, s := range c.States {
		if s.Name == "" || (c.OSMURL != "" && s.OSM == "") {
			bad("states: %s needs its Census directory name and OSM extract name", s.Abbr)
		}
	}
	e := c.Education
	if e.API == "" || e.CCDYear == 0 || e.IPEDSYear == 0 || len(e.Endpoints) == 0 {
		bad("education: api, ccd_year, ipeds_year and endpoints are required")
	}
	for _, k := range []string{"id", "name", "state", "lat", "lon", "enrollment"} {
		if e.PSSURL != "" && e.PSSCols[k] == "" {
			bad("education.pss_cols.%s is required", k)
		}
	}
	for _, k := range []string{"unitid", "level", "exclusive"} {
		if e.IPEDSDistanceURL != "" && (e.DistCols[k] == "" || e.DistLevelTotal == "") {
			bad("education.distance_cols.%s and distance_level_total are required", k)
		}
	}
	if c.LODES.Version == "" || c.LODES.Year == 0 || c.LODES.WACURL == "" {
		bad("lodes: version, year and wac_url are required")
	}
	if !slices.Contains(c.LODES.JobTypes, c.LODES.CountBasis) {
		bad("lodes.count_basis %q is not one of job_types %v", c.LODES.CountBasis, c.LODES.JobTypes)
	}
	for _, jt := range []string{"JT00", "JT02", "JT04"} {
		// Phase 3 derives state/local government as JT00 - JT02 - JT04.
		if !slices.Contains(c.LODES.JobTypes, jt) {
			bad("lodes.job_types must include %s", jt)
		}
	}
	if c.TargetYear < c.LODES.Year {
		bad("target_year %d is before the LODES year %d", c.TargetYear, c.LODES.Year)
	}
	if c.Raking.FactorFlagLow <= 0 || c.Raking.FactorFlagHigh <= c.Raking.FactorFlagLow {
		bad("raking: want 0 < factor_flag_low < factor_flag_high")
	}
	for _, t := range e.Endpoints {
		if _, err := c.expand(t, nil); err != nil {
			bad("%v", err)
		}
	}
	for _, t := range []string{c.TigerURL, c.OSMURL, c.LODES.WACURL, c.LODES.XwalkURL, d.ZipURL, d.VariablesURL, e.PSSURL, e.IPEDSDistanceURL} {
		if _, err := c.expand(t, nil); err != nil {
			bad("%v", err)
		}
	}
	if len(errs) > 0 {
		return fmt.Errorf("%s", strings.Join(errs, "; "))
	}
	return nil
}

// Suffix is the TIGER field suffix for the vintage: "20" for 2020 (GEOID20, POP20).
func (c *Config) Suffix() string { return c.Vintage[2:] }

// Hash identifies the config's exact bytes; it is part of every run_id.
func (c *Config) Hash() string { return c.hash }

func (c *Config) Path() string { return c.path }

// Expand fills a URL template. Placeholders: {vintage} {yy} {version} {year} (LODES
// year) {ccd_year} {ipeds_year}, and per call {fips} {st} {statename} {osmname} {jt}
// {grade}. A placeholder left unfilled is an error.
func (c *Config) Expand(tmpl string, kv map[string]string) string {
	s, err := c.expand(tmpl, kv)
	if err != nil {
		panic(err) // templates are checked in validate; a miss here is a code bug
	}
	return s
}

var placeholder = regexp.MustCompile(`\{[a-z_]+\}`)

func (c *Config) expand(tmpl string, kv map[string]string) (string, error) {
	vals := map[string]string{
		"vintage": c.Vintage, "yy": c.Suffix(), "version": c.LODES.Version,
		"year":     fmt.Sprint(c.LODES.Year),
		"ccd_year": fmt.Sprint(c.Education.CCDYear), "ipeds_year": fmt.Sprint(c.Education.IPEDSYear),
		// Per-file values; a nil kv (validation) only checks the names are known.
		"fips": "00", "st": "xx", "jt": "JT00", "statename": "X", "osmname": "x", "grade": "grade-1",
	}
	maps.Copy(vals, kv)
	var missing []string
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string {
		v, ok := vals[m[1:len(m)-1]]
		if !ok {
			missing = append(missing, m)
		}
		return v
	})
	if len(missing) > 0 {
		return "", fmt.Errorf("template %q: unknown placeholder %v", tmpl, missing)
	}
	return out, nil
}

// InStudyArea reports whether a block GEOID (or any GEOID starting with state+county)
// lies in one of the corrected counties.
func (c *Config) InStudyArea(geoid string) bool {
	return len(geoid) >= 5 && slices.Contains(c.StudyCounties, geoid[:5])
}

// Dirs are the run's directories under -data. Raw is read-only once downloaded.
type Dirs struct{ Root string }

func (c *Config) Dirs(data string) Dirs { return Dirs{Root: filepath.Join(data, "layer", c.Vintage)} }

func (d Dirs) Raw(source string) string { return filepath.Join(d.Root, "raw", source) }
func (d Dirs) Manifest() string         { return filepath.Join(d.Root, "raw", "MANIFEST.csv") }
func (d Dirs) Interim() string          { return filepath.Join(d.Root, "interim") }
func (d Dirs) Processed() string        { return filepath.Join(d.Root, "processed") }
func (d Dirs) Diagnostics() string      { return filepath.Join(d.Root, "outputs", "diagnostics") }
func (d Dirs) QA() string               { return filepath.Join(d.Root, "outputs", "qa") }
func (d Dirs) Ledger() string           { return filepath.Join(d.Processed(), "adjustment_ledger.csv") }

func (d Dirs) MkdirAll() error {
	for _, p := range []string{d.Raw(""), d.Interim(), d.Processed(), d.Diagnostics(), d.QA()} {
		if err := os.MkdirAll(p, 0o755); err != nil {
			return err
		}
	}
	return nil
}
