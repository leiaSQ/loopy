package main

// Tiered command-line help, after ADCgo's. `loopy -h` prints the overview: every
// subcommand and the handful of knobs that matter, one line each. `loopy -h TOPIC` (or
// `loopy CMD -h`) prints a topic page whose FLAGS section renders the real FlagSet
// entries, so the detail can never drift from the flags the binary accepts.
// `loopy -h all` is the unabridged dump.
//
// The one structural difference from ADCgo: flags live on per-subcommand FlagSets, not
// flag.CommandLine, so a topic names the command whose flags it renders.

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"unicode"
)

const helpWidth = 88

// helpTopic is one page of the second tier. body lines are wrapped unless they start
// with two spaces (verbatim: examples and tables) or "- " (bullet, hanging indent).
// flags names entries of cmd's FlagSet; a topic with cmd "" documents the common flags
// every subcommand shares.
type helpTopic struct {
	key     string
	aliases []string
	title   string
	cmd     string
	usage   []string
	body    []string
	flags   []string
	see     []string
}

// helpTopics is the registry. Every flag of every subcommand appears in at least one
// topic (TestHelpTopicsCoverEveryFlag enforces both directions).
var helpTopics = []helpTopic{
	{
		key:     "common",
		aliases: []string{"data", "config", "global"},
		title:   "flags every subcommand takes",
		body: []string{
			"Everything loopy downloads or records lives under -data. Nothing outside it is written except -out files.",
			"",
			"  data/rt/vp/YYYY-MM-DD/HHMMSS.zst     raw GTFS-RT vehicle-position snapshots",
			"  data/gtfs/bus/YYYY-MM-DD.zip         static GTFS, one zip per distinct version",
			"",
			"-config is optional until you need route groups or loops; without it, a route_id works anywhere a group name does.",
		},
		flags: []string{"data", "config"},
		see:   []string{"init", "poll"},
	},
	{
		key:   "init",
		title: "write a starter loopy.json",
		cmd:   "init",
		usage: []string{"loopy init [-config loopy.json]"},
		body: []string{
			"Writes an example config with one group and one loop for you to edit. Refuses to overwrite an existing file.",
			"",
			"- groups: name -> list of GTFS route_ids. Anywhere loopy takes -group you can also pass route_ids directly, comma-separated.",
			"- loops: one entry per scheduled deviation: the route, its direction_id, the stop where it leaves the corridor, the stop where it rejoins, and optional lon/lat bypass waypoints for the straight-through path.",
			"- periods: named time-of-day windows. The defaults are am, midday, pm, evening, weekend and all.",
		},
		flags: []string{},
		see:   []string{"common"},
	},
	{
		key:     "poll",
		aliases: []string{"collect", "rt", "realtime"},
		title:   "record GTFS-RT vehicle positions",
		cmd:     "poll",
		usage:   []string{"WMATA_API_KEY=... loopy poll [-interval 5s] [-feed vp|tu]"},
		body: []string{
			"Runs until interrupted. Every -interval it fetches the feed and appends the raw protobuf to the day's archive, skipping snapshots whose header timestamp has not moved. Nothing is decoded or filtered on the way in: every later analysis is recomputed from these files, so start this first and leave it running.",
			"",
			"At 5 s that is ~17,300 calls a day, inside WMATA's default key quota. Consecutive failures back off exponentially up to -max-backoff; a rejected key (401/403) stops the poller rather than burn quota.",
			"",
			"Storage is about 17k snapshots a day, compressed several-fold by zstd; `loopy archive` shows the real size.",
			"",
			"To keep it running across logouts, see contrib/loopy-poll.service.",
			"",
			"    export WMATA_API_KEY=xxxxxxxx",
			"    loopy poll -data ~/loopy-data",
		},
		flags: []string{"interval", "feed", "url", "max-backoff", "stats"},
		see:   []string{"archive", "common"},
	},
	{
		key:     "archive",
		aliases: []string{"status"},
		title:   "what has been recorded",
		cmd:     "archive",
		usage:   []string{"loopy archive [-feed vp] [-day YYYY-MM-DD]"},
		body: []string{
			"Without -day, lists each recorded day with its file count and size. With -day, decodes that day and reports snapshots, distinct vehicle reports, vehicles, routes, and the median gap between a bus's consecutive reports — the true sampling rate, which can be slower than the polling rate.",
		},
		flags: []string{"feed", "day"},
		see:   []string{"poll"},
	},
	{
		key:     "fetch",
		aliases: []string{"download", "gtfs", "osm", "census"},
		title:   "download static inputs",
		cmd:     "fetch",
		usage:   []string{"loopy fetch gtfs", "loopy fetch osm", "loopy fetch census", "loopy fetch rail", "loopy fetch [-layer-config F] layer"},
		body: []string{
			"- gtfs: WMATA's static bus GTFS into data/gtfs/bus/<today>.zip, unless identical to the newest one there. Run it whenever WMATA publishes a schedule change, or daily from cron. RT data is matched against the zip in force on the day it was recorded, because a new schedule renumbers trip_ids. Without an API key, pass the Mobility Database mirror with -url.",
			"- osm: Geofabrik extracts for DC, Maryland and Virginia (~670 MB). The first map or loop run reads them once into data/osm/network.gob, keeping only streets and paths inside the WMATA area.",
			"- census: 2020 TIGER/Line block shapefiles, which carry POP20, and LEHD LODES8 workplace job counts, for the same three states (~440 MB).",
			"- rail: WMATA's rail GTFS, read only for station and entrance locations; the loop report uses them to spot loops that exist for a Metro transfer.",
			"- layer: everything the corrected people layer is built from (same as loopy layer -phase 2; see loopy -h layer).",
			"",
			"Downloads are rate-capped (-rate) so a running poller keeps its bandwidth, and an interrupted one resumes from its .part file.",
		},
		flags: []string{"url", "force", "rate", "layer-config"},
		see:   []string{"common", "map", "layer"},
	},
	{
		key:     "layer",
		aliases: []string{"people", "lodes", "corrections", "students", "enrollment"},
		title:   "build the corrected residents + jobs + students layer",
		cmd:     "layer",
		usage:   []string{"loopy layer -phase 1                 scaffold dirs and input CSVs", "loopy fetch layer                    phase 2: download (rate-capped, resumable)", "loopy layer [-phase N]               rebuild from raw through phase N (default: all)"},
		body: []string{
			"Raw LODES puts every job of a multi-site public employer (a school district, a county) on its headquarters block, misplaces or omits federal jobs, and has no military, embassies, international organizations or Congress. This pipeline starts from LODES and the decennial block counts and corrects them, following LODES_CORRECTIONS_PLAN.md:",
			"",
			"  1 scaffold     data/layer/<vintage>/{raw,interim,processed,outputs}, input CSV headers",
			"  2 acquire      TIGER blocks, PL 94-171, LODES WAC by job type, schools, OSM; raw/MANIFEST.csv",
			"  3 diagnostics  top lump blocks, federal placement test, OSM building coverage; seeds lump_registry.csv",
			"  4 schools      district and college lumps spread to campuses; ENR_* enrollment columns",
			"  5 federal      OPM vs LODES evidence, agencies OPM omits, military; optional rebuilt placement",
			"  6 other        non-UI employers; anomalies moved only where you approve; large blocks split by building",
			"  7 control      flexible jobs raked to MWCOG TAZ totals; fixed jobs kept",
			"  8 final        processed/blocks_final.gpkg + .csv, which loop and map read; before/after per loop stop",
			"  9 QA           outputs/qa/QA_REPORT.md",
			"",
			"Every change after the raw table goes through processed/adjustment_ledger.csv, and the final table must equal raw plus the sum of the ledger, which the build checks. Reallocations must net to zero. Numbers the pipeline cannot compute from a download come only from the CSVs under -inputs, each row with its source and confidence; phases whose inputs are still blank change nothing and say so.",
			"",
			"Raw downloads are never modified. A rebuild never touches the network, so rerunning after editing an input is cheap and gives the same result. Three sources need a browser (COG forecast, OPM workforce file, GSA IOLP); phase 2's outputs/acquire_report.md says where to put them. Building footprints are OpenStreetMap's, from the same extracts as loopy fetch osm. The COG geodatabase is read through GDAL's ogr2ogr, the one external tool.",
			"",
			"Checkpoints: after phase 3, fill in lump_registry.csv; at phase 5, set federal.replace_lodes_placement from the evidence in outputs/run_report.md and fill headcounts in excluded_federal.csv and military.csv; at phase 7, review flagged TAZs (fill the fixed inputs first, then override in taz_overrides.csv). Every phase reruns whole from raw, so do them in any order and rerun.",
			"",
			"New data (Census 2030, LODES9): copy layer.json, change vintage, census_api.dataset, lodes.version/year and target_year, and run the same commands with -layer-config. Census variable names are checked against the dataset before use, so a renamed table fails loudly. Lat/lon inputs carry over; block-keyed inputs start fresh under inputs/<vintage>/.",
		},
		flags: []string{"phase", "layer-config", "inputs", "rate", "force", "compare", "walk"},
		see:   []string{"fetch", "loop", "map"},
	},
	{
		key:     "routes",
		aliases: []string{"detect", "frequent"},
		title:   "find frequent routes with loop deviations",
		cmd:     "routes",
		usage:   []string{"loopy routes [-max-headway 13] [-all] [-write]"},
		body: []string{
			"Reads the newest static GTFS, measures each route's weekday headways in four 3-hour windows from 7am to 7pm, and looks for loop deviations in the shape of every stopping pattern.",
			"",
			"A deviation is a stretch where the route travels much further than the straight line between its ends: along - 2 x straight >= -min-excess. Maximising that score lands on the junctions where the route leaves and rejoins its corridor, and it catches lollipop loops, out-and-back spurs, and U-shaped detours that rejoin further down. Turnaround loops at a route's ends are hidden unless -terminal.",
			"",
			"Detection is geometric, so check each hit on a map: a route that simply bends around a park can score too. -write adds the hits to the config as loops named ROUTE-dDIR-N with their entry and exit stops, plus a frequent-loops group; entries already there are kept.",
			"",
			"    loopy routes -write",
			"    loopy loop -out loop.pdf A40-d0-1",
		},
		flags: []string{"max-headway", "all", "infrequent", "terminal", "write", "min-excess"},
		see:   []string{"loop", "init"},
	},
	{
		key:     "speed",
		aliases: []string{"speeds", "match"},
		title:   "observed speeds along routes",
		cmd:     "speed",
		usage:   []string{"loopy speed -group G [-period P] [-days SEL] [-geojson FILE]"},
		body: []string{
			"Replays the RT archive for the selected routes and days, matches every bus's pings to its trip's shape, and bins speed along the shape.",
			"",
			"- Matching: each ping is placed on the shape no further back than 30 m behind the last and at the earliest close pass ahead. That is what keeps a loop or out-and-back route on the right pass of a street it uses twice. Pings over 60 m off the shape are dropped; before the first and after the last match they count as layover, in between as rejections.",
			"- Speed: the time between two pings is shared among the bins they span; time stopped is charged to the bin the bus is in. A bin's speed for one run is its length over its time, so dwells count, as they do for riders.",
			"- The table compares each pattern's median observed speed with its scheduled speed. They should be close; a large gap means a matching problem worth looking at.",
			"",
			"-geojson writes every bin with n/p15/p50/p85 for every period, for styling in QGIS.",
		},
		flags: []string{"group", "days", "period", "bin", "geojson"},
		see:   []string{"map", "periods", "archive"},
	},
	{
		key:     "periods",
		aliases: []string{"period", "timeofday"},
		title:   "time-of-day periods",
		body: []string{
			"Speeds and loop times are reported per period. The defaults are weekday am 06-09, midday 09-15, pm 15-19, evening 19-24; weekend 06-24; and all. Override them in the config:",
			"",
			"    \"periods\": [{\"name\": \"am\", \"start\": \"06:30\", \"end\": \"09:30\", \"days\": [\"mon\",\"tue\",\"wed\",\"thu\",\"fri\"]}]",
			"",
			"Times are service-day clock time in America/New_York and may run past 24:00 (\"26:00\" is 2 am the next morning, still the previous day's service).",
		},
		see: []string{"speed", "loop"},
	},
	{
		key:     "map",
		aliases: []string{"figure", "plot", "layers"},
		title:   "draw a map figure",
		cmd:     "map",
		usage:   []string{"loopy map -group G [-layers L] [-period P] -out FILE.pdf|svg|png", "loopy map -loop NAME -out FILE"},
		body: []string{
			"Layers, bottom to top:",
			"- blocks: Census blocks shaded by residents + jobs per km² of land, in fixed classes so figures compare (from -people: the corrected layer or raw counts).",
			"- walkshed: street segments within -walk metres of the routes' stops along the walk network, drawn wide. With -loop: loop-only stops' shed in teal over the rest of the route's in grey.",
			"- paths, roads: OSM footways (dashed) and roads styled by class.",
			"- bypass (with -loop): the routed straight-through path, dashed.",
			"- speed / routes: each direction of each route's busiest pattern, offset to the right of travel; coloured by observed speed when RT data exists, else in the route's GTFS colour.",
			"- stops, rail, labels: bus stops (loop-only ones in green; with a ridership file, sized so area follows boardings + alightings on the routes drawn, on a scale set by each figure's busiest stop), Metrorail stations (after loopy fetch rail), and the major streets in view.",
			"",
			"Missing data drops a layer with a log line instead of failing, so a figure works from the first day: routes only with nothing downloaded, speeds once poll has run, streets and blocks after fetch osm and fetch census.",
			"",
			"    loopy map -group frequent-loops -period pm -out pm.pdf",
			"    loopy map -group C13,P60 -layers default,-blocks -out se.png",
		},
		flags: []string{"group", "loop", "layers", "out", "period", "days", "bin", "walk", "width", "pad", "bbox", "title", "compare", "approach", "people", "layer-config", "ridership"},
		see:   []string{"loop", "speed", "fetch", "ridership"},
	},
	{
		key:     "loop",
		aliases: []string{"report", "deviation", "detour"},
		title:   "is a loop worth it",
		cmd:     "loop",
		usage:   []string{"loopy loop [flags] NAME...", "loopy loop -out loop.pdf all"},
		body: []string{
			"For a loop from the config, two sides of the ledger:",
			"",
			"Cost to through-riders. For every observed run: the time from the entry stop to the exit stop, and the same bus's speed on the corridor within -approach metres either side. The bypass is priced at that run's own corridor speed, so a bus slowed by traffic everywhere is not charged for it on the loop alone. Added time = loop time - bypass time, reported per period as p50 and p85.",
			"",
			"The bypass is the shortest drivable path from entry stop to exit stop with the loop's own streets removed: how the bus would get there if it skipped the loop. Give lon/lat \"bypass\" waypoints in the config to force a particular path. One-way streets and turn restrictions are not modelled, so a bypass can come out a little short where the corridor is a one-way pair. If no path is shorter than the loop, the straight line is used and the report says so.",
			"",
			"Benefit. Residents, jobs and students within -walk metres, along the street network, of a stop only the loop serves. With -people layer (the default once loopy layer has run) they come from the corrected layer, and its large blocks count building by building; with -people raw, from the 2020 Census and LODES as downloaded, each block at its internal point:",
			"- served: within reach of a loop stop;",
			"- only by the loop: and not within -walk of an alternative stop (-compare route: the rest of this route; system: any bus stop);",
			"- stranded: and not within twice -walk either; these lose service outright if the loop goes.",
			"",
			"Metrorail. A station with an entrance within 250 m of a loop stop is reported when the route's other stops are all further than 250 m (the loop is its only access) or at least 100 m further (the loop shortens the transfer walk, typically by entering the bus bays). Such a loop exists for the transfer, which residents and jobs do not measure, and its observed time can include a scheduled hold at the station.",
			"",
			"The summary divides people + jobs served only by the loop by the daily bus-hours the loop costs. -riders converts bus-minutes to rider-minutes when you know roughly how many people ride through.",
			"",
			"Riders. With a ridership file (loopy ridership), the report adds the average weekday's boardings and alightings on this route at the loop's stops, their share of the route's total, and how many there are per daily bus-hour the loop costs. Stops the file has no figure for are named, not counted as empty. Boardings do not say how many people ride through, so -riders stays a separate assumption.",
			"",
			"Caveats it cannot see: the value of the loop's stops as destinations, and whether cutting the loop would let the schedule run more trips.",
		},
		flags: []string{"out", "riders", "ridership", "period", "days", "bin", "walk", "width", "pad", "bbox", "title", "compare", "approach", "people", "layer-config"},
		see:   []string{"routes", "map", "periods", "ridership"},
	},
	{
		key:     "ridership",
		aliases: []string{"oracle", "tns", "tnsnames", "boardings", "apc"},
		title:   "boardings and alightings by stop, from Oracle",
		cmd:     "ridership",
		usage:   []string{"loopy ridership init", "loopy ridership [-tns-admin DIR] aliases|check", "loopy ridership describe [SCHEMA.]TABLE", "loopy ridership -from 2026-09-01 -to 2026-11-30 pull", "loopy ridership demo"},
		body: []string{
			"Reads average-weekday ridership from an Oracle table into data/ridership/<today>.csv, which loopy loop and loopy map then use. Only the machine that pulls needs to reach the database, and it needs no Oracle client; copy the CSV into data/ridership anywhere else. Flags go before the action.",
			"",
			"- init: write a starter ridership.json with the alias, the query and a source line for credits. It names your tables, so git ignores it.",
			"- aliases: list the names in tnsnames.ora. Does not connect.",
			"- check: log in and print the server version.",
			"- describe: a table's columns and types, for writing the query.",
			"- pull: run the query and write the CSV.",
			"- demo: write data/ridership/demo.csv, invented numbers for every stop, to try the reports. It is used only when named with -ridership, and everything made from it says DEMO DATA.",
			"",
			"The login comes from the environment, never from flags or files in the repo:",
			"",
			"    export LOOPY_ORACLE_USER=... LOOPY_ORACLE_PASSWORD=...",
			"",
			"The query is one SELECT returning these columns, one row per stop and route:",
			"",
			"    STOP    GTFS stop_id or the 7-digit stop_code",
			"    ROUTE   GTFS route_id, such as A40",
			"    ONS     boardings on an average weekday",
			"    OFFS    alightings on an average weekday",
			"",
			"Averaging and picking weekdays happen in the query, so any table layout works; the starter file has one for daily totals, for ready-made averages and for one row per bus trip. Mind days with no riders: dividing by COUNT(DISTINCT service_date) overstates a stop whose empty days have no row. Divide by the number of weekdays instead if the table leaves them out. :from_date and :to_date in the query are filled in from -from and -to.",
			"",
			"tnsnames.ora is looked for in -tns-admin, then $TNS_ADMIN, then $ORACLE_HOME/network/admin. IFILE includes and sqlnet.ora's default domain are followed; LDAP naming and wallets are not supported.",
		},
		flags: []string{"tns-admin", "ridership-config", "from", "to"},
		see:   []string{"loop", "map"},
	},
	{
		key:     "access",
		aliases: []string{"destinations", "jane"},
		title:   "Access to Destinations with and without a loop",
		cmd:     "access",
		usage:   []string{"loopy access [flags] NAME[=LABEL]...", `loopy access -csv access.csv -tex access.tex "F20-d0-1=F20 West Falls Church" P60-d0-1`},
		body: []string{
			"Counts the jobs, schools, hospitals, grocery stores and universities the average resident can reach within 60 minutes, by transit and on foot, the way Remix's Network Jane does: from every populated place in the region, at departure times spread over the day, averaged over residents. Then it counts again with each loop cut, and place by place the difference is what the loop does for access.",
			"",
			"It also counts the other way round: for the average job, school, hospital, grocery store or university near the loop, how many of the region's residents can get there within 60 minutes of leaving home. That shows a loop that serves a workplace with few homes around it. The two are separate measures; do not add them, since a trip from a home near the loop to a job near it is in both.",
			"",
			"- today: every operator's timetable (WMATA bus and rail, and the feeds in rail.json) on -dates. Two-hour windows of departures, one every 7 minutes: 7am, 11am, 4pm and 8pm on weekdays, noon on weekends. Travel time starts at the departure, so waiting counts.",
			"- cut: trips in both directions skip the loop's stops and run everything after it earlier, by the median time `loopy loop` observes the loop to add in that period (all-day median where fewer than 20 runs were seen). The bypass is never timetabled faster than 40 km/h, so a loop the timetable gives less time than buses really take saves less here than in `loopy loop`.",
			"- cut + reinvested: the bus hours that saves run more trips on the same route, every headway shorter by the same share.",
			"",
			"Cutting a loop also moves the moments its buses meet other routes, which helps some people and hurts others by chance. -check measures that chance alone; read a cut's changes against it.",
			"",
			"Residents are those of the corrected layer's jurisdictions. Results are given for the region, each jurisdiction, people near the route, and people near only the loop's stops; for places, near the route and near only the loop's stops. Walking is at 400 m in 5 minutes over the OSM network. Schools and universities are NCES's, hospitals and grocery stores OpenStreetMap's.",
			"",
			"Not modelled: crowding, fares, late buses (the timetable is taken at its word, apart from the loop's time), MARC and VRE.",
		},
		flags: []string{"dates", "days", "max-walk", "walk", "approach", "people", "layer-config", "rail-config", "csv", "tex", "total", "check", "near", "sample"},
		see:   []string{"loop", "layer", "rail"},
	},
	{
		key:     "divert",
		aliases: []string{"diversions", "diversion"},
		title:   "score other routes sent through a cut loop's streets",
		cmd:     "divert",
		usage:   []string{"loopy divert -loop NAME [flags] [DIVERSION...]", "loopy divert -loop P40-d0-1 -csv p40.csv"},
		body: []string{
			"Cuts a loop, sends another route through its streets and back to its own path, and compares the diversions in loopy.json (all of them unless named) by what is in reach within 60 minutes, as loopy access counts it.",
			"",
			"Every option runs today's bus hours. The hours the cut saves pay for the diversion first; what is left runs more trips, on the loop's own route in one row and on the diverted route in the other.",
			"",
			"A diversion has a path for each direction: the stops where the route leaves and rejoins its own way, and in between what it passes, in order:",
			"",
			`  {"name": "P42-58", "route": "P42", "paths": [{"direction": 0,`,
			`   "leave": "8016", "rejoin": "18797", "via": ["8022", "-76.92,38.94"]}]}`,
			"",
			"A stop_id in via is called at; LON,LAT is only driven through. The streets between them are the shortest legal drive (one-way streets, turn restrictions, no highways). It can still turn round through a gap in a median, so look at the insets of loopy shed. A stop may be used in either direction, on the understanding that a pole goes up across the street.",
			"",
			"- time: the diversion is driven at the speed buses are seen to run the loop, stops included, by time of day. Stops the route no longer passes are dropped; trips keep their times up to where they leave and shift after they rejoin.",
			"- loop homes, schools and jobs: those within -walk of the loop's stops and of no other stop of its route.",
			"- left stops: homes within -walk of the stops the diverted route no longer calls at.",
			"- all routes: homes and schools within -walk of any stop of the loop's route or a diverted one.",
			"- (±): the changed route also runs 4 minutes earlier and later, since where its buses happen to meet others is luck. The figure is the mean of the three; do not read differences smaller than the range.",
			"",
			"Not modelled: whether a bus can make each turn, layovers, and whether the longer trips need another bus.",
		},
		flags: []string{"loop", "date", "days", "max-walk", "walk", "approach", "people", "layer-config", "rail-config", "region", "csv"},
		see:   []string{"shed", "access", "loop"},
	},
	{
		key:     "shed",
		aliases: []string{"pin", "isochrone", "transitshed"},
		title:   "figure: everywhere within 60 minutes of a pin",
		cmd:     "shed",
		usage: []string{"loopy shed [flags] PIN...", `loopy shed "Port Towns Elementary"`,
			`loopy shed -loop P40-d0-1 -divert P14-58 -window 14:30-16:30 "Port Towns Elementary"`},
		body: []string{
			"Drops a pin and shades where transit and walking lead from it in 15, 30, 45 and 60 minutes. PIN is LON,LAT, or the name of a school, university, hospital or grocery store, or enough of the name to match only one. Several pins make a figure each.",
			"",
			"- alone: one panel, today.",
			"- -loop: two panels, today and with the loop cut and its bus hours run as more trips on its route.",
			"- -loop and -divert: a third, where the saved hours pay for a diversion (loopy -h divert) first and the rest run more trips on the route -spare names.",
			"",
			"Orange is in reach today and not in that panel; the dashed line is the edge of today's reach. The insets show the routes by the loop.",
			"",
			"A place is shaded by the time that at least half the departures in -window meet, waiting included, so the shed is a typical trip and not the luckiest one. The residents and jobs over each panel are those at the shaded places. loopy access and loopy divert average over departures instead, so their percentages differ. Trips follow the same rules and timetables as loopy access; see its page for what is left out.",
		},
		flags: []string{"loop", "divert", "spare", "window", "date", "days", "max-walk", "approach", "people", "layer-config", "rail-config", "width", "title", "out"},
		see:   []string{"divert", "access", "map"},
	},
	{
		key:     "circuity",
		aliases: []string{"directness"},
		title:   "how far out of its way a route goes",
		cmd:     "circuity",
		usage:   []string{"loopy circuity [flags] ROUTE|GROUP...", "loopy circuity all"},
		body: []string{
			"Circuity is a route's length from its first stop to its last over that of the most direct path between them: 1.00 is as direct as the streets allow, 1.50 is half as long again. Only the ends count; the direct path need not pass the stops between.",
			"",
			"The direct path is the shortest drive over the OSM roads that obeys one-way streets, turn restrictions (bus exemptions included) and barriers, and makes no U-turns. These are closed to it, except the stretches the route itself drives:",
			"",
			"- highways: motorways, their ramps, and the parkways closed to commercial vehicles (George Washington, Rock Creek, Clara Barton, Suitland, Baltimore-Washington)",
			"- restricted roads: private, permit or no access for buses, and service roads (car parks, driveways, alleys) not signed for buses",
			"",
			"Trunk roads such as US-50 and US-29 are open: buses use them as ordinary arterials. Shortest is not fastest, and low bridges, weight limits, streets too tight for a bus, turns banned only at some hours and U-turn bans across a median are not checked, so look at the path with -geojson before quoting a high figure.",
			"",
			"A variant whose ends are closer than a tenth of its length is a circuit and gets no figure. Where no legal path on the map is shorter than the route, circuity is 1. The whole-route figure weighs each variant by its weekday trips. The first run reads the road rules from the OSM extracts and keeps them in data/osm/drive.gob.",
		},
		flags: []string{"variants", "csv", "tex", "geojson"},
		see:   []string{"routes", "loop"},
	},
	{
		key:     "rail",
		aliases: []string{"metrorail", "expansion", "pairs", "plan", "deinterline"},
		title:   "judge a Metrorail expansion by the station pairs it connects",
		cmd:     "rail",
		usage: []string{
			"loopy rail import                  convert the plan's layers from the ArcGIS geodatabase (needs ogr2ogr)",
			"loopy rail fetch [-rate 300]       download the feeder operators' bus GTFS listed in rail.json",
			"loopy rail stations                every station name a service can use, and how plan stations merged",
			"loopy rail [-csv stations.csv]     the report",
			"loopy rail pair \"Columbia Heights\" Rosslyn   one pair, every scenario",
			"loopy rail [-svg plans.svg] stage  the construction schedules that serve the most pairs over the years",
			"loopy rail table                   score every buildable set of projects once (about an hour; resumable)",
			"loopy rail [-out site] web         write the planning page: the schedules for assumptions a visitor sets",
		},
		body: []string{
			"A rail line's value is in the trips it makes possible, so this counts station pairs, not only people near stations. rail.json holds the plan: where its geometry comes from, the parameters, and the scenarios. The first scenario must be today's network (\"gtfs\": true), built from WMATA's rail GTFS (loopy fetch rail): each route's longest pattern, its scheduled running times and each station's AM-peak headway. Every other scenario lists its services: a name, a class (heavy or light), the stations in order (\"ring\": true closes a circle line, \"express\": true marks a service that runs on other services' track past their stations) and a headway_min, unless params.capacity sets the frequencies. Names must match a GTFS station, a plan station or a row of the loop-station CSV; loopy rail stations lists them.",
			"",
			"Stations. A plan or circle-line station within merge_m of another station, or within 1 km of one with the same name, is that station (a transfer); the report lists every such merge. Each line still boards at its own platform point, so a transfer costs the walk between them.",
			"",
			"Running times. A leg today's timetable covers takes its median scheduled time. Any other leg is measured along the plan's drawn lines (or today's GTFS shapes) when both stations lie within on_line_m of one, else as the straight line times detour, and timed by its class: accelerate, cruise at max_kmh, brake, dwell. The report gives the heavy class's ratio to today's timetable on the pairs both cover (tune the class until it is near 1) and lists every straight-line leg.",
			"",
			"Travel time. Station to station: half the headway to board, the ride, and for each transfer the walk between platforms, the next half headway and transfer_min. Where several services share consecutive stations (Orange, Silver and Blue through downtown today; a line's trunk before it branches) a rider within that stretch takes whichever comes first, so the stretch also gets a service at the combined frequency. Stations within transfer_walk_m link by walking.",
			"Frequencies. With params.capacity set, every planned service runs as often as its track allows: trunk_tph trains an hour each way on any stretch of track (an express shares the locals' track), terminal_tph at a terminus, pocket_tph where a line turns on a stretch another line runs on through (a pocket track, as Yellow at Mt Vernon Sq), and turns sets a station's rate by name. A service with \"tph_with\" runs as many trains as the one it names: the halves of a line whose trains alternate between two ends (until White Oak, Yellow turns half at Mt Vernon Sq and runs half on to Greenbelt). Every service's rate rises together until a limit fills; the services through it stay there and the rest keep rising, so lines meeting at a limit share it evenly. Each staged network is balanced afresh, so a project that takes a line off a shared trunk (the Georgetown tunnel) is worth the trains it frees as well as its new stations. The report lists each service's trains an hour and what limits it, and what each variant changes.",
			"",
			"Catchments. Residents and jobs reach stations on foot within walk_m along the street network or, with \"feeder\" set, by one bus ride (Metrobus from the newest bus GTFS, loopy fetch gtfs, plus each operator in feeder.feeds, loopy rail fetch): walk to a stop, half the stop's combined peak headway for the buses that get there within common_slack_min of the fastest, the scheduled ride to a stop within stop_reach_m of an entrance, the walk in and penalty_min for the bus-to-rail transfer, all within max_access_min. Pairs let every trip choose: from home, any station in reach; to work, any station in reach, so bus-rail-bus trips take whichever combination is quickest. People are grouped into 400 m cells split by their quickest station, and a trip that never rides the train is not counted. Station tables (residents and jobs per station, new stations) give each person to the station they reach soonest, so each counts once.",
			"",
			"The report:",
			"- per scenario: stations, residents and jobs served (and the share by bus), resident×job pairs within each of thresholds_min (in billions), jobs a served resident reaches within headline_min, and the share of those pairs that need no rail transfer;",
			"- variants (scenarios with services or stations taken out) and the share of their parent's gain the missing part carried: what each segment adds;",
			"- today's station pairs the plan speeds up most, and those it slows (a deinterlined line can break one-seat rides);",
			"- for each variant, the trips possible either way that its missing part speeds up most;",
			"- each new station by the pairs within the headline it is part of.",
			"",
			"Variants take services (drop_services) or stations (drop_stations) out of a scenario, or reroute services (replace_services), e.g. Blue back on today's trunk to measure a new tunnel. A variant's \"build\" lists what its missing part would take (construction type, km, stations); with params.costs (millions per km and per station by type) the report ranks the parts by pairs gained per $1 bn at every threshold.",
			"",
			"Staging (loopy rail stage, rail.json \"staging\"): the plan split into projects, each with the km it takes, the projects it needs first, and what the plan's services lose while it is unbuilt (replaced routings, dropped services, stations dropped from named services); a circle line's arcs run as open lines until all are built. Teams (teams) take projects in the order: a team designs its project for design_years (a project's own design_years overrides it), paying design_share of the cost when design starts, then builds it when the track crew is free. One crew lays km_per_year for all teams, so with two teams one designs while the other builds. A project with no track (an infill station) takes its build_years beside the crew. With staging.budget each project also needs its cost (its \"build\" list priced by params.costs) in hand: per_cycle_musd arrives at the start of every cycle_years from start_year, unspent money carries over, and construction stands still until the next cycle when it runs out. Residents grow on each growth.cell_m cell's 2010-2020 census trend, extended linearly (2010 PL 94-171 files, fetched by loopy rail fetch), jobs with the study area. The objective is headline pairs summed over the years (discount optional). The search starts from a greedy order (pairs added per year of schedule), the listed order and random ones, then swaps and moves projects while the total improves; the second and third plans are the best that open with a different sequence of three projects. -svg draws the plans as timelines: a row per team, a box per project in its colour (hatched while designed, solid while built, striped while paused for money), bands for the capital cycles.",
			"",
			"Scoring a set of projects takes the network model a fraction of a second; loopy rail table does it once for every set the prerequisites allow (15,360 for rail.json) and stores each set's pairs every five years to 2100 in data/rail/staging_table.json (staging.table), keyed to the inputs that decide pairs: change the plan, a project's effect, the params or growth and it starts again. Without a complete table, stage scores networks as it goes and finds one plan. With one, it finds three.",
			"",
			"loopy rail web writes a static page (index.html, data.js, plan.js) into -out: a form for the schedule, money, unit costs and growth, and the three best plans drawn for whatever a visitor enters, computed in the browser by the same search compiled to WebAssembly (cmd/loopyweb; needs Go, run from the repository). Network assumptions (frequencies, walking, feeders, the headline) are those of the table; the page lists them under Assumptions. The files are only .html and .js, so any static host serves them; README.md has the GitHub Pages steps. Flags go before the subcommand (loopy rail -rail-config other.json stage).",
			"",
			"-csv writes one row per station: residents, jobs and jobs reached within the headline in every scenario.",
			"",
			"Limits: feeders are the operators listed (no bus-to-bus transfers) and today's bus network in every scenario; no crowding or fleet limits; frequencies are the configured headways or the most the track allows, and waits are half the headway whatever the timetable.",
		},
		flags: []string{"rail-config", "csv", "people", "layer-config", "rate", "force", "svg", "out"},
		see:   []string{"layer", "fetch", "loop"},
	},
}

// printHelp writes the overview (empty topic), one topic page, or the unabridged flag
// dump. It reports whether the topic was known; an unknown one lists the index.
func printHelp(w io.Writer, topic string) bool {
	switch normalizeTopic(topic) {
	case "":
		printOverview(w)
		return true
	case "topics", "index", "list":
		printTopicIndex(w)
		return true
	case "all", "flags", "everything", "full":
		fmt.Fprintf(w, "loopy — every flag, unabridged. `loopy -h` is the grouped overview.\n")
		for _, c := range commands() {
			fmt.Fprintf(w, "\nloopy %s\n", c.name)
			c.fs.SetOutput(w)
			c.fs.PrintDefaults()
		}
		return true
	}
	if t := lookupTopic(normalizeTopic(topic)); t != nil {
		printTopic(w, t)
		return true
	}
	fmt.Fprintf(os.Stderr, "loopy: no help topic %q\n\n", topic)
	printTopicIndex(w)
	return false
}

// normalizeTopic lowercases and drops everything but letters and digits, so
// "-h walk shed", "-h walkshed" and "-h -walkshed" land on the same page.
func normalizeTopic(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			b.WriteRune(r)
		}
	}
	return b.String()
}

func lookupTopic(key string) *helpTopic {
	for i := range helpTopics {
		t := &helpTopics[i]
		if normalizeTopic(t.key) == key {
			return t
		}
		for _, a := range t.aliases {
			if normalizeTopic(a) == key {
				return t
			}
		}
	}
	return nil
}

func printOverview(w io.Writer) {
	fmt.Fprint(w, `loopy — WMATA bus speed and loop-deviation maps from GTFS + GTFS-RT

USAGE
  loopy COMMAND [flags]
  loopy -h TOPIC                    detail on one command or concept
  loopy -h all                      every flag, unabridged
  loopy -h topics                   list every help topic

COLLECT                                                        detail: loopy -h ...
  poll                    record GTFS-RT vehicle positions every 5 s       poll
  archive                 what has been recorded, and its sampling rate    archive
  fetch gtfs|osm|census|rail  static inputs (resumable, rate-capped)     fetch
  layer [-phase N]        corrected residents/jobs/students by block       layer
  ridership pull          boardings by stop from an Oracle table           ridership

FIND
  routes                  frequent routes and the loops in their shapes    routes
  init                    write a starter loopy.json (groups, loops)       init

ANALYSE
  speed -group G          observed speed along routes, vs schedule         speed
  loop NAME               loop time cost vs residents/jobs it alone serves loop
  access NAME...          destinations in reach with and without a loop    access
  divert -loop NAME       other routes sent through a cut loop's streets   divert
  shed PIN...             figure: all within 60 minutes of a pin           shed
  circuity ROUTE...       route length over the most direct legal drive     circuity
  map -group G | -loop N  figure: speeds, streets, walksheds, density      map
  rail                    rail plan: station pairs before and after        rail
  -period P               am | midday | pm | evening | weekend | all       periods

COMMON
  -data DIR               where everything is stored          (default data)
  -config FILE            route groups, loops, periods  (default loopy.json)
  WMATA_API_KEY           environment variable, needed by poll and fetch
`)
}

func printTopicIndex(w io.Writer) {
	fmt.Fprintln(w, "Help topics:")
	keys := make([]string, 0, len(helpTopics))
	for _, t := range helpTopics {
		keys = append(keys, t.key)
	}
	sort.Strings(keys)
	for i := 0; i < len(keys); i += 4 {
		end := min(i+4, len(keys))
		var line strings.Builder
		for _, k := range keys[i:end] {
			fmt.Fprintf(&line, "  %-18s", k)
		}
		fmt.Fprintln(w, strings.TrimRight(line.String(), " "))
	}
	fmt.Fprintln(w, "\n  all                 every flag, unabridged")
}

func printTopic(w io.Writer, t *helpTopic) {
	if t.cmd != "" {
		fmt.Fprintf(w, "loopy %s — %s\n", t.cmd, t.title)
	} else {
		fmt.Fprintf(w, "loopy — %s\n", t.title)
	}
	if len(t.usage) > 0 {
		fmt.Fprintln(w)
		for _, u := range t.usage {
			fmt.Fprintf(w, "  %s\n", u)
		}
	}
	if len(t.body) > 0 {
		fmt.Fprintln(w)
		writeBody(w, t.body)
	}
	if len(t.flags) > 0 {
		fmt.Fprintf(w, "\nFLAGS\n")
		for _, name := range t.flags {
			writeFlag(w, lookupFlag(t.cmd, name))
		}
	}
	if len(t.see) > 0 {
		refs := make([]string, len(t.see))
		for i, s := range t.see {
			refs[i] = "loopy -h " + s
		}
		fmt.Fprintf(w, "\nSEE ALSO\n  %s\n", strings.Join(refs, "    "))
	}
}

// lookupFlag finds name in cmd's FlagSet, or for a common topic (cmd ""), in any.
func lookupFlag(cmd, name string) *flag.Flag {
	for _, c := range commands() {
		if cmd != "" && c.name != cmd {
			continue
		}
		if f := c.fs.Lookup(name); f != nil {
			return f
		}
	}
	return &flag.Flag{Name: name, Usage: "(undefined)"} // guarded by TestHelpTopicsCoverEveryFlag
}

func writeBody(w io.Writer, lines []string) {
	for _, ln := range lines {
		switch {
		case strings.TrimSpace(ln) == "":
			fmt.Fprintln(w)
		case strings.HasPrefix(ln, "  "):
			fmt.Fprintln(w, ln)
		case strings.HasPrefix(ln, "- "):
			writeWrapped(w, ln, "  ", "    ")
		default:
			writeWrapped(w, ln, "  ", "  ")
		}
	}
}

// writeFlag renders one flag: name, value type, a meaningful default, and its own usage
// string wrapped underneath. The text comes from the flag itself.
func writeFlag(w io.Writer, f *flag.Flag) {
	kind, usage := flag.UnquoteUsage(f)
	head := "  -" + f.Name
	if kind != "" {
		head += " " + kind
	}
	if def := f.DefValue; def != "" && def != "false" && def != "0" && def != "0s" {
		head += fmt.Sprintf("  (default %s)", def)
	}
	fmt.Fprintln(w, head)
	writeWrapped(w, usage, "      ", "      ")
}

func writeWrapped(w io.Writer, text, first, cont string) {
	words := strings.Fields(text)
	if len(words) == 0 {
		fmt.Fprintln(w)
		return
	}
	line := first + words[0]
	for _, word := range words[1:] {
		if len([]rune(line))+1+len([]rune(word)) > helpWidth {
			fmt.Fprintln(w, line)
			line = cont + word
			continue
		}
		line += " " + word
	}
	fmt.Fprintln(w, line)
}
