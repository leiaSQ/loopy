package layer

import (
	"path/filepath"
	"strconv"
	"strings"
)

// Place is one school or college campus, as a destination.
type Place struct {
	ID, Name string
	Lon, Lat float64
}

// EducationPlaces lists the places the education phase reads its enrollment from: open
// public schools with students (CCD) and private schools (PSS), pre-K to 12, and
// degree-granting colleges and universities with a fall headcount (IPEDS). It needs
// only the downloads, not a built layer.
func EducationPlaces(cfg *Config, data string) (schools, colleges []Place, err error) {
	r := &Run{Cfg: cfg, Data: data, dirs: cfg.Dirs(data)}
	pub, _, err := r.loadSchools()
	if err != nil {
		return nil, nil, err
	}
	for _, s := range pub {
		var n float64
		for _, k := range s.EnrollByGrade {
			n += k
		}
		if s.Open && n > 0 && s.Lon != 0 {
			schools = append(schools, Place{s.NCESSCH, s.Name, s.Lon, s.Lat})
		}
	}
	if e := cfg.Education; e.PSSURL != "" {
		col := e.PSSCols
		states := map[string]bool{}
		for _, s := range cfg.States {
			states[strings.ToUpper(s.Abbr)] = true
		}
		path := filepath.Join(r.dirs.Raw("education"), filepath.Base(e.PSSURL))
		err := zipCSV(path, []string{col["id"], col["name"], col["state"], col["lat"], col["lon"], col["enrollment"]}, func(row map[string]string) error {
			n, _ := strconv.ParseFloat(row[col["enrollment"]], 64)
			lat, err1 := strconv.ParseFloat(row[col["lat"]], 64)
			lon, err2 := strconv.ParseFloat(row[col["lon"]], 64)
			if states[row[col["state"]]] && n > 0 && err1 == nil && err2 == nil {
				schools = append(schools, Place{row[col["id"]], row[col["name"]], lon, lat})
			}
			return nil
		})
		if err != nil {
			return nil, nil, err
		}
	}

	degree := map[string]bool{}
	for _, s := range cfg.States {
		recs, err := r.apiRecords("ipeds_directory", s.FIPS, "")
		if err != nil {
			return nil, nil, err
		}
		for _, m := range recs {
			degree[str(m, "unitid")] = str(m, "degree_granting") == "1"
		}
	}
	cs, err := r.loadColleges()
	if err != nil {
		return nil, nil, err
	}
	for id, c := range cs {
		if degree[id] && c.FallHeadcount > 0 && c.Lon != 0 {
			colleges = append(colleges, Place{id, c.Name, c.Lon, c.Lat})
		}
	}
	return schools, colleges, nil
}
