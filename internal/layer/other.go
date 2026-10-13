package layer

import (
	"fmt"
	"math"
	"path/filepath"
	"sort"
	"strings"
)

// Phase 6: employers outside unemployment insurance, and the anomalies Phase 3 found.
// Additions come from non_ui_employers.csv; every move of jobs or residents between
// blocks comes from a row the user approved in block_moves.csv. The large-block split
// decides building weights here; Phase 8 applies them to the final values.

var nonUISeeds = []seed{
	{"World Bank headquarters", "international organization", "11001", []string{"World Bank"}, nil},
	{"International Monetary Fund HQ1 and HQ2", "international organization", "11001", []string{"International Monetary Fund"}, nil},
	{"Inter-American Development Bank", "international organization", "11001", []string{"Inter-American Development Bank"}, nil},
	{"Pan American Health Organization", "international organization", "11001", []string{"Pan American Health"}, nil},
	{"Organization of American States", "international organization", "11001", []string{"Organization of American States"}, nil},
	{"International Chancery Center (Van Ness)", "embassies", "11001", []string{"International Chancery"}, nil},
	{"Embassy Row chanceries (Massachusetts Ave NW)", "embassies", "11001", nil, nil},
	{"U.S. Capitol", "Congress", "11001", []string{"United States Capitol"}, nil},
	{"House office buildings (Rayburn, Longworth, Cannon, Ford)", "Congress", "11001", []string{"Rayburn House Office"}, nil},
	{"Senate office buildings (Russell, Dirksen, Hart)", "Congress", "11001", []string{"Hart Senate Office", "Dirksen Senate Office"}, nil},
	{"Library of Congress (Jefferson, Madison, Adams)", "Congress", "11001", []string{"James Madison Memorial Building"}, nil},
	{"Architect of the Capitol", "Congress", "11001", nil, nil},
	{"U.S. Capitol Police headquarters", "Congress", "11001", []string{"Capitol Police"}, nil},
	{"Government Accountability Office", "Congress", "11001", []string{"Government Accountability Office"}, nil},
	{"Government Publishing Office", "Congress", "11001", []string{"Government Publishing Office"}, nil},
	{"Amtrak at Union Station", "railroad", "11001", []string{"Union Station"}, nil},
	{"Amtrak Ivy City yard", "railroad", "11001", nil, nil},
	{"CSX (Benning Yard)", "railroad", "11001", nil, nil},
	{"Norfolk Southern (Alexandria)", "railroad", "51510", nil, nil},
	{"VRE and MARC train crews", "railroad", "11001", nil, nil},
}

var blockMovesInput = Input{Name: "block_moves.csv", PerVintage: true, Phase: "6",
	Header: []string{"from_block", "to_block", "field", "amount", "reason", "approved", "source", "confidence"},
	Doc:    "Moves you approve between blocks: geocoding anomalies, contractor headquarters, population on blocks without housing. field is JOBS, POP, or JOBS_FED / JOBS_SLGOV (which move JOBS with them); approved must be yes. Candidates are in outputs/diagnostics/block_moves_proposed*.csv; copy the ones you approve here."}

var tazOverridesInput = Input{Name: "taz_overrides.csv", Phase: "7",
	Header: []string{"taz", "action", "factor", "notes", "source", "confidence"},
	Doc:    "How to treat TAZs Phase 7 flags: action rake (use the computed factor anyway), factor (use the factor given) or skip (leave unraked, the default for flagged TAZs)."}

func init() { Inputs = append(Inputs, blockMovesInput, tazOverridesInput) }

func (r *Run) other(st *stage, fp *footprints, loc *locator) error {
	c := r.Cfg
	t := st.t
	if err := r.seedInput("non_ui_employers.csv", nonUISeeds, loc, func(s seed, lat, lon, src string) []string {
		return []string{s.name, s.agency, lat, lon, src, "", "", ""}
	}); err != nil {
		return err
	}

	st.section("6 Employers outside unemployment insurance")
	if err := r.addSites(st, "non_ui_employers.csv", "site_name", "headcount", "source", "6", []string{colJobs, "JOBS_NONUI", "JOBS_FIXED"}); err != nil {
		return err
	}

	// Contractor headquarters: report only.
	st.section("6 Contractor and staffing headquarters (report only)")
	var flagged []string
	for i, id := range t.IDs {
		if t.Text("CORRECTED")[i] != "1" {
			continue
		}
		all := st.raw.Col("JT00_C000")[i]
		for _, col := range []string{"JT00_CNS14", "JT00_CNS04"} {
			v := st.raw.Col(col)[i]
			if v > c.Diagnostics.LumpMinJobs && v > 0.5*all {
				flagged = append(flagged, fmt.Sprintf("%s %s %.0f of %.0f", id, col[5:], v, all))
			}
		}
	}
	if len(flagged) == 0 {
		st.note(fmt.Sprintf("No block has over %.0f jobs in CNS14 (admin/support/staffing) or CNS04 (construction) making up more than half its jobs.", c.Diagnostics.LumpMinJobs))
	} else {
		st.note(fmt.Sprintf("%d blocks where admin/support/staffing (CNS14) or construction (CNS04) exceeds %.0f jobs and half the block, likely payroll headquarters for workers elsewhere: %s. Nothing is moved unless you add approved rows to block_moves.csv.", len(flagged), c.Diagnostics.LumpMinJobs, strings.Join(flagged, "; ")))
	}

	// Population on blocks without housing: propose moves within the block group.
	st.section("6 Population without housing")
	if err := r.proposePopMoves(st); err != nil {
		return err
	}

	// Approved moves.
	st.section("6 Approved block moves")
	if err := r.applyMoves(st); err != nil {
		return err
	}

	// Large-block split weights.
	st.section("6 Large-block split")
	if err := r.splitWeights(st, fp); err != nil {
		return err
	}

	// Presence factor: a separate column, never JOBS.
	st.section("6 Presence factor")
	if !c.Presence.Enabled {
		st.note("presence_factor.enabled is false: no JOBS_PRESENT column.")
	} else {
		st.note("JOBS_PRESENT = JOBS x the block's sector mix of presence factors (sectors without a factor count fully). Computed in Phase 8 from final JOBS.")
	}
	return nil
}

func (r *Run) proposePopMoves(st *stage) error {
	t := st.t
	var rows [][]string
	for i, id := range t.IDs {
		if t.Text("CORRECTED")[i] != "1" || t.Col(colPop)[i] <= 0 || t.Col("HU")[i] > 0 || t.Col("GQ_TOTAL")[i] > 0 {
			continue
		}
		// Other blocks in the block group with housing, by housing units.
		w := map[string]float64{}
		for j, other := range t.IDs {
			if other != id && other[:12] == id[:12] && t.Col("HU")[j] > 0 {
				w[other] = t.Col("HU")[j]
			}
		}
		if len(w) == 0 {
			continue
		}
		shares, err := largestRemainder(math.Round(t.Col(colPop)[i]), w)
		if err != nil {
			return err
		}
		for _, b := range sortedKeys(shares) {
			rows = append(rows, []string{id, b, colPop, fmt.Sprint(shares[b]), "population on a block with no housing or group quarters, by housing units in the block group", "", "PL 94-171", "med"})
		}
	}
	p := filepath.Join(r.dirs.Diagnostics(), "block_moves_proposed_pop.csv")
	if err := writeCSV(p, blockMovesInput.Header, rows); err != nil {
		return err
	}
	if len(rows) == 0 {
		st.note("No study-area block has residents without housing or group quarters (expected for 2020; see the Phase 3 summary), so nothing is proposed.")
	} else {
		st.note(fmt.Sprintf("%d proposed moves written to %s; copy the ones you approve, with approved=yes, into block_moves.csv.", len(rows), p))
	}
	return nil
}

func (r *Run) applyMoves(st *stage) error {
	rows, err := readRows(r.Cfg.InputPath(r.Inputs, blockMovesInput), blockMovesInput.Header)
	if err != nil {
		return err
	}
	n := 0
	for _, row := range rows {
		if !strings.EqualFold(row["approved"], "yes") {
			continue
		}
		v, ok, err := row.Num("amount")
		if err != nil || !ok || v <= 0 {
			return fmt.Errorf("block_moves.csv line %s: amount must be a positive number", row["_line"])
		}
		// JOBS_FED and JOBS_SLGOV moves carry the same jobs in the JOBS total too, so
		// the federal or government column does not stay behind on the old block.
		fields := map[string][]string{colJobs: {colJobs}, colPop: {colPop},
			colJobsFed: {colJobs, colJobsFed}, colJobsSLGov: {colJobs, colJobsSLGov}}[row["field"]]
		if fields == nil {
			return fmt.Errorf("block_moves.csv line %s: field %q, want JOBS, JOBS_FED, JOBS_SLGOV or POP", row["_line"], row["field"])
		}
		if row["reason"] == "" || row["source"] == "" || !validConfidence(row["confidence"]) {
			return fmt.Errorf("block_moves.csv line %s: reason, source and confidence are required", row["_line"])
		}
		for _, f := range fields {
			err = st.l.Move(st.t, row["from_block"], map[string]float64{row["to_block"]: v},
				Entry{Phase: "6", Field: f, Reason: "approved: " + row["reason"], Source: row["source"], Confidence: row["confidence"]})
			if err != nil {
				return fmt.Errorf("block_moves.csv line %s: %w", row["_line"], err)
			}
		}
		n++
	}
	st.note(fmt.Sprintf("%d approved moves applied from block_moves.csv.", n))
	return nil
}

// splitPoint is one building's share of its block's residents or jobs.
type splitPoint struct {
	Block, Building string
	Lon, Lat        float64
	PopW, JobW      float64 // shares within the block; each sums to 1 over the block
}

// splitWeights picks the blocks too large for one point to stand for them and shares
// them out over their buildings by floor area: residents over residential buildings,
// jobs over the rest. Untagged buildings ("yes") are used only when a block has none
// of the kind needed.
func (r *Run) splitWeights(st *stage, fp *footprints) error {
	minAcres := r.Cfg.Diagnostics.LargeBlockAcres
	if minAcres <= 0 {
		st.note("diagnostics.large_block_acres is 0: no block is split.")
		return nil
	}
	if fp == nil {
		st.note("No footprints: no block is split.")
		return nil
	}
	byBlock := map[string][]int{}
	for i, b := range fp.Block {
		byBlock[b] = append(byBlock[b], i)
	}
	t := st.t
	var nBlocks, nPts int
	for i, id := range t.IDs {
		if st.b.Acres(i) < minAcres || len(byBlock[id]) < 2 {
			continue
		}
		popW, jobW, anyW := map[string]float64{}, map[string]float64{}, map[string]float64{}
		for _, k := range byBlock[id] {
			b := fp.B[k]
			f := floorArea(b)
			switch buildingClass(b.Kind) {
			case "res":
				popW[b.ID] = f
			case "work":
				jobW[b.ID] = f
			case "any":
				anyW[b.ID] = f
			}
		}
		if len(popW) == 0 {
			popW = anyW
		}
		if len(jobW) == 0 {
			jobW = anyW
		}
		if len(popW) == 0 && len(jobW) == 0 {
			continue
		}
		norm := func(m map[string]float64) {
			var s float64
			for _, v := range m {
				s += v
			}
			for k := range m {
				m[k] /= s
			}
		}
		norm(popW)
		norm(jobW)
		ids := map[string]bool{}
		for k := range popW {
			ids[k] = true
		}
		for k := range jobW {
			ids[k] = true
		}
		for _, k := range byBlock[id] {
			b := fp.B[k]
			if !ids[b.ID] {
				continue
			}
			st.split = append(st.split, splitPoint{Block: id, Building: b.ID, Lon: b.Lon, Lat: b.Lat, PopW: popW[b.ID], JobW: jobW[b.ID]})
			nPts++
		}
		nBlocks++
	}
	sort.SliceStable(st.split, func(a, b int) bool { return st.split[a].Block < st.split[b].Block })
	st.note(fmt.Sprintf("%d blocks of %.0f acres or more with at least two buildings are split over %d building points (residents by residential floor area, jobs by other floor area; one storey where OSM has no levels). The points are written in Phase 8 with the final values; enrollment stays at the block's internal point.", nBlocks, minAcres, nPts))
	return nil
}
