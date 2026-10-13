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
| `<vintage>/block_moves.csv` | 6 | Moves you approve between blocks: geocoding anomalies, contractor headquarters, population on blocks without housing. field is JOBS or POP; approved must be yes. Phase 6 writes candidates to outputs/diagnostics/; copy the ones you approve here. |
| `taz_overrides.csv` | 7 | How to treat TAZs Phase 7 flags: action rake (use the computed factor anyway), factor (use the factor given) or skip (leave unraked, the default for flagged TAZs). |
