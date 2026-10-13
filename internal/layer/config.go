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
	TigerURL      string    `json:"tiger_url"`
	CensusAPI     CensusAPI `json:"census_api"`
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

// CensusAPI names the decennial dataset and the variables read from it, keyed by the
// column they become. Every variable is checked against the dataset's variables.json
// before any data request, so a renamed 2030 table fails loudly instead of reading as 0.
type CensusAPI struct {
	Dataset string            `json:"dataset"` // e.g. "2020/dec/pl"
	Vars    map[string]string `json:"vars"`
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
}

type Education struct {
	API string `json:"api"`
	// Data years per source; 0 means find the newest the API serves at fetch time and
	// record it in MANIFEST.csv.
	CCDYear    int                  `json:"ccd_year"`
	PSSYear    int                  `json:"pss_year"`
	IPEDSYear  int                  `json:"ipeds_year"`
	GradeBands map[string][2]string `json:"grade_bands"` // ENR column suffix -> [first, last] grade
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
}

type Raking struct {
	Enabled        bool    `json:"enabled"`
	COGRound       string  `json:"cog_round"`
	FactorFlagLow  float64 `json:"factor_flag_low"`
	FactorFlagHigh float64 `json:"factor_flag_high"`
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
	if c.CensusAPI.Dataset == "" || len(c.CensusAPI.Vars) == 0 {
		bad("census_api: dataset and vars are required")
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
	for _, t := range []string{c.TigerURL, c.LODES.WACURL, c.LODES.XwalkURL} {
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
// year), and per call {fips} {st} {jt}. A placeholder left unfilled is an error.
func (c *Config) Expand(tmpl string, kv map[string]string) string {
	s, err := c.expand(tmpl, kv)
	if err != nil {
		panic(err) // templates are checked in validate; a miss here is a code bug
	}
	return s
}

var placeholder = regexp.MustCompile(`\{[a-z]+\}`)

func (c *Config) expand(tmpl string, kv map[string]string) (string, error) {
	vals := map[string]string{
		"vintage": c.Vintage, "yy": c.Suffix(), "version": c.LODES.Version,
		"year": fmt.Sprint(c.LODES.Year),
		// Per-file values; a nil kv (validation) only checks the names are known.
		"fips": "00", "st": "xx", "jt": "JT00",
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
