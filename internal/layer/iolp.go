package layer

import (
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// GSA's Inventory of Owned and Leased Properties: the federal buildings GSA controls,
// with rentable square feet. It has no agency or tenant, and agency-owned campuses
// (NIH, the Pentagon, military bases) are not in it: those are federal_campuses.csv.

type iolpBuilding struct {
	ID, Address, Occupancy string
	Lon, Lat               float64
	RSF, Vacant            float64
	VacantKnown            bool
}

// Occupied is rentable floor area less known vacancy.
func (b iolpBuilding) Occupied() float64 {
	if b.VacantKnown {
		return max(b.RSF-b.Vacant, 0)
	}
	return b.RSF
}

// loadIOLP reads every CSV in raw/manual/gsa_iolp with federal.iolp_cols. It returns
// nil without error when there are no CSVs or no mapping.
func (r *Run) loadIOLP() ([]iolpBuilding, error) {
	col := r.Cfg.Federal.IOLPCols
	files, _ := listFiles(r.dirs.Raw(filepath.Join("manual", "gsa_iolp")))
	var csvs []string
	for _, f := range files {
		if strings.EqualFold(filepath.Ext(f), ".csv") {
			csvs = append(csvs, f)
		}
	}
	if len(csvs) == 0 || len(col) == 0 {
		return nil, nil
	}
	need := []string{}
	for _, k := range []string{"id", "address", "lat", "lon", "sqft", "vacant_sqft", "occupancy"} {
		if col[k] == "" {
			return nil, fmt.Errorf("federal.iolp_cols.%s is not set", k)
		}
		need = append(need, col[k])
	}
	num := func(s string) (float64, bool) {
		v, err := strconv.ParseFloat(strings.ReplaceAll(strings.TrimSpace(s), ",", ""), 64)
		return v, err == nil
	}
	seen := map[string]bool{}
	var out []iolpBuilding
	for _, f := range csvs {
		rows, err := readRows(f, need)
		if err != nil {
			return nil, err
		}
		for _, row := range rows {
			b := iolpBuilding{ID: row[col["id"]], Address: row[col["address"]], Occupancy: row[col["occupancy"]]}
			if seen[b.ID] {
				continue // state exports overlap at nothing today, but a reexport might
			}
			seen[b.ID] = true
			lat, ok1 := num(row[col["lat"]])
			lon, ok2 := num(row[col["lon"]])
			if !ok1 || !ok2 || lat == 0 {
				continue
			}
			b.Lat, b.Lon = lat, lon
			b.RSF, _ = num(row[col["sqft"]])
			b.Vacant, b.VacantKnown = num(row[col["vacant_sqft"]])
			out = append(out, b)
		}
	}
	return out, nil
}
