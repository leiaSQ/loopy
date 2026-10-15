# Metrorail expansion: what each extension adds

The Full Deinterline plan (`plana.png`, `plan_a`) plus the Inner Loop as its own light-metro line, judged by
the trips it makes possible and what each part costs. Generated with `loopy rail` on 2026-10-14;
`rail.json` holds the plan, the unit costs and the build assumptions, and `loopy -h rail` the method.

**Measure.** Residents × jobs counted when a door-to-door trip by rail fits in 30, 45 or 60 minutes. A trip
starts on foot (up to 800 m) or with one bus ride to any station in reach, rides Metro (half the headway to
board, 5 min per transfer), and ends on foot or with one bus ride from any station in reach. Every trip takes
its quickest combination, so bus–rail–bus trips count. Buses: Metrobus, Ride On, TheBus, Fairfax Connector,
ART, DASH, CUE and Loudoun; up to 30 min door to station.

**Each extension is measured by taking it out of the full plan** and seeing what the plan loses.
Extensions overlap (they share stations, catchments and transfers), so the shares do not add up to 100%.

## The plan as a whole

| | stations | residents in reach | jobs in reach | pairs ≤ 30 min | pairs ≤ 45 min | pairs ≤ 60 min |
|---|---:|---:|---:|---:|---:|---:|
| today | 98 | 1,893,000 | 1,713,000 | 147 bn | 557 bn | 1,248 bn |
| plan | 173 | 2,231,000 | 1,831,000 | 215 bn | 762 bn | 1,647 bn |
| change | +75 | +338,000 | +118,000 | +46% | **+37%** | +32% |

Service: Red and the Inner Loop every 4 min, every other line every 6. Franconia gets shuttles from
Landmark (2) and from King St instead of mainline trains. Silver splits in two: a **Silver local** stopping
everywhere from Ashburn to Tysons and turning down the King Line at West Falls Church to Potomac Yard, and a
**Silver Express** that stops only at Ashburn, Dulles Airport, Reston Town Center, Wiehle-Reston East,
Tysons, East Falls Church and Ballston, then every station from Rosslyn to River Terrace: a double-gap
express using the slots the locals free on both the Silver and the Orange sections. Trips between today's
stations get 1.8 min faster on average.

## By extension

Ranked by the share of the plan's gain within 45 minutes. Cost is construction only, from the unit costs
below; "per $bn" is pairs gained per billion dollars.

| extension | build | est. cost | share ≤ 45 | share ≤ 60 | per $bn ≤ 45 | per $bn ≤ 60 |
|---|---|---:|---:|---:|---:|---:|
| Inner Loop | 16 km tunnel + 22 km aerial, light metro | $15.7 bn | **32.9%** | 23.3% | 4.3 bn | 5.9 bn |
| Pike lines (Blue) | 7 km tunnel + 32 km aerial | $15.4 bn | **17.0%** | 22.5% | 2.3 bn | 5.8 bn |
| Silver Express | operations only | — | **10.7%** | 11.3% | — | — |
| White Oak line (Yellow) | 14 km tunnel + 7 km aerial | $20.1 bn | 9.4% | 9.6% | 1.0 bn | 1.9 bn |
| … north of Georgia Av | 6 km tunnel + 7 km aerial | $9.0 bn | 5.6% | 6.7% | 1.3 bn | 3.0 bn |
| Georgetown tunnel (Blue) | 12 km tunnel | $16.9 bn | 8.1% | 5.4% | 1.0 bn | 1.3 bn |
| King Line (Silver local) | 16 km aerial | $3.1 bn | 7.0% | 5.5% | **4.6 bn** | **7.0 bn** |
| Fort Belvoir (Yellow) | 12 km aerial | $2.1 bn | 1.4% | 3.8% | 1.4 bn | **7.1 bn** |
| … Pike Line 2 only | 13 km aerial | $2.3 bn | 1.1% | 2.6% | 1.0 bn | 4.4 bn |
| Franconia shuttles | 7 km aerial (Pike 1b) | $1.1 bn | 0.6% | 1.7% | 1.1 bn | 6.2 bn |
| Aspen Hill (Red) | 3 km aerial | $0.6 bn | 0.3% | 0.8% | 0.9 bn | 5.6 bn |
| Centreville (Orange) | 14 km aerial | $2.4 bn | 0.3% | 0.8% | 0.3 bn | 1.3 bn |
| Green A (Clinton) | 9 km aerial | $1.6 bn | 0.2% | 0.7% | 0.2 bn | 1.7 bn |
| Green B (Marlboro) | 15 km aerial | $2.5 bn | 0.2% | 0.6% | 0.1 bn | 0.9 bn |
| River Terrace infill | 1 infill station | $0.3 bn | 0.1% | 0.0% | 1.0 bn | — |

Unit costs (2025 $, rough US benchmarks): heavy rail $1.0 bn/km tunnel + $450 M per station, $150 M/km
aerial + $75 M per station; light metro $550 M/km tunnel + $200 M per station, $100 M/km aerial + $50 M per
station; infill $300 M. Platforms added at existing stations count as stations. Which stretches are tunnel and
which aerial is an assumption (tunnel through dense DC and Arlington, aerial elsewhere); each is listed in
`rail.json` under the variant's `build`.

## Highlights

**Inner Loop** — the biggest gain and, at ≤ 45 min, near the top per dollar. It links the crosstown arc that
radial lines serve only through downtown: Ballston – Columbia Heights 37 → 25 min, Tysons – Columbia
Heights 48 → 36, Bethesda – Fairlington 61 → 44. Best stations: Columbia Rd NW, Georgia Ave NW, Wisconsin
Ave at Observatory Circle.

**Pike lines** — the largest population the plan newly reaches (170,000 residents + jobs). Landmark,
Columbia Forest and Douglas Park lead; they also give Franconia, Tysons and Reston new cross-county trips
(Tysons – Franconia 60 → 47 min). Most of the cost is the Columbia Pike tunnel; the aerial Annandale and
Pike Line 2 sections are cheap and pay off at 60 min.

**Silver Express** — the best value in the plan: 10.7% of the gain for no new track. Dulles corridor riders
get a faster run into the core and across town (Tysons – Silver Spring 66 → 53 min, Rockville – Reston Town
Center 86 → 72); stations it skips lose their one-seat ride downtown (McLean – Metro Center 30 → 36 min).

**King Line (Silver local)** — the best value of any new track: 7% of the gain for $3.1 bn, aerial through
Falls Church, Seven Corners, Bailey's Crossroads, Alexandria West and Fairlington. With the express, the
local-plus-express pair beats today's Silver route (+8.6 bn pairs ≤ 45, +42.8 bn ≤ 60).

**White Oak line and Georgetown tunnel** — large gains (9.4% and 8.1%) at the plan's highest costs. The
tunnel's stations are among the plan's best (Thomas Circle 31 bn pairs, Georgetown 19 bn, West End 15 bn),
and its main purpose, capacity through downtown, is not priced here: without it, Orange, Blue and the Silver
Express would share today's trunk at 30 trains an hour, more than it can carry. North of Georgia Av the White
Oak line costs less and serves 66,000 more people (Fort Stevens, Gallatin, Walter Reed).

**Suburban tails** — small shares of the gain within 45 min, but cheap aerial track, and longer trips are
what they make possible: within 60 min Fort Belvoir (7.1 bn per $bn), the Franconia shuttles (6.2), Aspen
Hill (5.6) and Pike Line 2 (4.4) are as good value as the Inner Loop (5.9) and far better than the downtown
tunnels (1.3–1.9). Centreville and the Green branches stay weak on both measures (0.9–1.7 bn per $bn at 60
min): they bring few people into reach (6,000 for Centreville, 11,000–17,000 for each Green branch, with
buses counted).

**River Terrace** — cheap and positive within 30 min (Benning Rd – New Carrollton 44 → 25 min, Downtown
Largo – New Carrollton 53 → 35), but with buses able to reach other stations its effect on the totals is
small.

## Limits

- No crowding or capacity: relief of the shared downtown trunk (the main argument for deinterlining and the
  Georgetown tunnel) is not credited, and nothing checks that the express and locals fit the track.
- Construction costs are unit-cost estimates on assumed tunnel/aerial splits; no operating costs, fleet,
  yards or land.
- Today's bus network feeds every scenario (no redesign around new stations), one bus at each end.
- New track and express runs are timed with a run-time model that matches today's timetable (1.00×).
- Service patterns are read from `plana.png` and the ArcGIS symbology; the Inner Loop's stations were placed
  by hand (`rail/inner_loop_stations.csv`).

Regenerate: `loopy rail fetch && loopy rail import && loopy rail -csv stations.csv`.
