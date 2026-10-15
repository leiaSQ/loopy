# Metrorail expansion: what each extension adds

The Full Deinterline plan (`plana.png`, `plan_a`) plus the Inner Loop as its own light-metro line, judged by
the trips it makes possible and what each part costs. Generated with `loopy rail` on 2026-10-15;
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
| plan | 173 | 2,231,000 | 1,831,000 | 230 bn | 792 bn | 1,696 bn |
| change | +75 | +338,000 | +118,000 | +56% | **+42%** | +36% |

Service: every line runs as often as its track allows (`params.capacity`): a stretch of track carries
24 trains an hour each way, a terminus turns 15 and a pocket track (a turn on a line other trains run on
through) 7.5, and lines meeting at a limit share it evenly. Each network is balanced afresh, so a project that
takes a line off a shared trunk is worth the trains it frees as well as its stations. With every project open,
Red, Orange, Blue, Yellow and the Silver local run 15 trains an hour; the Green branches 7.5 each (they share
Greenbelt); the Franconia shuttles 7.5 each; the Inner Loop 24. Today's network runs as timetabled, so part of
the gain over today is these extra trains.

Franconia gets shuttles from Landmark (2) and from King St instead of mainline trains. Silver splits in two: a
**Silver local** stopping everywhere from Ashburn to Tysons and turning down the King Line at West Falls Church
to Potomac Yard, and a **Silver Express** that starts at Dulles Airport (turning on a pocket track there, 7.5
trains an hour) and stops only at Reston Town Center, Wiehle-Reston East, Tysons, East Falls Church and
Ballston, then every station from Rosslyn to River Terrace: a double-gap express using the slots the locals
free on both the Silver and the Orange sections. Until the White Oak tunnel opens, Yellow keeps today's
pattern: half its trains turn at Mt Vernon Sq and half run on with Green to Greenbelt (5 + 5 trains an hour,
with Green at 5 a branch, filling Greenbelt's 15 turns).

## By extension

Ranked by the share of the plan's gain within 45 minutes. Cost is construction only, from the unit costs
below; "per $bn" is pairs gained per billion dollars.

| extension | build | est. cost | share ≤ 45 | share ≤ 60 | per $bn ≤ 45 | per $bn ≤ 60 |
|---|---|---:|---:|---:|---:|---:|
| Inner Loop | 16 km tunnel + 22 km aerial, light metro | $15.7 bn | **30.6%** | 21.7% | 4.6 bn | 6.2 bn |
| Georgetown tunnel (Blue) | 12 km tunnel | $16.9 bn | **17.9%** | 15.0% | 2.5 bn | 4.0 bn |
| Pike lines (Blue) | 7 km tunnel + 32 km aerial | $15.4 bn | **16.9%** | 21.7% | 2.6 bn | 6.3 bn |
| White Oak line (Yellow) | 14 km tunnel + 7 km aerial | $20.1 bn | 13.5% | 13.0% | 1.6 bn | 2.9 bn |
| King Line (Silver local) | 16 km aerial | $3.1 bn | 7.0% | 5.0% | **5.3 bn** | 7.2 bn |
| … north of Georgia Av | 6 km tunnel + 7 km aerial | $9.0 bn | 5.6% | 6.8% | 1.5 bn | 3.4 bn |
| Silver Express | operations only | — | 4.2% | 6.2% | — | — |
| Fort Belvoir (Yellow) | 12 km aerial | $2.1 bn | 1.4% | 3.8% | 1.6 bn | **8.0 bn** |
| … Pike Line 2 only | 13 km aerial | $2.3 bn | 1.1% | 2.6% | 1.1 bn | 5.0 bn |
| Centreville (Orange) | 14 km aerial | $2.4 bn | 0.6% | 1.4% | 0.6 bn | 2.7 bn |
| Franconia shuttles | 7 km aerial (Pike 1b) | $1.1 bn | 0.5% | 1.4% | 1.0 bn | 5.7 bn |
| Aspen Hill (Red) | 3 km aerial | $0.6 bn | 0.2% | 0.7% | 0.9 bn | 5.7 bn |
| Green A (Clinton) | 9 km aerial | $1.6 bn | 0.1% | 0.6% | 0.2 bn | 1.6 bn |
| Green B (Marlboro) | 15 km aerial | $2.5 bn | 0.1% | 0.5% | 0.1 bn | 0.8 bn |
| River Terrace infill | 1 infill station | $0.3 bn | 0.1% | 0.1% | 0.6 bn | 1.5 bn |

Unit costs (2025 $, rough US benchmarks): heavy rail $1.0 bn/km tunnel + $450 M per station, $150 M/km
aerial + $75 M per station; light metro $550 M/km tunnel + $200 M per station, $100 M/km aerial + $50 M per
station; infill $300 M. Platforms added at existing stations count as stations. Which stretches are tunnel and
which aerial is an assumption (tunnel through dense DC and Arlington, aerial elsewhere); each is listed in
`rail.json` under the variant's `build`.

## Highlights

**Inner Loop** — the biggest gain and, at ≤ 45 min, near the top per dollar. It links the crosstown arc that
radial lines serve only through downtown: Ballston – Columbia Heights 37 → 25 min, Tysons – Columbia
Heights 48 → 36, Bethesda – Fairlington 59 → 43. Best stations: Columbia Rd NW, Georgia Ave NW, Wisconsin
Ave at Observatory Circle.

**Pike lines** — the largest population the plan newly reaches (170,000 residents + jobs). Landmark,
Columbia Forest and Douglas Park lead; they also give Franconia, Tysons and Reston new cross-county trips
(Tysons – Franconia 57 → 46 min). Most of the cost is the Columbia Pike tunnel; the aerial Annandale and
Pike Line 2 sections are cheap and pay off at 60 min.

**Georgetown tunnel** — now the plan's second-largest gain (17.9%), because it takes Blue off the shared
Orange trunk: without it, Orange, Blue and the Silver Express share Rosslyn – Stadium-Armory's 24 trains an
hour, and Orange and Blue drop from 15 to 8.25 each. Its stations are among the plan's best too (Thomas Circle
32 bn pairs, Georgetown 20 bn, West End 16 bn), and East-of-the-river trips gain most (Benning Rd – Farragut
North 27 → 18 min).

**Silver split** — the King Line is the best value of any new track: 7% of the gain for $3.1 bn, aerial
through Falls Church, Seven Corners, Bailey's Crossroads, Alexandria West and Fairlington. The express adds
4.2% for no new track (Tysons – Silver Spring 64 → 54 min, Rockville – Reston Town Center 84 → 73); it is held
to 7.5 trains an hour by its turns at Dulles and River Terrace, while the local, with Ashburn to itself, runs
15. Together they beat today's Silver route by 14.7% of the gain: today's route would share Largo with Blue
and hold both to 7.5 trains an hour.

**White Oak line** — 13.5% of the gain at the plan's highest cost. Until it opens Yellow shares Green's
trunk and Greenbelt, so Yellow runs 5 + 5 and Green 5 a branch; with it, Yellow runs 15 on its own track and
each Green branch 7.5. North of Georgia Av it costs less and serves 66,000 more people (Fort Stevens, Gallatin,
Walter Reed).

**Suburban tails** — small shares of the gain within 45 min, but cheap aerial track, and longer trips are
what they make possible: within 60 min Fort Belvoir (7.1 bn per $bn), the Franconia shuttles (6.2), Aspen
Hill (5.7) and Pike Line 2 (5.0) are as good value as the Inner Loop (6.2) and better than the downtown
tunnels (2.9–4.0). Centreville and the Green branches stay weak on both measures (0.8–2.7 bn per $bn at 60
min): they bring few people into reach (6,000 for Centreville, 11,000–17,000 for each Green branch, with
buses counted).

**River Terrace** — cheap and positive within 30 min (Benning Rd – New Carrollton 44 → 25 min, Downtown
Largo – New Carrollton 51 → 33), but with buses able to reach other stations its effect on the totals is
small.

## Staging: two teams, 3 miles a year, funded in six-year cycles

`loopy rail stage` orders construction to serve the most resident-job pairs within 45 min, summed over 50
years from FY2032, the first year after WMATA's current FY26–31 capital program. The rules:

- **Teams:** two teams take projects in turn. Each designs its project for 3 years, paying 10% of the cost
  when design starts, then builds it.
- **Track:** one track crew lays 3 miles (4.8 km) a year for both teams, so one team designs while the
  other builds.
- **Money:** expansion capital of $10 bn arrives at the start of each six-year cycle, and unspent money
  carries over. When it runs out, construction stops until the next cycle. WMATA's own six-year programs
  are $11–13.5 bn and go almost entirely to keeping the existing system running, so this is new money.
- **Projects:** 14 in all, $80.4 bn. Infill stations on existing lines (River Terrace) are left out of
  the exercise and count as open throughout.
- **Growth:** residents grow on each 2 km cell's 2010–2020 census trend, extended linearly, and jobs grow
  with the region.
- **Service:** each set of open projects runs at the frequencies its track allows (above).

`loopy rail table` scores every buildable set of projects once: 7,680 networks, 30 minutes. After that,
any schedule scores in microseconds, so the search returns three plans. The second and third are the best
that open with a different sequence of three projects. `loopy rail -svg plans.svg stage` draws them as
team timelines, and `loopy rail web` builds the same search into the planning page at
https://metro.wertebach.us.

Plan 1, the best schedule (+27.7% pair-years over today's network kept as is):

| # | team | project | cost | design | built | opens | paused for money |
|---:|:-:|---|---:|---|---|---:|---:|
| 1 | A | **Inner Loop north arc** (tunnel) | $12.6 bn | 2032–34 | 2035–38 | 2039 | 0.5 yr |
| 2 | B | **Inner Loop south arc** (aerial; closes the ring) | $3.2 bn | 2032–34 | 2038–43 | 2044 | |
| 3 | A | **Pike Line 1** | $11.9 bn | 2038–41 | 2043–47 | 2048 | |
| 4 | B | Silver split (King Line + express) | $3.1 bn | 2043–46 | 2047–52 | 2053 | 2.2 yr |
| 5 | A | Georgetown tunnel | $16.9 bn | 2047–50 | 2052–57 | 2058 | 2.0 yr |
| 6 | B | White Oak south | $11.2 bn | 2052–55 | 2057–63 | 2064 | 4.3 yr |
| 7 | A | Aspen Hill | $0.6 bn | 2057–60 | 2063–68 | 2069 | 4.2 yr |
| 8 | B | White Oak north | $9.0 bn | 2063–66 | 2068–71 | 2072 | |
| 9 | A | Fort Belvoir | $2.1 bn | 2068–71 | 2071–74 | 2075 | 1.0 yr |
| 10 | B | Pike Line 2 | $2.3 bn | 2071–74 | 2074–77 | 2078 | |
| 11 | A | Centreville | $2.4 bn | 2074–77 | 2077–80 | 2081 | |
| — | | Green A, Franconia link, Green B | $5.2 bn | | after 2082 | | |

The Georgetown tunnel's opening year adds the most pairs of any project (+83 bn), most of it the trains it
frees on the Orange trunk. The other two plans are close behind:

- **Plan 2 (+27.6%):** the Silver split and the Georgetown tunnel go before Pike Line 1.
- **Plan 3 (+27.3%):** opens with Aspen Hill (cheap and short) while the north arc is in design, then
  much as Plan 2.

**The Inner Loop goes first.** With both teams designing from 2032, the north-arc tunnel opens in 2039 and
the south arc in 2044. With one team and no design phase, the $3.2 bn aerial south arc leads, because it
fits the first cycle's money. The 3-year design phase gives the second cycle's money time to arrive, so
the north arc, worth more on its own, can go first.

| assumption | first three projects | projects open by 2082 | pair-years vs today kept as is |
|---|---|---:|---:|
| one team, no design phase | south arc, north arc, Silver split | 11 of 14 | +28.3% |
| one team, 3-year design | north arc, south arc, Georgetown tunnel | 8 of 14 | +25.0% |
| **two teams, 3-year design** | north arc, south arc, Pike Line 1 | 11 of 14 | **+27.7%** |
| two teams, $15 bn a cycle | north arc, south arc, Georgetown tunnel | 14 of 14 | +30.2% |
| two teams, no money limit | north arc, south arc, Georgetown tunnel | 14 of 14 | +30.2% |
| two teams, $6 bn a cycle | south arc, north arc, Silver split | 6 of 14 | +20.9% |

- **Second team:** a 3-year design phase with one team costs 3.3 points. The second team wins back 2.7 of
  them and opens three more projects by 2082, because designing during the other team's construction keeps
  the track crew busy.
- **Money:** at $10 bn a cycle, money still binds; most projects after the Silver split pause for it. At
  $15 bn the whole plan opens within the horizon, and the Georgetown tunnel moves up to third.
- **What holds:** under every assumption the plan opens with the Inner Loop, then Pike Line 1, the Silver
  split or the Georgetown tunnel. The suburban tails come last.

## Limits

- Track capacity sets frequencies, but there is no crowding, fleet or yard limit: every line runs as often as
  its track allows. Which turns are pocket tracks follows a rule (a line ending where another runs on through
  on the same track) plus `params.capacity.turns`.
- Construction costs are unit-cost estimates on assumed tunnel/aerial splits; no operating costs, fleet,
  yards or land.
- Population growth is a linear extension of one decade (2010–2020) by 2 km cell, capped at ×4; it does
  not know about zoning, planned development or the new stations themselves (no induced growth).
- Today's bus network feeds every scenario (no redesign around new stations), one bus at each end.
- New track and express runs are timed with a run-time model that matches today's timetable (1.00×).
- Service patterns are read from `plana.png` and the ArcGIS symbology; the Inner Loop's stations were placed
  by hand (`rail/inner_loop_stations.csv`).

Regenerate: `loopy rail fetch && loopy rail import && loopy rail -csv stations.csv`.
