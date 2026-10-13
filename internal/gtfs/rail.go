package gtfs

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/leiaSQ/loopy/internal/geo"
)

const RailStaticURL = "https://api.wmata.com/gtfs/rail-gtfs-static.zip"

func RailPath(dir string) string { return filepath.Join(dir, "gtfs", "rail.zip") }

// FetchRail downloads WMATA's rail GTFS, which loopy reads only for station locations.
// Stations rarely move, so the newest copy simply replaces the last.
func FetchRail(ctx context.Context, dir, url, apiKey string) (string, error) {
	tmp := filepath.Join(dir, "gtfs", "rail-dl")
	if err := os.MkdirAll(filepath.Join(dir, "gtfs"), 0o755); err != nil {
		return "", err
	}
	defer os.RemoveAll(tmp)
	p, _, err := Fetch(ctx, tmp, url, apiKey, time.Now())
	if err != nil {
		return "", err
	}
	return RailPath(dir), os.Rename(p, RailPath(dir))
}

// Station is a Metrorail station: its name and every point a bus rider walks to,
// the station itself and each of its entrances. A station's own point can sit a few
// hundred metres from the entrance by its bus bays, so distances use the nearest.
type Station struct {
	ID, Name string
	Pts      []geo.XY
}

// LoadStations reads stations (location_type 1) and their entrances (2).
func LoadStations(path string) ([]Station, error) {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return nil, fmt.Errorf("%w (run: loopy fetch rail)", err)
	}
	defer zr.Close()
	byID := map[string]*Station{}
	var order []string
	type ent struct {
		parent string
		p      geo.XY
	}
	var ents []ent
	err = eachRow(&zr.Reader, "stops.txt", true, func(r row) error {
		lat, err1 := strconv.ParseFloat(r.get("stop_lat"), 64)
		lon, err2 := strconv.ParseFloat(r.get("stop_lon"), 64)
		if err1 != nil || err2 != nil {
			return nil
		}
		p := geo.ToUTM(lon, lat)
		switch r.get("location_type") {
		case "1":
			id := r.get("stop_id")
			byID[id] = &Station{ID: id, Name: r.get("stop_name"), Pts: []geo.XY{p}}
			order = append(order, id)
		case "2":
			ents = append(ents, ent{r.get("parent_station"), p})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	for _, e := range ents {
		if s := byID[e.parent]; s != nil {
			s.Pts = append(s.Pts, e.p)
		}
	}
	out := make([]Station, 0, len(order))
	for _, id := range order {
		out = append(out, *byID[id])
	}
	return out, nil
}

// Dist is the distance from p to the station's nearest point.
func (s *Station) Dist(p geo.XY) float64 {
	d := -1.0
	for _, q := range s.Pts {
		if x := geo.Dist(p, q); d < 0 || x < d {
			d = x
		}
	}
	return d
}
