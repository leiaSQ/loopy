package layer

import (
	"archive/zip"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"
)

// apiRecords reads every page Phase 2 saved for one endpoint and state (and grade).
func (r *Run) apiRecords(stem, fips, grade string) ([]map[string]any, error) {
	name := stem + "_" + fips
	if grade != "" {
		name += "_" + grade
	}
	dir := filepath.Join(r.dirs.Raw("education"), name)
	files, err := listFiles(dir)
	if err != nil {
		return nil, fmt.Errorf("%s: %w (run: loopy fetch layer)", dir, err)
	}
	var out []map[string]any
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			return nil, err
		}
		var p struct {
			Results []map[string]any `json:"results"`
		}
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.UseNumber()
		if err := dec.Decode(&p); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		out = append(out, p.Results...)
	}
	return out, nil
}

// Record field access with the API's conventions: negative numbers are missing-data
// codes (-1 missing, -2 not applicable, -3 suppressed), reported as not ok.
func str(m map[string]any, k string) string {
	switch v := m[k].(type) {
	case nil:
		return ""
	case string:
		return v
	case json.Number:
		return v.String()
	default:
		return fmt.Sprint(v)
	}
}

func num(m map[string]any, k string) (float64, bool) {
	s := str(m, k)
	if s == "" {
		return 0, false
	}
	v, err := strconv.ParseFloat(s, 64)
	if err != nil || v < 0 {
		return 0, false
	}
	return v, true
}

// coord reads longitude/latitude, which (unlike counts) are legitimately negative. A
// point outside the plausible range comes back as 0, 0: no location.
func coord(m map[string]any) (lon, lat float64) {
	lon, err1 := strconv.ParseFloat(str(m, "longitude"), 64)
	lat, err2 := strconv.ParseFloat(str(m, "latitude"), 64)
	if err1 != nil || err2 != nil || lon < -180 || lon > 0 || lat < 0 || lat > 90 {
		return 0, 0
	}
	return lon, lat
}

// School is a CCD public school.
type School struct {
	NCESSCH, Name, LEAID, LEAName, County string
	Lon, Lat                              float64
	TeacherFTE                            float64 // 0 with HasFTE false when missing
	HasFTE                                bool
	Open                                  bool
	EnrollByGrade                         map[int]float64
	Block                                 string
}

// District is a CCD local education agency.
type District struct {
	LEAID, Name, County  string
	Lon, Lat             float64
	StaffFTE, TeacherFTE float64
	HasStaff             bool
	Schools              int
}

func (r *Run) loadSchools() (map[string]*School, map[string]*District, error) {
	schools := map[string]*School{}
	districts := map[string]*District{}
	for _, s := range r.Cfg.States {
		recs, err := r.apiRecords("ccd_schools", s.FIPS, "")
		if err != nil {
			return nil, nil, err
		}
		for _, m := range recs {
			sc := &School{NCESSCH: str(m, "ncessch"), Name: str(m, "school_name"), LEAID: str(m, "leaid"),
				LEAName: str(m, "lea_name"), County: str(m, "county_code"), EnrollByGrade: map[int]float64{}}
			sc.Lon, sc.Lat = coord(m)
			sc.TeacherFTE, sc.HasFTE = num(m, "teachers_fte")
			// school_status 1 open, 3 new, 4 added, 5 changed agency, 8 reopened; 2 closed,
			// 6 inactive, 7 future.
			st := str(m, "school_status")
			sc.Open = st != "2" && st != "6" && st != "7"
			schools[sc.NCESSCH] = sc
		}
		recs, err = r.apiRecords("ccd_districts", s.FIPS, "")
		if err != nil {
			return nil, nil, err
		}
		for _, m := range recs {
			d := &District{LEAID: str(m, "leaid"), Name: str(m, "lea_name"), County: str(m, "county_code")}
			d.Lon, d.Lat = coord(m)
			d.StaffFTE, d.HasStaff = num(m, "staff_total_fte")
			d.TeacherFTE, _ = num(m, "teachers_total_fte")
			if n, ok := num(m, "number_of_schools"); ok {
				d.Schools = int(n)
			}
			districts[d.LEAID] = d
		}
		for _, g := range r.Cfg.Education.Grades {
			recs, err := r.apiRecords("ccd_enrollment", s.FIPS, g)
			if err != nil {
				return nil, nil, err
			}
			for _, m := range recs {
				sc := schools[str(m, "ncessch")]
				gr, err1 := strconv.Atoi(str(m, "grade"))
				n, ok := num(m, "enrollment")
				if sc == nil || err1 != nil || !ok {
					continue
				}
				sc.EnrollByGrade[gr] += n
			}
		}
	}
	return schools, districts, nil
}

// College is an IPEDS institution.
type College struct {
	UnitID, Name, County, System string
	Lon, Lat                     float64
	FallHeadcount                float64
	DormCapacity                 float64
	Staff                        float64 // full-time instructional + noninstructional (IPEDS salaries survey)
	Block                        string
}

func (r *Run) loadColleges() (map[string]*College, error) {
	out := map[string]*College{}
	for _, s := range r.Cfg.States {
		recs, err := r.apiRecords("ipeds_directory", s.FIPS, "")
		if err != nil {
			return nil, err
		}
		for _, m := range recs {
			c := &College{UnitID: str(m, "unitid"), Name: str(m, "inst_name"), County: str(m, "county_fips"), System: str(m, "inst_system_name")}
			c.Lon, c.Lat = coord(m)
			if len(c.County) == 4 {
				c.County = "0" + c.County
			}
			out[c.UnitID] = c
		}
		recs, err = r.apiRecords("ipeds_characteristics", s.FIPS, "")
		if err != nil {
			return nil, err
		}
		for _, m := range recs {
			if c := out[str(m, "unitid")]; c != nil {
				c.DormCapacity, _ = num(m, "dormitory_capacity")
			}
		}
		recs, err = r.apiRecords("ipeds_fall_enrollment", s.FIPS, "")
		if err != nil {
			return nil, err
		}
		for _, m := range recs {
			// The all-students row: every breakdown at its "total" code 99.
			if str(m, "ftpt") != "99" || str(m, "degree_seeking") != "99" || str(m, "class_level") != "99" || str(m, "level_of_study") != "99" {
				continue
			}
			if c := out[str(m, "unitid")]; c != nil {
				c.FallHeadcount, _ = num(m, "enrollment_fall")
			}
		}
		recs, err = r.apiRecords("ipeds_staff_noninstructional", s.FIPS, "")
		if err != nil {
			return nil, err
		}
		for _, m := range recs {
			if str(m, "staff_category") != "99" {
				continue
			}
			if c := out[str(m, "unitid")]; c != nil {
				n, _ := num(m, "noninstruc_staff_count")
				c.Staff += n
			}
		}
		recs, err = r.apiRecords("ipeds_staff_instructional", s.FIPS, "")
		if err != nil {
			return nil, err
		}
		for _, m := range recs {
			if str(m, "academic_rank") != "99" || str(m, "sex") != "99" || str(m, "contract_length") != "99" {
				continue
			}
			if c := out[str(m, "unitid")]; c != nil {
				n, _ := num(m, "instruc_staff_count")
				c.Staff += n
			}
		}
	}
	return out, nil
}

// zipCSV reads the single CSV inside an NCES zip. NCES files are Latin-1; values are
// converted to UTF-8 and trimmed (some codes are space-padded, " 1").
func zipCSV(path string, need []string, fn func(row map[string]string) error) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return err
	}
	defer zr.Close()
	var f *zip.File
	for _, x := range zr.File {
		if strings.HasSuffix(strings.ToLower(x.Name), ".csv") {
			if f != nil {
				return fmt.Errorf("%s: more than one CSV inside", path)
			}
			f = x
		}
	}
	if f == nil {
		return fmt.Errorf("%s: no CSV inside", path)
	}
	rc, err := f.Open()
	if err != nil {
		return err
	}
	defer rc.Close()
	cr := csv.NewReader(rc)
	cr.FieldsPerRecord = -1
	hdr, err := cr.Read()
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	for i := range hdr {
		hdr[i] = strings.TrimSpace(strings.TrimPrefix(latin1(hdr[i]), "\uFEFF"))
	}
	for _, n := range need {
		if !slices.Contains(hdr, n) {
			return fmt.Errorf("%s: no %s column; check the config's column names against the file", path, n)
		}
	}
	for {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("%s: %w", path, err)
		}
		row := make(map[string]string, len(need))
		for i, h := range hdr {
			if i < len(rec) && slices.Contains(need, h) {
				row[h] = strings.TrimSpace(latin1(rec[i]))
			}
		}
		if err := fn(row); err != nil {
			return err
		}
	}
}

func latin1(s string) string {
	if utf8.ValidString(s) {
		return s
	}
	r := make([]rune, len(s))
	for i := range len(s) {
		r[i] = rune(s[i])
	}
	return string(r)
}
