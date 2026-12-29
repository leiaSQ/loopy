# loopy

Go CLI that records WMATA bus GTFS-Realtime every 5 seconds and makes static map figures
for judging scheduled loop deviations: how long a loop costs the riders going through it,
against how many residents and jobs only the loop's stops reach on foot.

`loopy -h` is the guided tour; `loopy -h TOPIC` has the detail for every command.

## Quick start

```sh
go build -o loopy ./cmd/loopy
echo 'WMATA_API_KEY=...' > ~/.config/loopy.env && chmod 600 ~/.config/loopy.env

contrib/poll-when-keyed.sh &        # or install contrib/loopy-poll.service
./loopy fetch gtfs                  # static GTFS, kept by date
./loopy fetch osm                   # streets and paths (~670 MB, rate-capped)
./loopy fetch census                # 2020 blocks + LODES jobs (~440 MB)
./loopy fetch rail                  # Metrorail stations, to spot transfer loops
./loopy fetch layer                 # sources for the corrected people layer (see below)
./loopy layer                       # build it: residents + jobs + students by block

./loopy ridership demo              # made-up boardings, to try the ridership reports

./loopy routes -write               # find frequent routes with loops -> loopy.json
./loopy speed -group frequent-loops # observed vs scheduled speed, per pattern
./loopy map -group A40 -period pm -out a40-pm.pdf
./loopy loop -out loop.pdf C13-d0-1 # the report and its figure
./loopy loop -out loops.pdf all     # every configured loop
./loopy access -tex access.tex F20-d0-1 P60-d0-1   # destinations in reach with and without loops
./loopy divert -loop P40-d0-1                      # other routes sent through a cut loop's streets
./loopy shed -loop P40-d0-1 -divert P14-58 "Port Towns Elementary"   # 60 minutes from a pin, before and after
./loopy circuity frequent-loops                    # route length over the most direct legal drive

./loopy rail import                 # Metrorail plan layers from the ArcGIS GDB (needs ogr2ogr)
./loopy rail fetch                  # feeder operators' bus GTFS (rate-capped)
./loopy rail -csv stations.csv      # station pairs before/after the plan in rail.json
./loopy rail pair "Columbia Heights" Rosslyn
./loopy rail stage                  # construction order at a fixed rate of track a year
./loopy rail table                  # score every buildable set of projects once (~1 h, resumable)
./loopy rail -svg plans.svg stage   # the three best schedules, drawn as team timelines
./loopy rail -out site web          # the planning page (static; see "Publishing the planner")
```

Everything goes under `data/` (`-data` to move it). The API key lives outside the repo.

## How it works

| step | where | notes |
|---|---|---|
| collect | `internal/rt` | raw protobuf snapshots, zstd, one file per poller session per day; nothing is filtered on the way in, so every analysis can be recomputed |
| schedule | `internal/gtfs` | every static GTFS version kept by date; RT is matched against the one in force that day |
| loops | `internal/loop/detect.go` | pairs of points on a shape where along-route distance far exceeds the straight line |
| speeds | `internal/speed` | pings placed on the shape monotonically (the earliest close pass ahead), so loops and out-and-backs match the right pass; speeds include dwell |
| walking | `internal/walkshed` | OSM pedestrian graph, multi-source Dijkstra; walksheds are reached street segments, not polygons |
| people | `internal/census` | TIGER 2020 blocks (POP20) + LODES8 WAC jobs; a block counts when its internal point is within the walk distance |
| corrected people | `internal/layer` | `loopy layer`: LODES and Census corrected per `LODES_CORRECTIONS_PLAN.md`, every change in a ledger; `loop` and `map` use it by default (`-people raw` for the old counts), and count its large blocks building by building |
| cost/benefit | `internal/loop/analyze.go` | loop time vs bypass at each run's own corridor speed; residents/jobs only the loop serves; Metro stations only the loop reaches |
| access to destinations | `internal/access` | `loopy access`: jobs, schools, hospitals, groceries and universities the average resident reaches in 60 min by transit and on foot, and how many residents reach the average job, school, ... near the loop, today, with a loop cut, and with its bus hours reinvested as frequency; needs `loopy rail fetch` for the other operators' timetables |
| diversions, sheds | `internal/access/divert.go`, `shed.go` | `loopy divert`: another route sent through a cut loop's streets, paid for by the hours the cut saves (`diversions` in `loopy.json`); `loopy shed`: a figure of everywhere within 60 minutes of a pin, today, with a loop cut, and with a diversion |
| circuity | `internal/circuity`, `internal/osm/drive.go` | `loopy circuity`: route length over the shortest legal drive between its ends, without highways or restricted roads the route does not use itself |
| rail plans | `internal/rail` | `loopy rail`: today's network from the rail GTFS, plan services from `rail.json`; resident×job station pairs within a door-to-door time, before and after, and what each plan segment adds |
| ridership | `internal/ridership`, `internal/tns` | `loopy ridership`: average-weekday boardings and alightings by stop and route, from an Oracle table named in `tnsnames.ora` to a CSV |
| figures | `internal/render` | tdewolff/canvas to PDF/SVG/PNG; every layer optional |

Everything is projected to UTM 18N (metres) on input; there is no cgo dependency besides
an optional zlib speedup in the OSM reader (`CGO_ENABLED=0` works).

## Corrected people layer

`loopy layer` builds residents, jobs and students per 2020 block from raw downloads,
in nine phases (`loopy -h layer`). Everything that changes with a data release is in
`layer.json`; for Census 2030 / LODES9, copy it, change the vintage and source fields,
and run the same commands with `-layer-config`. Numbers the pipeline cannot download
come only from the hand-edited CSVs in `layer/inputs/` (each with source and confidence),
and every change to a block lands in `adjustment_ledger.csv`; the build checks that the
final table equals raw plus the ledger. Three sources need a browser (MWCOG forecast,
OPM workforce file, GSA IOLP); `data/layer/<vintage>/outputs/acquire_report.md` says
where to put them. Reading the COG geodatabase needs GDAL's `ogr2ogr`.

Reports: `outputs/diagnostics/summary.md` (phase 3), `outputs/run_report.md` (phases
4-8), `outputs/qa/QA_REPORT.md` and `outputs/qa/served_before_after.md`.

## Ridership

`loopy loop` and `loopy map` use boardings and alightings by stop when there is a file in
`data/ridership/`. On a machine that can reach the Oracle database (no Oracle client needed):

```sh
export TNS_ADMIN=/path/to/dir       # the directory holding tnsnames.ora
export LOOPY_ORACLE_USER=... LOOPY_ORACLE_PASSWORD=...
./loopy ridership init              # writes ridership.json (git-ignored)
./loopy ridership aliases           # names in tnsnames.ora, for tns_alias
./loopy ridership check             # log in
./loopy ridership describe SCHEMA.TABLE   # columns, for the query
./loopy ridership -from 2026-09-01 -to 2026-11-30 pull
```

Then copy `data/ridership/<date>.csv` into the same place here; the newest is used.
`loopy -h ridership` says what the query must return. Until there is real data,
`loopy ridership demo` writes made-up numbers, used only when asked for with
`-ridership data/ridership/demo.csv` and labelled as demo data wherever they appear.

## Rail expansion

`rail.json` holds a Metrorail plan as services (ordered station lists with a class), run
as often as the track allows (24 trains an hour on a trunk, 15 at a terminus, 7.5 on a
pocket-track turn, all in `params.capacity`), plus variants that take parts out so the report can say what each adds. Today's
network comes from WMATA's rail GTFS, timetable and peak headways included; new legs are
timed along the plan's drawn lines with a run-time model calibrated against that
timetable. People reach stations on foot or by one feeder bus ride: Metrobus plus
Ride On, TheBus, Fairfax Connector, ART, DASH, CUE and Loudoun (`loopy rail fetch`).
`RAIL_EXTENSIONS.md` summarises what each extension of the current plan adds. The plan's geometry is read from the ArcGIS geodatabase named in `rail.json`
by `loopy rail import`; the Inner Loop's stations, placed by hand, are in
`rail/inner_loop_stations.csv`. `loopy -h rail` has the method and its limits.

## Publishing the planner

`loopy rail web` writes a static page into `site/`: `index.html`, `data.js` (the projects,
default assumptions and the table of pairs) and `plan.js` (the staging search compiled to
WebAssembly from `cmd/loopyweb`). Visitors set the schedule, money, unit costs and growth;
the browser finds and draws the three best plans. Nothing runs on a server, so any static
host works. The wasm and the data are gzipped inside `.js` files, because some hosts only
accept certain file types.

It is published with GitHub Pages from the `gh-pages` branch of this repository (Pages for a
private repository needs GitHub Pro), at https://metro.wertebach.us:

1. Once: create the branch as a worktree, outside the main checkout:
   `git worktree add --orphan -b gh-pages ../loopy-pages`. In the repository's Settings →
   Pages, set Source to "Deploy from a branch", `gh-pages`, `/ (root)`.
2. Once: the branch carries a `CNAME` file naming `metro.wertebach.us`; enter the same
   under Custom domain. At the DNS host for wertebach.us, add a CNAME record `metro` →
   `leiasq.github.io`. Verify the domain under the account's Settings →
   Pages to block takeovers, then tick "Enforce HTTPS" once the certificate is issued.
3. Each time: `./loopy rail -out ../loopy-pages web`, then commit and push in
   `../loopy-pages` (`git add -A && git commit -m "planner: model of DATE" && git push -u origin gh-pages`).
   Rerun `loopy rail table` first only if the network inputs changed.

Pages also serves `.wasm`, but the site keeps the wasm and data gzipped inside `.js` files,
so any static host can serve it unchanged.

## Checks

```sh
go test ./...      # includes PROJ agreement, loop-shape matching, walkshed geometry,
                   # and, once downloaded, DC blocks summing to the 2020 count (689,545)
go vet ./...
```

`loopy speed` prints scheduled beside observed speed for each pattern; a large gap is the
first sign of a matching problem. `loopy archive -day D` shows how often buses really
report (about every 8 s), which bounds how fine speed bins can usefully be.

## Known limits

- One-way streets and turn restrictions are not modelled in the bypass route (they are in
  `loopy circuity`, which does not check bridge heights or whether a bus fits a street).
- Block coverage uses each block's internal point; large suburban blocks are all-or-nothing
  unless the corrected layer is built, which splits blocks over 40 acres by OSM building.
- Transfer value is flagged (Metrorail within 250 m) but not quantified; loop time at a
  station can include a scheduled hold.
- Stop-level ridership counts who gets on and off inside a loop, not who rides through
  (`-riders` gives a rough through-rider multiplier). The Oracle pull has been tested only
  without a database; run `loopy ridership check` first.
- Loop detection is geometric; check each hit on its figure before drawing conclusions.
- `loopy access` takes timetables at their word: a loop scheduled for less time than buses
  really take saves less there than in `loopy loop`. MARC, VRE, fares and crowding are left out.
- `loopy rail` feeds stations with one bus ride (Metrobus and the local operators in
  `rail.json`, today's bus network in every scenario), ignores crowding and fleet size,
  and waits half the headway the track capacity allows.
