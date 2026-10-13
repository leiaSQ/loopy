# LODES + Census Block Corrections — Instruction Set for Claude Code

## How to use this file
Put this file in the project root. Start a Claude Code session with:

> Read `LODES_CORRECTIONS_PLAN.md`. Do Phase 0 and report back before writing any code.

Claude Code: work **one phase at a time**. At every **🛑 CHECKPOINT**, stop and summarize what you found. Don't continue until the user says so. If a phase can't be finished (a download is blocked, a file layout is unexpected, a number would have to be guessed), say so and stop. Never invent a value to fill the gap.

---

## Context
- **Goal:** block-level POP + JOBS (plus school enrollment) for the WMATA Compact area. The output feeds bus stop and Metro station walksheds ("people served").
- **Problems being fixed:**
  1. Multi-site public employers (school districts, colleges, county governments) report as a single worksite, so all their workers land on one HQ block.
  2. Federal jobs are missing or misplaced. Some agencies are excluded from OPM data entirely, block placement may be coarse, and military, USPS, and the intelligence agencies are absent.
  3. Other UI-coverage gaps: international organizations, embassies, Congress, railroad workers, self-employed.
  4. Contractor-HQ placement, huge blocks, geocoding anomalies, differential-privacy noise in 2020 block population, and data lag.
- **Strategy:** LODES supplies the *within-area distribution*. Known lumps get reallocated, known holes get added, and the result is controlled to MWCOG Round 10.1 TAZ totals.

### Study area (2020 county FIPS) — verify against the user's existing definition in Phase 0
| Jurisdiction | FIPS |
|---|---|
| District of Columbia | 11001 |
| Montgomery County, MD | 24031 |
| Prince George's County, MD | 24033 |
| Arlington County, VA | 51013 |
| Fairfax County, VA | 51059 |
| Loudoun County, VA | 51107 |
| Alexandria city, VA | 51510 |
| Fairfax city, VA | 51600 |
| Falls Church city, VA | 51610 |

---

## Ground rules (apply to every phase)
1. **Never modify raw data.** Raw downloads go in `data/raw/` and are read-only. All transforms write to `data/interim/` or `data/processed/`.
2. **Adjustment ledger.** Every change to a block's jobs, population, or enrollment gets a row in `data/processed/adjustment_ledger.csv` with these columns:
   `block_geoid, phase, field, delta, reason, source, source_date, confidence (high|med|low), run_id`.
   The final table must equal raw values plus the sum of ledger deltas. Write a test that asserts this.
3. **Conservation.** Every reallocation (moving jobs from a lump to schools, for example) must net to zero across blocks. Assert it in code.
4. **No silent estimates.** Any number Claude Code didn't compute from a downloaded source goes in a `data/inputs/*.csv` file the user edits, with `source` and `confidence` columns. Seed those files with names and structure only. Leave the numbers blank for the user.
5. **Verify, don't assume.** Inspect each file's actual columns and record layout before using it. Variable names in this plan are hints, not guarantees. If a URL fails, report it and list it as a manual download. Don't guess alternate URLs.
6. **Config-driven.** Every parameter lives in `config.yaml`: years, thresholds, weights, ratios.
7. **Reproducible.** One entry point (`python -m pipeline.run --phase N` or a Makefile) reruns any phase from raw data. If the project uses git, commit at the end of each phase with a descriptive message.
8. **Match the existing project.** If the user's pipeline is in R, or uses a different structure, adapt this plan to it rather than imposing the default layout below.
9. **CRS.** Store data in EPSG:4326. Do area and distance work in EPSG:26918 (NAD83 / UTM 18N) or the project's existing projected CRS.

---

## Phase 0 — Discover the existing project (no code changes)
- [ ] Map the repo: language, entry points, data folders, how LODES and Census are currently pulled, and how walksheds are built (network vs. buffer, tool used).
- [ ] Record the **LODES version, year, job type(s), and segment** currently in use. Flag immediately if JT02/JT03 (private only) or OnTheMap exports are used. Those drop all federal and state/local government jobs.
- [ ] Record the block geometry vintage (it must be 2020 tabulation blocks to match LODES8) and the population source (DHC? PL 94-171?).
- [ ] Confirm the study-area county list matches the table above.
- [ ] Check the environment for geopandas, pandas, pyogrio/fiona, shapely ≥ 2, pyyaml, requests, and matplotlib or folium. Propose installs; don't run them without approval.

🛑 **CHECKPOINT 0:** Report findings and propose a folder layout and integration points (where corrected data plugs into the existing walkshed code).

---

## Phase 1 — Scaffolding
Default layout (adapt to the existing repo):
```
config.yaml
pipeline/            # one module per phase
data/raw/ data/interim/ data/processed/ data/inputs/
outputs/diagnostics/ outputs/qa/
tests/
```
`config.yaml` skeleton:
```yaml
lodes:
  version: LODES8
  year: 2023            # latest available; confirm in Phase 2
  states: [dc, md, va]
  job_types: [JT00, JT01, JT02, JT04]
  count_basis: JT00     # JT00 = jobs, JT01 = primary jobs (people). User choice.
study_counties: ["11001","24031","24033","51013","51059","51107","51510","51600","51610"]
target_year: 2023       # year the final numbers represent
diagnostics:
  top_n_blocks: 50
  lump_min_jobs: 1500   # flag blocks above this in a sector
schools:
  central_office_share_default: null   # user sets per district in inputs
federal:
  usf_per_worker: 200   # starting assumption; calibrate in Phase 5
  replace_lodes_placement: null        # decided at Checkpoint 5a
raking:
  enabled: true
  cog_round: "10.1"
  factor_flag_low: 0.5
  factor_flag_high: 2.0
people_served_weights:  # placeholders; user decides
  pop: 1.0
  jobs: 1.0
  enr_elem: 0.0
  enr_ms: 0.0
  enr_hs: 0.0
  enr_private: 0.0
  enr_hied_commute: 0.0
presence_factor:
  enabled: false        # telework adjustment kept as a separate column, never applied to base JOBS
```
- [ ] Create `tests/` with the ledger-reconciliation and conservation tests (empty fixtures for now).

---

## Phase 2 — Acquire data
Download to `data/raw/<source>/`, and write `data/raw/MANIFEST.csv` with `file, url, download_date, sha256, notes`.

**LODES8 (automatable)**
- WAC: `https://lehd.ces.census.gov/data/lodes/LODES8/{st}/wac/{st}_wac_S000_{JT}_{year}.csv.gz` for st ∈ {dc, md, va}, JT ∈ {JT00, JT01, JT02, JT04}.
- Crosswalk: `https://lehd.ces.census.gov/data/lodes/LODES8/{st}/{st}_xwalk.csv.gz`
- Confirm the latest year available per state (the tech doc says 2023 as of format 8.4). Keep `w_geocode` as a 15-character string, never an int.

**Census 2020**
- TIGER/Line 2020 tabulation blocks (`tabblock20`) for the study-area counties.
- DHC block-level: total population, housing units, and group-quarters population by type. Look up the correct table IDs from the Census API variable list for `2020/dec/dhc`; don't hardcode guesses. Split institutional (correctional, nursing) from non-institutional (college dorms, military quarters).

**Schools**
- NCES CCD: school directory, membership by grade, school-level teacher FTE, and LEA-level staff totals (most recent year).
- NCES EDGE public school geocodes.
- NCES Private School Survey (PSS).
- IPEDS: HD (directory and coordinates), EF (fall enrollment), distance-education fields, IC (on-campus housing capacity), HR (staff).

**Federal**
- OPM Federal Workforce Data (data.opm.gov): most recent employment file with agency and duty station.
- GSA Inventory of Owned and Leased Properties (IOLP): building addresses, coordinates, rentable sq ft, owned/leased.

**Controls and geometry**
- MWCOG Round 10.1 Cooperative Forecast by TAZ, plus TAZ geometry (gis.mwcog.org → RTDC/CooperativeForecast).
- Building footprints (county GIS if available with heights or levels; otherwise Microsoft US Building Footprints).

- [ ] List every source that needs a manual download (portal, login, or JavaScript-only), with step-by-step instructions for the user.

🛑 **CHECKPOINT 2:** Show the manifest, what's missing, and the confirmed LODES year.

---

## Phase 3 — Diagnostics (read-only; produces maps and tables)
Build `data/interim/blocks_base.gpkg`: 2020 blocks in the study area joined to WAC JT00/JT01/JT02/JT04 (all CNS columns) and DHC population, housing units, and GQ.

Derived fields:
- `slgov = max(JT00 − JT02 − JT04, 0)` (approximate state and local government jobs; noise can make it slightly off)
- `fed = JT04`
- `jobs_per_acre`, `pop_per_acre`

Reports to `outputs/diagnostics/` (a GeoPackage of layers for QGIS plus a markdown summary):
- [ ] Top-N blocks by `slgov`, by CNS15 (education), by CNS20 (public administration), by CNS14 (admin/support/staffing), and by CNS04 (construction). Include the nearest named place or address via reverse lookup against the school, IOLP, and footprint layers where possible.
- [ ] **Federal placement test.** For each county, compute the share of JT04 in its top 3 blocks, and check whether those blocks contain an IOLP building or known campus. Flag counties where JT04 concentrates on blocks with no federal building.
- [ ] Blocks with jobs > 0 and no building footprint (geocoding anomalies).
- [ ] Blocks with pop > 0, housing units = 0, and GQ = 0 (differential-privacy artifacts).
- [ ] County totals: JT00, JT02, JT04, slgov, compared with COG 2020/2025 totals.

Seed `data/inputs/lump_registry.csv` from the top-N lists:
```
block_geoid, employer_name, employer_type (school_district|college|county_gov|state_gov|other),
nces_lea_id, ipeds_unitid, sector_col, jobs_in_lump, jobs_to_reallocate, central_office_keep,
action (reallocate|keep|investigate), notes, source, confidence
```
Pre-fill `block_geoid`, `sector_col`, and `jobs_in_lump`, plus a *suggested* employer name. Leave `jobs_to_reallocate`, `central_office_keep`, and `action` blank.

🛑 **CHECKPOINT 3:** The user reviews the maps and fills in `lump_registry.csv`.

---

## Phase 4 — Schools and colleges
**4a. K–12 staff reallocation (per school district lump)**
1. For each registry row with `employer_type = school_district` and `action = reallocate`:
2. Pull that LEA's schools from CCD and EDGE: location, teacher FTE, and membership by grade.
3. `staff_ratio = LEA total staff / LEA total teacher FTE` (from the CCD LEA staff file).
4. `est_staff_school = teacher_fte × staff_ratio`
5. Distribute `jobs_to_reallocate` across schools in proportion to `est_staff_school`, with integer rounding by largest remainder.
6. Subtract from the lump block and add to each school's block. Write ledger rows and assert conservation.
7. Remaining central office jobs stay at the HQ block.
- Fairfax city schools are operated by FCPS. Confirm they appear under the right LEA.
- DC charter LEAs: handle multi-campus networks (KIPP DC and similar) the same way. Single-site charters need no change.
- Schools with missing teacher FTE: report them, and impute with the LEA median FTE per student times enrollment. Mark confidence low.

**4b. Colleges**
- For college lumps, use IPEDS HR staff counts. Multi-campus institutions (NOVA, Montgomery College, GMU, UDC, etc.) often report as one unit. Create `data/inputs/college_campus_split.csv` (`ipeds_unitid, campus_name, lat, lon, share_staff, share_enrollment, source`) for the user to fill in from the institutions' own campus fact sheets.

**4c. Enrollment fields (separate columns, never added to POP)**
- `ENR_ELEM`, `ENR_MS`, `ENR_HS`: CCD membership by grade, assigned to the school's block. Put grade bands in config, defaulting to PK–5, 6–8, 9–12.
- `ENR_PRIVATE` from PSS.
- `ENR_HIED_COMMUTE` = fall headcount − on-campus housing capacity − exclusively distance-ed students, floored at 0, then split by campus. Dorm residents are already in Census GQ population; document this in the QA report.

---

## Phase 5 — Federal
**5a. Decide on placement** using the Phase 3 placement test.

🛑 **CHECKPOINT 5a:** Recommend either `replace_lodes_placement: true` (rebuild federal placement from buildings) or `false` (keep JT04 and only add missing agencies), with the evidence.

**5b. Federal building layer**
- IOLP buildings in the study area: agency, rentable sq ft, coordinates.
- Seed `data/inputs/federal_campuses.csv` for agency-owned sites that aren't in IOLP: Pentagon, NIH Bethesda, Walter Reed, FDA White Oak, Suitland Federal Center, USPTO, Fort Belvoir, JBAB, Navy Yard, Fort Myer, and so on. Columns: `site_name, agency, lat, lon, sq_ft, known_headcount, headcount_source, confidence`. The user fills in or verifies the numbers.

**5c. Allocation (if replacing)**
1. Agency × county civilian totals from OPM FWD. Choose the month that matches `target_year` and record it in the ledger.
2. Within each county, split each agency's total across its buildings by sq ft. Where a `known_headcount` exists, use it, and spread the remainder by sq ft.
3. Calibrate `usf_per_worker` against the sites with known headcounts, and report the implied ratios.
4. Subtract the LODES JT04 placement from the affected blocks and add the new allocation. Ledger rows; the county totals must reconcile.

**5d. Agencies OPM excludes**
- Seed `data/inputs/excluded_federal.csv` with **names and locations only**: NGA Springfield, CIA Langley, DIA (JBAB), FBI HQ and field office, Secret Service, ATF, DEA, ODNI, Federal Reserve Board, Judicial Branch (federal courthouses), the White House Office, and USPS (post offices and mail processing plants). Columns: `site_name, agency, lat, lon, headcount, source, confidence`. The user supplies headcounts.

**5e. Military**
- Seed `data/inputs/military.csv` (installation, lat/lon, active-duty headcount, source). The user fills it in, or it's derived from COG military employment by TAZ if available.

**5f. 2025 workforce changes**
- Add an optional `data/inputs/federal_2025_adjustments.csv` for agencies or buildings with known downsizing or relocation after the LODES year. Apply only if `target_year` > LODES year.

---

## Phase 6 — Other corrections
- [ ] **Non-UI employers:** seed `data/inputs/non_ui_employers.csv` for international organizations (World Bank, IMF, IDB, PAHO/OAS), embassies and chanceries (optionally one aggregate per cluster), Congress and the Capitol complex (House/Senate office buildings, Library of Congress, AOC, Capitol Police), and railroad employers (Amtrak at Union Station and Ivy City, CSX, NS, VRE/MARC operators). Names and locations only; the user supplies headcounts.
- [ ] **Contractor-HQ flags:** report blocks where CNS14 or CNS04 exceeds `lump_min_jobs` and is more than 50% of block jobs. **Report only by default.** Any redistribution must be approved per block and logged.
- [ ] **Large-block dasymetric split:** for blocks above an area threshold (config), allocate jobs to building footprints by floor area (footprint × levels where known), and population to residential footprints. Output sub-block points (`data/processed/allocation_points.gpkg`) that the walkshed step uses instead of block polygons. Totals must still match the block totals.
- [ ] **Geocoding anomalies:** for jobs on blocks with no buildings, list them for user review. Move jobs only on approval.
- [ ] **Population cleanup:** for blocks flagged in Phase 3 (pop > 0, HU = 0, GQ = 0), propose reassigning within the block group to blocks with housing units, in proportion to HU. Report it and apply only on approval. Keep `POP_GQ_INST` (prisons, nursing homes) in its own column so it can be excluded from "served."
- [ ] **Presence factor (optional):** compute `JOBS_PRESENT = JOBS × presence_factor[sector]` as a separate column only.

🛑 **CHECKPOINT 6:** Summary of the ledger by phase and reason, and county totals before vs. after.

---

## Phase 7 — Control to COG TAZ totals
1. Assign blocks to TAZs by largest-area overlap. Report any blocks split across TAZs with more than 20% of their area in a second TAZ.
2. Interpolate COG Round 10.1 employment (and optionally population) to `target_year`, linearly between forecast years.
3. **Fixed vs. flexible jobs:** jobs entered from `inputs/` files (schools, federal buildings with known headcounts, non-UI employers, military) are *fixed*. All other LODES-derived jobs are *flexible*.
4. `factor_TAZ = (COG_total − fixed) / flexible`. Apply the factor to flexible jobs in the TAZ.
5. Flag TAZs with factors outside `[factor_flag_low, factor_flag_high]`, with fixed > COG total, or with flexible = 0. **Don't cap automatically.** List them for the user.

🛑 **CHECKPOINT 7:** A histogram of factors, a map of flagged TAZs, and a proposed treatment for each flag.

---

## Phase 8 — Outputs and walkshed integration
Final block table `data/processed/blocks_final.gpkg` (one row per 2020 block):
```
block_geoid, county_fips, taz,
POP, POP_GQ_INST, POP_GQ_NONINST, HU,
JOBS_LODES_RAW, JOBS_ADJ, JOBS_FIXED, JOBS_FLEX_RAKED, JOBS_PRESENT (optional),
JOBS_FED, JOBS_SLGOV, JOBS_MILITARY, JOBS_NONUI,
ENR_ELEM, ENR_MS, ENR_HS, ENR_PRIVATE, ENR_HIED_COMMUTE,
PEOPLE_SERVED (weights from config), n_ledger_adjustments
```
- [ ] Hook into the existing walkshed code at the integration point agreed in Phase 0. Use `allocation_points.gpkg` where it exists.
- [ ] Produce a station/stop comparison: people served before vs. after, per station and stop, sorted by absolute change. The top 25 changes each get a one-line explanation from the ledger.

---

## Phase 9 — QA and validation
`outputs/qa/QA_REPORT.md` covering:
- [ ] Ledger reconciliation test passes (final = raw + Σ deltas).
- [ ] All reallocations conserve totals.
- [ ] No negative values; block IDs unique; CRS consistent.
- [ ] County totals compared across raw LODES, adjusted, COG, and OPM FWD (federal).
- [ ] Spot checks against the user's list of known major-employer headcounts (`data/inputs/validation_employers.csv`, filled in by the user).
- [ ] Every input CSV row with `confidence = low`, listed for follow-up.
- [ ] A short "known limitations" section: noise infusion at small blocks, LODES data year vs. target year, OPM coverage, assumptions behind enrollment weights.

🛑 **FINAL CHECKPOINT:** Present the QA report and the station before/after table.
