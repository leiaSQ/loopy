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

./loopy routes -write               # find frequent routes with loops -> loopy.json
./loopy speed -group frequent-loops # observed vs scheduled speed, per pattern
./loopy map -group A40 -period pm -out a40-pm.pdf
./loopy loop -out loop.pdf C13-d0-1 # the report and its figure
./loopy loop -out loops.pdf all     # every configured loop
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
| cost/benefit | `internal/loop/analyze.go` | loop time vs bypass at each run's own corridor speed; residents/jobs only the loop serves; Metro stations only the loop reaches |
| figures | `internal/render` | tdewolff/canvas to PDF/SVG/PNG; every layer optional |

Everything is projected to UTM 18N (metres) on input; there is no cgo dependency besides
an optional zlib speedup in the OSM reader (`CGO_ENABLED=0` works).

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

- One-way streets and turn restrictions are not modelled in the bypass route.
- Block coverage uses each block's internal point; large suburban blocks are all-or-nothing.
- Transfer value is flagged (Metrorail within 250 m) but not quantified; loop time at a
  station can include a scheduled hold.
- No stop-level ridership: riders boarding inside the loop are not weighed (`-riders`
  gives a rough through-rider multiplier).
- Loop detection is geometric; check each hit on its figure before drawing conclusions.
