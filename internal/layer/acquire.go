package layer

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/download"
)

// Phase 2: download everything the build reads into raw/<source>/, sequentially and
// rate-capped (a poller may share the connection), and record each file in
// raw/MANIFEST.csv with its URL and sha256. Files already present are kept unless
// -force. Nothing here guesses a URL: every one comes from the config, and sources that
// need a browser are listed in outputs/acquire_report.md with steps.

type manifestRow struct{ File, URL, Date, SHA256, Notes string }

var manifestHeader = []string{"file", "url", "download_date", "sha256", "notes"}

func (r *Run) acquire(ctx context.Context) error {
	man, err := readManifest(r.dirs.Manifest())
	if err != nil {
		return err
	}
	rep := &report{}
	get := func(source, url, name, note string) (string, error) {
		dst := filepath.Join(r.dirs.Raw(source), name)
		rel, _ := filepath.Rel(r.dirs.Raw(""), dst)
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", err
		}
		_, statErr := os.Stat(dst)
		switch {
		case statErr == nil && !r.Force:
			r.Logf("have %s", rel)
		case statErr == nil || errors.Is(statErr, os.ErrNotExist):
			linked := ""
			if !r.Force {
				linked = r.reuse(dst)
			}
			if linked != "" {
				note = strings.TrimSpace(note + " linked from " + linked)
				r.Logf("linked %s from %s", rel, linked)
			} else {
				r.Logf("downloading %s", url)
				if err := download.Get(ctx, url, dst, r.Rate, r.Logf); err != nil {
					return "", err
				}
			}
			delete(man, rel) // re-hash below with today's date
		default:
			return "", statErr
		}
		if row, ok := man[rel]; !ok || row.URL != url {
			sum, err := sha256File(dst)
			if err != nil {
				return "", err
			}
			man[rel] = manifestRow{rel, url, time.Now().UTC().Format(time.DateOnly), sum, note}
		}
		return dst, nil
	}
	c := r.Cfg

	// Blocks, decennial counts, LODES.
	for _, s := range c.States {
		kv := map[string]string{"fips": s.FIPS, "st": s.Abbr, "statename": s.Name}
		u := c.Expand(c.TigerURL, kv)
		if _, err := get("tiger", u, filepath.Base(u), ""); err != nil {
			return err
		}
		u = c.Expand(c.Decennial.ZipURL, kv)
		p, err := get("decennial", u, filepath.Base(u), "PL 94-171 summary file")
		if err != nil {
			return err
		}
		if err := checkPLZip(p, s, c.Vintage, len(c.Decennial.Segments)); err != nil {
			return err
		}
		for _, jt := range c.LODES.JobTypes {
			kv["jt"] = jt
			u := c.Expand(c.LODES.WACURL, kv)
			if _, err := get("lodes", u, filepath.Base(u), "WAC S000 "+jt); err != nil {
				return err
			}
		}
		u = c.Expand(c.LODES.XwalkURL, kv)
		if _, err := get("lodes", u, filepath.Base(u), "geography crosswalk"); err != nil {
			return err
		}
	}
	u := c.Expand(c.Decennial.VariablesURL, nil)
	p, err := get("decennial", u, "variables.json", "variable list; column positions are counted from it")
	if err != nil {
		return err
	}
	if _, err := c.plLayout(p); err != nil {
		return err
	}

	// Education.
	stems := slices.Sorted(maps.Keys(c.Education.Endpoints))
	for _, s := range c.States {
		for _, stem := range stems {
			tmpl := c.Education.Endpoints[stem]
			grades := []string{""}
			if strings.Contains(tmpl, "{grade}") {
				grades = c.Education.Grades
			}
			for _, g := range grades {
				name := stem + "_" + s.FIPS
				if g != "" {
					name += "_" + g
				}
				u := strings.TrimRight(c.Education.API, "/") + "/" + c.Expand(tmpl, map[string]string{"fips": s.FIPS, "grade": g})
				if err := r.getPages(ctx, u, filepath.Join(r.dirs.Raw("education"), name), man); err != nil {
					return err
				}
			}
		}
	}
	for _, u := range []string{c.Education.PSSURL, c.Expand(c.Education.IPEDSDistanceURL, nil)} {
		if u == "" {
			continue
		}
		if _, err := get("education", u, filepath.Base(u), ""); err != nil {
			return err
		}
	}

	// Newer releases than the config names: reported, never adopted silently.
	r.checkNewer(ctx, rep)

	// Hand downloads.
	for _, m := range manualSources {
		dir := r.dirs.Raw(filepath.Join("manual", m.Dir))
		_ = os.MkdirAll(dir, 0o755)
		files, err := listFiles(dir)
		if err != nil {
			return err
		}
		if len(files) == 0 {
			rep.missing = append(rep.missing, m)
			continue
		}
		for _, f := range files {
			rel, _ := filepath.Rel(r.dirs.Raw(""), f)
			if _, ok := man[rel]; ok {
				continue
			}
			sum, err := sha256File(f)
			if err != nil {
				return err
			}
			st, _ := os.Stat(f)
			man[rel] = manifestRow{rel, "manual: " + m.Name, st.ModTime().UTC().Format(time.DateOnly), sum, "placed by hand"}
		}
	}
	// Forget files that are no longer there (deleted by hand, or renamed by a config edit).
	for rel := range man {
		if _, err := os.Stat(filepath.Join(r.dirs.Raw(""), rel)); err != nil {
			delete(man, rel)
		}
	}
	if err := writeManifest(r.dirs.Manifest(), man); err != nil {
		return err
	}
	return r.writeAcquireReport(rep, man)
}

// reuse hard-links (or copies) a file `loopy fetch census` already downloaded, so the
// half-gigabyte TIGER zips are not fetched twice. It returns where it came from.
func (r *Run) reuse(dst string) string {
	src := filepath.Join(r.Data, "census", filepath.Base(dst))
	if _, err := os.Stat(src); err != nil {
		return ""
	}
	if err := os.Link(src, dst); err == nil {
		return src
	}
	in, err := os.Open(src)
	if err != nil {
		return ""
	}
	defer in.Close()
	out, err := os.Create(dst + ".part")
	if err != nil {
		return ""
	}
	_, err = io.Copy(out, in)
	if err = errors.Join(err, out.Close()); err != nil || os.Rename(dst+".part", dst) != nil {
		return ""
	}
	return src
}

// getPages fetches a paged Urban Institute API result into dir/p1.json, p2.json ...
// following "next". The pages land in dir.part and the directory is renamed when the
// last page is in, so a present dir is always complete.
func (r *Run) getPages(ctx context.Context, url, dir string, man map[string]manifestRow) error {
	rel, _ := filepath.Rel(r.dirs.Raw(""), dir)
	if _, err := os.Stat(dir); err == nil && !r.Force {
		r.Logf("have %s", rel)
		return nil
	}
	tmp := dir + ".part"
	if err := os.MkdirAll(tmp, 0o755); err != nil {
		return err
	}
	var count, got int
	for page, next := 1, url; next != ""; page++ {
		dst := filepath.Join(tmp, fmt.Sprintf("p%d.json", page))
		if _, err := os.Stat(dst); err != nil || r.Force {
			if page == 1 {
				r.Logf("downloading %s", url)
			}
			if err := download.Get(ctx, next, dst, r.Rate, r.Logf); err != nil {
				return err
			}
		}
		var p struct {
			Count   int               `json:"count"`
			Next    *string           `json:"next"`
			Results []json.RawMessage `json:"results"`
		}
		b, err := os.ReadFile(dst)
		if err != nil {
			return err
		}
		if err := json.Unmarshal(b, &p); err != nil {
			os.Remove(dst)
			return fmt.Errorf("%s page %d: not an API result (%w); re-run to retry", url, page, err)
		}
		count, got = p.Count, got+len(p.Results)
		next = ""
		if p.Next != nil {
			next = *p.Next
		}
	}
	if got != count {
		return fmt.Errorf("%s: API reports %d records but pages hold %d", url, count, got)
	}
	_ = os.RemoveAll(dir)
	if err := os.Rename(tmp, dir); err != nil {
		return err
	}
	files, _ := listFiles(dir)
	for _, f := range files {
		frel, _ := filepath.Rel(r.dirs.Raw(""), f)
		sum, err := sha256File(f)
		if err != nil {
			return err
		}
		man[frel] = manifestRow{frel, url, time.Now().UTC().Format(time.DateOnly), sum, fmt.Sprintf("%d records in all pages", count)}
	}
	if count == 0 {
		r.Logf("warning: %s returned no records", rel)
	}
	return nil
}

func (r *Run) checkNewer(ctx context.Context, rep *report) {
	c := r.Cfg
	s := c.States[0]
	head := func(u string) bool {
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, u, nil)
		if err != nil {
			return false
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	apiCount := func(u string) int {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
		if err != nil {
			return 0
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return 0
		}
		defer resp.Body.Close()
		var p struct {
			Count int `json:"count"`
		}
		_ = json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&p)
		return p.Count
	}
	kv := map[string]string{"fips": s.FIPS, "st": s.Abbr, "jt": c.LODES.CountBasis, "year": strconv.Itoa(c.LODES.Year + 1)}
	u := c.Expand(c.LODES.WACURL, kv)
	if head(u) {
		rep.newer = append(rep.newer, fmt.Sprintf("LODES %d is published (%s); lodes.year is %d", c.LODES.Year+1, u, c.LODES.Year))
	} else {
		rep.confirmed = append(rep.confirmed, fmt.Sprintf("LODES %d is the newest year (%d returns no file for %s)", c.LODES.Year, c.LODES.Year+1, s.Abbr))
	}
	api := strings.TrimRight(c.Education.API, "/") + "/"
	if t, ok := c.Education.Endpoints["ccd_schools"]; ok {
		next := strings.ReplaceAll(t, "{ccd_year}", strconv.Itoa(c.Education.CCDYear+1))
		if n := apiCount(api + c.Expand(next, map[string]string{"fips": s.FIPS})); n > 0 {
			rep.newer = append(rep.newer, fmt.Sprintf("CCD %d (school year %d-%02d) is available; education.ccd_year is %d", c.Education.CCDYear+1, c.Education.CCDYear+1, (c.Education.CCDYear+2)%100, c.Education.CCDYear))
		}
	}
	if t, ok := c.Education.Endpoints["ipeds_fall_enrollment"]; ok {
		next := strings.ReplaceAll(t, "{ipeds_year}", strconv.Itoa(c.Education.IPEDSYear+1))
		if n := apiCount(api + c.Expand(next, map[string]string{"fips": s.FIPS})); n > 0 {
			d := strings.ReplaceAll(c.Education.IPEDSDistanceURL, "{ipeds_year}", strconv.Itoa(c.Education.IPEDSYear+1))
			dist := "not yet"
			if head(c.Expand(d, nil)) {
				dist = "also"
			}
			rep.newer = append(rep.newer, fmt.Sprintf("IPEDS fall %d enrollment is available (distance-ed file %s published); education.ipeds_year is %d", c.Education.IPEDSYear+1, dist, c.Education.IPEDSYear))
		}
	}
}

// checkPLZip confirms the summary file has the geo header and the segments the config
// names, before anything tries to read it.
func checkPLZip(path string, s State, vintage string, nseg int) error {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	defer zr.Close()
	want := []string{s.Abbr + "geo" + vintage + ".pl"}
	for i := 1; i <= nseg; i++ {
		want = append(want, fmt.Sprintf("%s%05d%s.pl", s.Abbr, i, vintage))
	}
	var have []string
	for _, f := range zr.File {
		have = append(have, f.Name)
	}
	for _, w := range want {
		if !slices.Contains(have, w) {
			return fmt.Errorf("%s: no %s inside (has %v); the file layout differs from decennial.segments", path, w, have)
		}
	}
	return nil
}

// ---------------------------------------------------------------- manual sources

type manualSource struct {
	Name, Dir, NeededBy string
	Steps               []string
}

// manualSources need a browser (portal search, JavaScript download buttons). Phase 2
// looks for them under raw/manual/<Dir>/ and lists the missing ones with these steps.
var manualSources = []manualSource{
	{Name: "MWCOG Round 10.1 Cooperative Forecast by TAZ, with TAZ geometry", Dir: "cog_taz", NeededBy: "3 (county totals), 7 (control totals)",
		Steps: []string{
			"Open https://gis.mwcog.org and search the Regional Transportation Data Clearinghouse for \"Cooperative Forecast\" Round 10.1 by TAZ.",
			"Download the TAZ-level forecast table (employment and population by forecast year) and the matching TAZ boundary layer (shapefile zip or GeoPackage).",
			"Put both files, unrenamed, in the directory below. If the round number on the site is newer than 10.1, stop and say so: raking.cog_round must match.",
		}},
	{Name: "OPM Federal Workforce Data, employment by agency and duty station", Dir: "opm_fwd", NeededBy: "5 (federal totals), 9 (QA)",
		Steps: []string{
			"Open https://data.opm.gov, then Get Data > Data Downloads.",
			"Download the monthly employment file for the month matching target_year (for 2023, a 2023 month; record which one, since Phase 5 writes it to the ledger).",
			"Check its layout lists agency and duty-station (county or locality) fields; if not, use Explore Data > Table Builder to export agency x duty-station county counts as CSV instead.",
			"Put the file(s) in the directory below.",
		}},
	{Name: "GSA Inventory of Owned and Leased Properties (IOLP)", Dir: "gsa_iolp", NeededBy: "3 (federal placement test), 5 (federal buildings)",
		Steps: []string{
			"Search gsa.gov for \"Inventory of Owned and Leased Properties\" and open the IOLP page.",
			"Use its data download (Excel) for both owned buildings and leased spaces; they carry address, coordinates, rentable square feet and owned/leased.",
			"Put the files in the directory below.",
		}},
	{Name: "Building footprints (county GIS with heights/levels, else Microsoft US Building Footprints)", Dir: "footprints", NeededBy: "3 (jobs on blocks without buildings), 6 (large-block split); optional",
		Steps: []string{
			"Preferred: each county's open-data building footprints with height or levels (DC, Montgomery, Prince George's, Arlington, Fairfax, Loudoun, Alexandria, Fairfax city, Falls Church).",
			"Fallback: Microsoft US Building Footprints for DC, MD and VA (GeoJSON, several hundred MB each; mind the poller's bandwidth).",
			"Put the files in the directory below, one per source. Without them, Phase 3 skips the footprint check and Phase 6 skips the large-block split, and both say so.",
		}},
}

// --------------------------------------------------------------------- report

type report struct {
	confirmed, newer []string
	missing          []manualSource
}

func (r *Run) writeAcquireReport(rep *report, man map[string]manifestRow) error {
	var b strings.Builder
	fmt.Fprintf(&b, "# Phase 2: acquire\n\nConfig `%s` (hash %s), vintage %s, run %s.\n\n", r.Cfg.Path(), r.Cfg.Hash(), r.Cfg.Vintage, r.id)
	bySource := map[string]int{}
	var bytes int64
	for rel := range man {
		bySource[strings.SplitN(rel, string(filepath.Separator), 2)[0]]++
		if st, err := os.Stat(filepath.Join(r.dirs.Raw(""), rel)); err == nil {
			bytes += st.Size()
		}
	}
	fmt.Fprintf(&b, "## Manifest\n\n%d files, %.0f MB, in `%s`.\n\n| source | files |\n|---|---|\n", len(man), float64(bytes)/1e6, r.dirs.Manifest())
	for _, s := range slices.Sorted(maps.Keys(bySource)) {
		fmt.Fprintf(&b, "| %s | %d |\n", s, bySource[s])
	}
	b.WriteString("\n## Data years\n\n")
	for _, s := range rep.confirmed {
		fmt.Fprintf(&b, "- %s\n", s)
	}
	for _, s := range rep.newer {
		fmt.Fprintf(&b, "- **Newer:** %s. Not adopted: change the config to use it.\n", s)
	}
	b.WriteString("\n## Manual downloads\n\n")
	if len(rep.missing) == 0 {
		b.WriteString("All present.\n")
	}
	for _, m := range rep.missing {
		fmt.Fprintf(&b, "### %s\n\nNeeded by phase %s. Put files in `%s`.\n\n", m.Name, m.NeededBy, r.dirs.Raw(filepath.Join("manual", m.Dir)))
		for i, s := range m.Steps {
			fmt.Fprintf(&b, "%d. %s\n", i+1, s)
		}
		b.WriteString("\n")
	}
	p := filepath.Join(r.dirs.Root, "outputs", "acquire_report.md")
	if err := os.WriteFile(p, []byte(b.String()), 0o644); err != nil {
		return err
	}
	for _, s := range rep.newer {
		r.Logf("newer data: %s", s)
	}
	for _, m := range rep.missing {
		r.Logf("manual download needed: %s -> %s", m.Name, r.dirs.Raw(filepath.Join("manual", m.Dir)))
	}
	r.Logf("phase 2: %d files in %s; report %s", len(man), r.dirs.Manifest(), p)
	return nil
}

// --------------------------------------------------------------------- helpers

func readManifest(path string) (map[string]manifestRow, error) {
	out := map[string]manifestRow{}
	rows, err := readRows(path, manifestHeader)
	if errors.Is(err, os.ErrNotExist) {
		return out, nil
	}
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out[r["file"]] = manifestRow{r["file"], r["url"], r["download_date"], r["sha256"], r["notes"]}
	}
	return out, nil
}

func writeManifest(path string, man map[string]manifestRow) error {
	keys := slices.Sorted(maps.Keys(man))
	rows := make([][]string, 0, len(keys))
	for _, k := range keys {
		m := man[k]
		rows = append(rows, []string{m.File, m.URL, m.Date, m.SHA256, m.Notes})
	}
	return writeCSV(path, manifestHeader, rows)
}

func sha256File(path string) (string, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// listFiles lists regular files under dir, skipping partial downloads.
func listFiles(dir string) ([]string, error) {
	var out []string
	err := filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.Type().IsRegular() && !strings.HasSuffix(p, ".part") && !strings.HasSuffix(filepath.Dir(p), ".part") {
			out = append(out, p)
		}
		return nil
	})
	sort.Strings(out)
	return out, err
}
