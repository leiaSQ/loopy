package osm

import (
	"context"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/paulmach/osm"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Place is a mapped destination: a hospital or a grocery store.
type Place struct {
	ID, Name, Kind string
	Lon, Lat       float64
}

const (
	Hospital = "hospital"
	Grocery  = "grocery"
)

func placeKind(t osm.Tags) string {
	switch {
	case t.Find("amenity") == "hospital" || t.Find("healthcare") == "hospital":
		return Hospital
	case t.Find("shop") == "supermarket" || t.Find("shop") == "grocery":
		return Grocery
	}
	return ""
}

// samePlace says whether two mapped things of a kind are one place: a hospital is often
// mapped as a campus outline, buildings and a node; a shop as a node in its building.
// Neighbouring hospitals with names of their own (MedStar Washington and Children's
// National) stay apart.
func samePlace(a, b Place) bool {
	if a.Kind != b.Kind {
		return false
	}
	d := geo.Dist(geo.ToUTM(a.Lon, a.Lat), geo.ToUTM(b.Lon, b.Lat))
	if a.Kind == Grocery {
		return d < 60
	}
	x, y := strings.ToLower(a.Name), strings.ToLower(b.Name)
	return d < 400 && (strings.Contains(x, y) || strings.Contains(y, x)) // "" is in every name
}

// Places reads the area's hospitals and full-size grocery stores, mapped as nodes or
// outlines, each once. The result is cached beside the extracts.
func Places(ctx context.Context, dir string, logf func(string, ...any)) ([]Place, error) {
	cache := filepath.Join(dir, "osm", "places.gob")
	if cacheFresh(cache, dir) {
		if f, err := os.Open(cache); err == nil {
			defer f.Close()
			var ps []Place
			if err := gob.NewDecoder(f).Decode(&ps); err == nil {
				return ps, nil
			}
		}
	}
	in := func(lon, lat float64) bool {
		return lon >= Area[0] && lon <= Area[2] && lat >= Area[1] && lat <= Area[3]
	}
	var all []Place
	for _, s := range States {
		path := pbfPath(dir, s)
		// Outlines first, so a merged place keeps its outline's centroid.
		err := polygons(ctx, path, func(t osm.Tags) bool { return placeKind(t) != "" }, in,
			func(id string, t osm.Tags, lon, lat, _ float64, _ [][][2]float64) {
				all = append(all, Place{id, t.Find("name"), placeKind(t), lon, lat})
			})
		if err != nil {
			return nil, fmt.Errorf("%w (run: loopy fetch osm)", err)
		}
		err = scanKinds(ctx, path, true, false, false, func(o osm.Object) {
			n := o.(*osm.Node)
			if k := placeKind(n.Tags); k != "" && in(n.Lon, n.Lat) {
				all = append(all, Place{"n" + strconv.FormatInt(int64(n.ID), 10), n.Tags.Find("name"), k, n.Lon, n.Lat})
			}
		})
		if err != nil {
			return nil, err
		}
	}
	out := mergePlaces(all)
	logf("osm: %d hospitals and grocery stores (%d before merging)", len(out), len(all))
	f, err := os.Create(cache)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return out, gob.NewEncoder(f).Encode(out)
}

func mergePlaces(all []Place) []Place {
	var out []Place
next:
	for _, p := range all {
		for i := range out {
			if q := &out[i]; samePlace(*q, p) {
				if q.Name == "" {
					q.Name = p.Name
				}
				continue next
			}
		}
		out = append(out, p)
	}
	return out
}
