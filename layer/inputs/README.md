# Layer inputs

User-edited CSVs read by `loopy layer`. Written by `loopy layer -phase 1` with headers only;
the pipeline seeds names and locations where the plan says to, but never numbers. Every row needs
`source` and `confidence` (high|med|low). Files in a vintage subdirectory are keyed by that
vintage's block GEOIDs; the rest are keyed by lat/lon and carry over to the next Census.

## Locations

Rows the pipeline seeds get lat/lon from OpenStreetMap, read from the same extracts as `loopy fetch osm`:

- Campuses and bases (NIH, Fort Belvoir, Goddard, Joint Base Andrews...) are located at the centroid of the OSM outline with exactly that name, mapped as landuse, military, amenity, office or government areas (multipolygon or boundary relations included). A campus spans many blocks: the Phase 5 placement test counts every block inside the outline as on the campus, while a headcount you enter goes to the block holding the centroid.
- Single-building sites (courthouses, headquarters) are located at the largest OSM building whose name contains the site's name.
- Either way the match must lie in the expected county. `location_source` cites the OSM element (w = way, r = relation) so it can be checked at openstreetmap.org/way/ID or /relation/ID.
- Blank lat/lon means OSM had no match: fill it by hand. Each run also fills blank lat/lon of seeded names in files you have already edited, and never changes a location you entered.
- Locations added by hand (2026-10-13: the DC VA Medical Center, the Capitol grounds and the Fairfax County Government Center in federal_campuses.csv; the Mark Center, ATF, DEA, ODNI, the Greenbelt courthouse and three USPS processing plants in excluded_federal.csv) come from a web search: `location_source` names the page each address came from, and the coordinates are that address run through the U.S. Census Geocoder (geocoding.geo.census.gov, Public_AR_Current benchmark), which interpolates along the street, so the point can sit at the curb rather than on the building. Exceptions are noted in the row: ODNI's private campus road has no Census address ranges, so the OSM building tagged with that address is used; the Capitol is the National Geodetic Survey point of the Statue of Freedom. The two USPS plant addresses marked UNVERIFIED come from third-party listings and should be confirmed.
- USPS facilities could also come from USPS itself: the Web Tools Post Office Locator V2 API (needs USPS to grant extra permissions to a Web Tools user ID; it covers retail post offices, likely not processing plants) or the paid PostalPro Post Office and blue collection box datasets (postalpro.usps.com/gis). Neither is wired in.

The pipeline never seeds a number: headcounts, square feet and shares are yours, each with its source and confidence.

| file | phase | what |
|---|---|---|
| `<vintage>/lump_registry.csv` | 3, 4 | Blocks holding a multi-site employer's jobs. Phase 3 seeds block_geoid, sector_col, jobs_in_lump and a suggested employer_name. You set employer_type (school_district|college|county_gov|state_gov|other), the NCES LEA or IPEDS id, jobs_to_reallocate, central_office_keep and action (reallocate|keep|investigate). |
| `college_campus_split.csv` | 4b | Campuses of institutions IPEDS reports as one unit (NOVA, Montgomery College, GMU, UDC...). Shares per unitid must sum to 1; take them from the institution's campus fact sheets. |
| `federal_campuses.csv` | 5b | Agency-owned federal sites missing from GSA IOLP (Pentagon, NIH Bethesda, ...). Fill or verify sq_ft and known_headcount. |
| `excluded_federal.csv` | 5d | Federal employers OPM's data leaves out (intelligence agencies, Federal Reserve Board, courts, USPS...). Headcounts are yours to supply. |
| `military.csv` | 5e | Active-duty military by installation; not in LODES. |
| `federal_2025_adjustments.csv` | 5f | Known downsizing or relocation after the LODES year. Applied only when target_year is later than the LODES year. |
| `non_ui_employers.csv` | 6 | Employers outside unemployment-insurance coverage: international organizations, embassies, Congress and the Capitol complex, railroads. |
| `validation_employers.csv` | 9 | Known major-employer headcounts to spot-check the final layer against; jobs within radius_m of the point are compared. |
| `<vintage>/block_moves.csv` | 6 | Moves you approve between blocks: geocoding anomalies, contractor headquarters, population on blocks without housing. field is JOBS, POP, or JOBS_FED / JOBS_SLGOV (which move JOBS with them); approved must be yes. Candidates are in outputs/diagnostics/block_moves_proposed*.csv; copy the ones you approve here. |
| `taz_overrides.csv` | 7 | How to treat TAZs Phase 7 flags: action rake (use the computed factor anyway), factor (use the factor given) or skip (leave unraked, the default for flagged TAZs). |
