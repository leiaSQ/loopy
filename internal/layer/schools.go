package layer

import (
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Phase 4: schools and colleges. 4a/4b move jobs out of a district's or college's lump
// to its campuses, as the user directs in lump_registry.csv. 4c adds enrollment as its
// own columns (never added to POP).

func (r *Run) schools(st *stage) error {
	schools, districts, err := r.loadSchools()
	if err != nil {
		return err
	}
	colleges, err := r.loadColleges()
	if err != nil {
		return err
	}
	ix := st.ix
	for _, s := range schools {
		if s.Lon != 0 {
			s.Block = ix.At(s.Lon, s.Lat)
		}
	}
	for _, c := range colleges {
		if c.Lon != 0 {
			c.Block = ix.At(c.Lon, c.Lat)
		}
	}
	reg, err := r.Cfg.ReadInput(r.Inputs, "lump_registry.csv")
	if err != nil {
		return err
	}
	src := fmt.Sprintf("NCES CCD %d-%02d via Urban Institute Education Data API", r.Cfg.Education.CCDYear, (r.Cfg.Education.CCDYear+1)%100)

	// --- 4a: school district lumps.
	st.section("4a School district lumps")
	n := 0
	for _, row := range reg {
		if row["employer_type"] != "school_district" || row["action"] != "reallocate" {
			continue
		}
		n++
		if err := r.reallocateDistrict(st, row, schools, districts, src); err != nil {
			return fmt.Errorf("lump_registry.csv line %s: %w", row["_line"], err)
		}
	}
	if n == 0 {
		st.note("No rows with employer_type=school_district and action=reallocate in lump_registry.csv; nothing moved.")
	}
	// Fairfax city's schools are run by Fairfax County Public Schools; say which LEA they
	// are under so a registry row for FCPS covers them.
	var ffx []string
	for _, s := range sortedVals(schools) {
		if s.Open && strings.HasPrefix(s.Block, "51600") {
			ffx = append(ffx, fmt.Sprintf("%s (LEA %s %s)", s.Name, s.LEAID, s.LEAName))
		}
	}
	if len(ffx) > 0 {
		st.note("Schools in Fairfax city: " + strings.Join(ffx, "; ") + ".")
	}

	// --- 4b: college lumps.
	st.section("4b College lumps")
	splits, err := r.Cfg.ReadInput(r.Inputs, "college_campus_split.csv")
	if err != nil {
		return err
	}
	n = 0
	for _, row := range reg {
		if row["employer_type"] != "college" || row["action"] != "reallocate" {
			continue
		}
		n++
		if err := r.reallocateCollege(st, row, colleges, splits); err != nil {
			return fmt.Errorf("lump_registry.csv line %s: %w", row["_line"], err)
		}
	}
	if n == 0 {
		st.note("No rows with employer_type=college and action=reallocate; nothing moved.")
	}

	// --- 4c: enrollment.
	st.section("4c Enrollment")
	return r.enrollment(st, schools, colleges, splits, src)
}

func (r *Run) reallocateDistrict(st *stage, row Row, schools map[string]*School, districts map[string]*District, src string) error {
	t := st.t
	lump := row["block_geoid"]
	if _, ok := t.Row(lump); !ok {
		return fmt.Errorf("block %s is not in the table", lump)
	}
	conf := row["confidence"]
	if !validConfidence(conf) || row["source"] == "" {
		return fmt.Errorf("block %s: source and confidence (high|med|low) are required", lump)
	}
	lea := districts[row["nces_lea_id"]]
	if lea == nil {
		return fmt.Errorf("block %s: nces_lea_id %q is not in the CCD district directory", lump, row["nces_lea_id"])
	}
	move, err := r.jobsToMove(st, row, lump)
	if err != nil {
		return err
	}
	if !lea.HasStaff || lea.TeacherFTE <= 0 {
		return fmt.Errorf("LEA %s %s: CCD has no staff_total_fte or teachers_total_fte, so the staff ratio cannot be computed", lea.LEAID, lea.Name)
	}
	ratio := lea.StaffFTE / lea.TeacherFTE

	// The district's open, located schools, and its median teacher FTE per student for
	// schools CCD gives no FTE.
	var mine []*School
	var perStudent []float64
	for _, s := range sortedVals(schools) {
		if s.LEAID != lea.LEAID || !s.Open {
			continue
		}
		mine = append(mine, s)
		if s.HasFTE && s.EnrollByGrade[99] > 0 {
			perStudent = append(perStudent, s.TeacherFTE/s.EnrollByGrade[99])
		}
	}
	slices.Sort(perStudent)
	med := 0.0
	if len(perStudent) > 0 {
		med = perStudent[len(perStudent)/2]
	}
	weights := map[string]float64{}
	var imputed, unplaced []string
	lowConf := false
	for _, s := range mine {
		fte := s.TeacherFTE
		if !s.HasFTE {
			fte = med * s.EnrollByGrade[99]
			imputed = append(imputed, fmt.Sprintf("%s (%.1f FTE from %.0f students)", s.Name, fte, s.EnrollByGrade[99]))
			lowConf = true
		}
		if s.Block == "" {
			unplaced = append(unplaced, s.Name)
			continue
		}
		weights[s.Block] += fte * ratio
	}
	if len(weights) == 0 {
		return fmt.Errorf("LEA %s %s: no open schools with a location in the table", lea.LEAID, lea.Name)
	}
	shares, err := largestRemainder(move, weights)
	if err != nil {
		return fmt.Errorf("LEA %s: %w", lea.LEAID, err)
	}
	if lowConf && conf == "high" {
		conf = "med" // imputed FTE caps how sure the spread can be
	}
	e := Entry{Phase: "4a", Reason: fmt.Sprintf("school district lump %s %s: spread by teacher FTE x staff ratio %.3f", lea.LEAID, lea.Name, ratio),
		Source: src + "; " + row["source"], SourceDate: fmt.Sprint(r.Cfg.Education.CCDYear), Confidence: conf}
	for _, f := range []string{colJobs, colJobsSLGov} {
		e.Field = f
		if err := st.l.Move(t, lump, shares, e); err != nil {
			return err
		}
	}
	if err := st.fixed(shares, e); err != nil {
		return err
	}
	st.note(fmt.Sprintf("%s (LEA %s): spread %.0f jobs from block %s over %d school blocks (staff ratio %.3f = %.0f staff / %.0f teacher FTE); %.0f state/local jobs stay as central office; the block now has %.0f jobs in all (with its own schools' share and its non-government jobs).",
		lea.Name, lea.LEAID, move, lump, len(shares), ratio, lea.StaffFTE, lea.TeacherFTE, t.Get(lump, colJobsSLGov)-shares[lump], t.Get(lump, colJobs)))
	if len(imputed) > 0 {
		st.note(fmt.Sprintf("  %d schools without teacher FTE, imputed at the district median FTE per student (confidence lowered): %s", len(imputed), strings.Join(imputed, "; ")))
	}
	if len(unplaced) > 0 {
		st.note(fmt.Sprintf("  %d schools have no location inside the table's blocks and get no share: %s", len(unplaced), strings.Join(unplaced, "; ")))
	}
	return nil
}

// jobsToMove reads how many jobs leave a lump: jobs_to_reallocate if given, else the
// block's jobs less central_office_keep, else the configured default central-office
// share. With none of those it is an error, not a guess.
func (r *Run) jobsToMove(st *stage, row Row, lump string) (float64, error) {
	have := st.t.Get(lump, colJobsSLGov)
	if row["employer_type"] == "college" {
		have = st.t.Get(lump, colJobs)
	}
	move, ok, err := row.Num("jobs_to_reallocate")
	if err != nil {
		return 0, err
	}
	if !ok {
		keep, ok2, err := row.Num("central_office_keep")
		if err != nil {
			return 0, err
		}
		switch {
		case ok2:
			move = have - keep
		case r.Cfg.Schools.CentralOfficeShareDefault != nil:
			move = have * (1 - *r.Cfg.Schools.CentralOfficeShareDefault)
		default:
			return 0, fmt.Errorf("block %s: set jobs_to_reallocate or central_office_keep (or schools.central_office_share_default in the config)", lump)
		}
	}
	move = math.Round(move)
	if move < 0 || move > have {
		return 0, fmt.Errorf("block %s: %.0f jobs to move, but the block has %.0f", lump, move, have)
	}
	return move, nil
}

func (r *Run) reallocateCollege(st *stage, row Row, colleges map[string]*College, splits []Row) error {
	t := st.t
	lump := row["block_geoid"]
	if _, ok := t.Row(lump); !ok {
		return fmt.Errorf("block %s is not in the table", lump)
	}
	if !validConfidence(row["confidence"]) || row["source"] == "" {
		return fmt.Errorf("block %s: source and confidence (high|med|low) are required", lump)
	}
	id := row["ipeds_unitid"]
	col := colleges[id]
	if col == nil {
		return fmt.Errorf("block %s: ipeds_unitid %q is not in the IPEDS directory", lump, id)
	}
	move, err := r.jobsToMove(st, row, lump)
	if err != nil {
		return err
	}
	weights, conf, srcs, err := campusShares(st, splits, id, "share_staff")
	if err != nil {
		return err
	}
	if len(weights) == 0 {
		return fmt.Errorf("%s (%s): no campuses in college_campus_split.csv; add them with share_staff", col.Name, id)
	}
	shares, err := largestRemainder(move, weights)
	if err != nil {
		return err
	}
	if rank(row["confidence"]) < rank(conf) {
		conf = row["confidence"]
	}
	e := Entry{Phase: "4b", Field: colJobs, Reason: fmt.Sprintf("college lump %s %s: spread by campus share_staff", id, col.Name),
		Source: row["source"] + "; " + srcs, SourceDate: fmt.Sprint(r.Cfg.Education.IPEDSYear), Confidence: conf}
	if err := st.l.Move(t, lump, shares, e); err != nil {
		return err
	}
	// Public colleges' jobs are state/local government; move that column only as far
	// as the lump block has it.
	if sl := t.Get(lump, colJobsSLGov); sl > 0 {
		slShares, err := largestRemainder(math.Min(move, sl), weights)
		if err != nil {
			return err
		}
		e.Field = colJobsSLGov
		if err := st.l.Move(t, lump, slShares, e); err != nil {
			return err
		}
	}
	if err := st.fixed(shares, e); err != nil {
		return err
	}
	st.note(fmt.Sprintf("%s (%s): moved %.0f jobs from block %s to %d campus blocks (IPEDS full-time staff for reference: %.0f).", col.Name, id, move, lump, len(shares), col.Staff))
	return nil
}

// campusShares reads one institution's rows of college_campus_split.csv as weights by
// block, with the lowest confidence among them.
func campusShares(st *stage, splits []Row, unitid, col string) (map[string]float64, string, string, error) {
	weights := map[string]float64{}
	conf := "high"
	var srcs []string
	var sum float64
	for _, s := range splits {
		if s["ipeds_unitid"] != unitid {
			continue
		}
		lat, ok1, err1 := s.Num("lat")
		lon, ok2, err2 := s.Num("lon")
		w, ok3, err3 := s.Num(col)
		if err := firstErr(err1, err2, err3); err != nil {
			return nil, "", "", fmt.Errorf("college_campus_split.csv line %s: %w", s["_line"], err)
		}
		if !ok1 || !ok2 || !ok3 {
			return nil, "", "", fmt.Errorf("college_campus_split.csv line %s: lat, lon and %s are required", s["_line"], col)
		}
		if !validConfidence(s["confidence"]) || s["source"] == "" {
			return nil, "", "", fmt.Errorf("college_campus_split.csv line %s: source and confidence are required", s["_line"])
		}
		b := st.ix.At(lon, lat)
		if b == "" {
			return nil, "", "", fmt.Errorf("college_campus_split.csv line %s: %s is not inside any block in the table", s["_line"], s["campus_name"])
		}
		weights[b] += w
		sum += w
		if rank(s["confidence"]) < rank(conf) {
			conf = s["confidence"]
		}
		srcs = append(srcs, s["source"])
	}
	if len(weights) > 0 && math.Abs(sum-1) > 0.01 {
		return nil, "", "", fmt.Errorf("college_campus_split.csv: %s shares for %s sum to %.3f, want 1", col, unitid, sum)
	}
	slices.Sort(srcs)
	return weights, conf, strings.Join(slices.Compact(srcs), "; "), nil
}

func (r *Run) enrollment(st *stage, schools map[string]*School, colleges map[string]*College, splits []Row, src string) error {
	t := st.t
	bands := r.Cfg.Education.GradeBands
	keys := sortedKeys(bands)
	var unplaced, outside, ungraded float64
	totals := map[string]float64{}
	for _, s := range sortedVals(schools) {
		if !s.Open {
			continue
		}
		for _, k := range keys {
			band := bands[k]
			var n float64
			for g := band[0]; g <= band[1]; g++ {
				n += s.EnrollByGrade[g]
			}
			if n == 0 {
				continue
			}
			if s.Block == "" {
				if r.Cfg.InStudyArea(s.County) {
					unplaced += n
				} else {
					outside += n
				}
				continue
			}
			totals[k] += n
			err := st.l.Adjust(t, Entry{Block: s.Block, Phase: "4c", Field: "ENR_" + k, Delta: n,
				Reason: fmt.Sprintf("CCD membership grades %d-%d, %s %s", band[0], band[1], s.NCESSCH, s.Name),
				Source: src, SourceDate: fmt.Sprint(r.Cfg.Education.CCDYear), Confidence: "high"})
			if err != nil {
				return err
			}
		}
		ungraded += s.EnrollByGrade[14]
	}
	for _, k := range keys {
		st.note(fmt.Sprintf("ENR_%s: %.0f students (grades %d to %d; -1 is PK, 0 is K).", k, totals[k], bands[k][0], bands[k][1]))
	}
	st.note(fmt.Sprintf("%.0f students at schools in the study counties could not be placed on a block (no or bad coordinates); %.0f are at schools elsewhere in the states, outside the kept area; %.0f ungraded students are in no band.", unplaced, outside, ungraded))

	if err := r.privateEnrollment(st); err != nil {
		return err
	}

	// Commuting college students: fall headcount less dorm beds less students enrolled
	// exclusively in distance education, floored at 0. Dorm residents are already in
	// the Census group-quarters population.
	dist, distNote, err := r.distanceOnly()
	if err != nil {
		return err
	}
	if distNote != "" {
		st.note(distNote)
	}
	var total float64
	for _, c := range sortedVals(colleges) {
		if c.FallHeadcount == 0 {
			continue
		}
		n := math.Max(c.FallHeadcount-c.DormCapacity-dist[c.UnitID], 0)
		if n == 0 {
			continue
		}
		weights, _, _, err := campusShares(st, splits, c.UnitID, "share_enrollment")
		if err != nil {
			return err
		}
		how := "campus shares from college_campus_split.csv"
		if len(weights) == 0 {
			if c.Block == "" {
				continue // outside the table
			}
			weights = map[string]float64{c.Block: 1}
			how = "IPEDS location"
		}
		shares, err := largestRemainder(math.Round(n), weights)
		if err != nil {
			return err
		}
		for _, b := range sortedKeys(shares) {
			err := st.l.Adjust(t, Entry{Block: b, Phase: "4c", Field: "ENR_HIED_COMMUTE", Delta: shares[b],
				Reason: fmt.Sprintf("IPEDS %s %s: %.0f fall headcount - %.0f dorm beds - %.0f distance-only, by %s", c.UnitID, c.Name, c.FallHeadcount, c.DormCapacity, dist[c.UnitID], how),
				Source: fmt.Sprintf("IPEDS EF/IC %d via Urban Institute; EF%dA_DIST", r.Cfg.Education.IPEDSYear, r.Cfg.Education.IPEDSYear), SourceDate: fmt.Sprint(r.Cfg.Education.IPEDSYear), Confidence: "med"})
			if err != nil {
				return err
			}
			total += shares[b]
		}
	}
	st.note(fmt.Sprintf("ENR_HIED_COMMUTE: %.0f students.", total))
	return nil
}

func rank(c string) int { return map[string]int{"low": 0, "med": 1, "high": 2}[c] }

func firstErr(errs ...error) error {
	for _, e := range errs {
		if e != nil {
			return e
		}
	}
	return nil
}

// privateEnrollment adds ENR_PRIVATE from the Private School Survey: each school's
// reported students on the block at its location. Unweighted: PSS area-frame schools
// carry survey weights above 1 that stand for unlisted schools elsewhere, which have no
// location to put students at.
func (r *Run) privateEnrollment(st *stage) error {
	e := r.Cfg.Education
	if e.PSSURL == "" {
		st.note("ENR_PRIVATE: no pss_url configured; left at 0.")
		return nil
	}
	path := filepath.Join(r.dirs.Raw("education"), filepath.Base(e.PSSURL))
	col := e.PSSCols
	states := map[string]bool{}
	for _, s := range r.Cfg.States {
		states[strings.ToUpper(s.Abbr)] = true
	}
	var total float64
	var n int
	src := "NCES Private School Survey " + filepath.Base(e.PSSURL)
	err := zipCSV(path, []string{col["id"], col["name"], col["state"], col["lat"], col["lon"], col["enrollment"]}, func(row map[string]string) error {
		if !states[row[col["state"]]] {
			return nil
		}
		k, err := strconv.ParseFloat(row[col["enrollment"]], 64)
		if err != nil || k <= 0 {
			return nil
		}
		lat, err1 := strconv.ParseFloat(row[col["lat"]], 64)
		lon, err2 := strconv.ParseFloat(row[col["lon"]], 64)
		b := ""
		if err1 == nil && err2 == nil {
			b = st.ix.At(lon, lat)
		}
		if b == "" {
			return nil // elsewhere in the states, outside the kept area
		}
		total += k
		n++
		return st.l.Adjust(st.t, Entry{Block: b, Phase: "4c", Field: "ENR_PRIVATE", Delta: k,
			Reason: fmt.Sprintf("PSS %s %s", row[col["id"]], row[col["name"]]), Source: src, Confidence: "high"})
	})
	if err != nil {
		return err
	}
	st.note(fmt.Sprintf("ENR_PRIVATE: %.0f students at %d private schools in the kept area.", total, n))
	return nil
}

// distanceOnly returns students enrolled exclusively in distance education, by unitid.
func (r *Run) distanceOnly() (map[string]float64, string, error) {
	e := r.Cfg.Education
	out := map[string]float64{}
	if e.IPEDSDistanceURL == "" {
		return out, "No ipeds_distance_url configured: distance-only students are not subtracted from ENR_HIED_COMMUTE.", nil
	}
	path := filepath.Join(r.dirs.Raw("education"), filepath.Base(r.Cfg.Expand(e.IPEDSDistanceURL, nil)))
	c := e.DistCols
	err := zipCSV(path, []string{c["unitid"], c["level"], c["exclusive"]}, func(row map[string]string) error {
		if row[c["level"]] != e.DistLevelTotal {
			return nil
		}
		if v, err := strconv.ParseFloat(row[c["exclusive"]], 64); err == nil && v > 0 {
			out[row[c["unitid"]]] = v
		}
		return nil
	})
	return out, "", err
}
