// Package osm turns Geofabrik OpenStreetMap extracts into the street layers loopy draws
// and the pedestrian network walksheds are computed on.
package osm

import (
	"context"
	"encoding/gob"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"time"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"

	"github.com/leiaSQ/loopy/internal/download"
	"github.com/leiaSQ/loopy/internal/geo"
)

// States are the Geofabrik extracts covering WMATA's service area.
var States = []string{"district-of-columbia", "maryland", "virginia"}

// Area is the WMATA service area in lon/lat, from Dulles to Bowie and Laurel to Fort
// Washington with margin. Everything outside it is dropped while reading, which is what
// keeps two state-wide extracts down to a metro-sized network.
var Area = [4]float64{-77.60, 38.65, -76.65, 39.20} // minLon, minLat, maxLon, maxLat

func pbfPath(dir, state string) string { return filepath.Join(dir, "osm", state+"-latest.osm.pbf") }

// Fetch downloads any extract not already present (or all of them with force).
func Fetch(ctx context.Context, dir string, force bool, rate int, logf func(string, ...any)) error {
	if err := os.MkdirAll(filepath.Join(dir, "osm"), 0o755); err != nil {
		return err
	}
	for _, s := range States {
		dst := pbfPath(dir, s)
		if _, err := os.Stat(dst); err == nil && !force {
			logf("have %s", dst)
			continue
		}
		url := "https://download.geofabrik.de/north-america/us/" + s + "-latest.osm.pbf"
		logf("downloading %s", url)
		if err := download.Get(ctx, url, dst, rate, logf); err != nil {
			return err
		}
	}
	return nil
}

// Way is one OSM highway, clipped to the area and projected.
type Way struct {
	ID    int64
	Class string // the highway=* value
	Name  string
	Nodes []int64
	Pts   []geo.XY
	Walk  bool // usable by a pedestrian
	Drive bool // a road for the road layer (as opposed to a footway/path)
}

type Network struct {
	Ways  []Way
	Built time.Time
}

// Road classes, most to least important; the road layer is drawn in reverse.
var RoadClasses = []string{
	"motorway", "trunk", "primary", "secondary", "tertiary",
	"motorway_link", "trunk_link", "primary_link", "secondary_link", "tertiary_link",
	"unclassified", "residential", "living_street", "service",
}

// PathClasses are ways for people, not cars.
var PathClasses = []string{"footway", "path", "pedestrian", "steps", "cycleway", "track"}

// classify decides what a way is for. The walk rule is deliberately permissive about
// big roads: most of the region's arterials, including trunk roads like US-50 inside the
// Beltway, have sidewalks that OSM does not map separately, so excluding them would cut
// whole neighbourhoods off their bus stops. Motorways and explicit foot=no are out.
func classify(t osm.Tags) (class string, walk, drive bool, ok bool) {
	class = t.Find("highway")
	switch {
	case class == "":
		return "", false, false, false
	case slices.Contains(RoadClasses, class):
		drive = true
	case slices.Contains(PathClasses, class):
	default:
		return "", false, false, false // proposed, construction, raceway, bus_guideway, ...
	}
	foot, access := t.Find("foot"), t.Find("access")
	walk = class != "motorway" && class != "motorway_link"
	if foot == "no" || ((access == "no" || access == "private") && foot != "yes" && foot != "designated") {
		walk = false
	}
	if foot == "yes" || foot == "designated" {
		walk = true
	}
	return class, walk, drive, true
}

// Load returns the area's network, from the gob cache next to the extracts when it is
// newer than all of them, otherwise by reading the extracts and refreshing the cache.
func Load(ctx context.Context, dir string, logf func(string, ...any)) (*Network, error) {
	cache := filepath.Join(dir, "osm", "network.gob")
	if n, err := readCache(cache, dir); err == nil {
		return n, nil
	}
	n := &Network{Built: time.Now()}
	seen := map[int64]bool{}
	var missing []string
	for _, s := range States {
		p := pbfPath(dir, s)
		if _, err := os.Stat(p); err != nil {
			missing = append(missing, s)
			continue
		}
		t0 := time.Now()
		ways, err := readExtract(ctx, p)
		if err != nil {
			return nil, err
		}
		kept := 0
		for _, w := range ways {
			// Geofabrik extracts include whole ways across state lines, so border
			// streets appear in two files.
			if !seen[w.ID] {
				seen[w.ID] = true
				n.Ways = append(n.Ways, w)
				kept++
			}
		}
		logf("%s: %d ways in area (%s)", filepath.Base(p), kept, time.Since(t0).Round(time.Second))
	}
	switch {
	case len(missing) == len(States):
		return nil, fmt.Errorf("no OSM extracts in %s; run: loopy fetch osm", filepath.Join(dir, "osm"))
	case len(missing) > 0:
		// Use what is there, but do not cache a partial network as if it were whole.
		logf("warning: OSM extracts missing for %v; streets there are not drawn (loopy fetch osm)", missing)
	default:
		if err := writeCache(cache, n); err != nil {
			logf("warning: could not write %s: %v", cache, err)
		}
	}
	return n, nil
}

func readCache(cache, dir string) (*Network, error) {
	st, err := os.Stat(cache)
	if err != nil {
		return nil, err
	}
	for _, s := range States {
		if pst, err := os.Stat(pbfPath(dir, s)); err == nil && pst.ModTime().After(st.ModTime()) {
			return nil, errors.New("stale")
		}
	}
	f, err := os.Open(cache)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	var n Network
	return &n, gob.NewDecoder(f).Decode(&n)
}

func writeCache(path string, n *Network) error {
	tmp := path + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if err := gob.NewEncoder(f).Encode(n); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

// readExtract reads one .osm.pbf in two passes: ways first, to learn which nodes any
// highway uses, then only those nodes' coordinates. A single pass would have to hold
// every node of a state (building outlines are most of them) before knowing which ways
// need it.
func readExtract(ctx context.Context, path string) ([]Way, error) {
	type rawWay struct {
		id          int64
		class, name string
		walk, drive bool
		nodes       []int64
	}
	var raws []rawWay
	var need []int64
	err := scan(ctx, path, true, func(o osm.Object) {
		w, ok := o.(*osm.Way)
		if !ok {
			return
		}
		class, walk, drive, ok := classify(w.Tags)
		if !ok {
			return
		}
		ids := make([]int64, len(w.Nodes))
		for i, n := range w.Nodes {
			ids[i] = int64(n.ID)
		}
		need = append(need, ids...)
		raws = append(raws, rawWay{int64(w.ID), class, w.Tags.Find("name"), walk, drive, ids})
	})
	if err != nil {
		return nil, err
	}
	slices.Sort(need)
	need = slices.Compact(need)

	// Coordinates as OSM's own 1e-7 degree fixed point, parallel to need: 8 bytes a node.
	lonlat := make([][2]int32, len(need))
	found := make([]bool, len(need))
	err = scan(ctx, path, false, func(o osm.Object) {
		n, ok := o.(*osm.Node)
		if !ok {
			return
		}
		if i, ok := slices.BinarySearch(need, int64(n.ID)); ok {
			lonlat[i] = [2]int32{int32(n.Lon * 1e7), int32(n.Lat * 1e7)}
			found[i] = true
		}
	})
	if err != nil {
		return nil, err
	}

	in := func(lon, lat float64) bool {
		return lon >= Area[0] && lon <= Area[2] && lat >= Area[1] && lat <= Area[3]
	}
	var out []Way
	for _, r := range raws {
		// Split the way wherever it leaves the area or loses a node, keeping each
		// in-area run of at least two points as its own piece.
		var cur Way
		flush := func() {
			if len(cur.Pts) >= 2 {
				out = append(out, cur)
			}
			cur = Way{ID: r.id, Class: r.class, Name: r.name, Walk: r.walk, Drive: r.drive}
		}
		flush()
		for _, id := range r.nodes {
			i, _ := slices.BinarySearch(need, id)
			if !found[i] {
				flush()
				continue
			}
			lon, lat := float64(lonlat[i][0])/1e7, float64(lonlat[i][1])/1e7
			if !in(lon, lat) {
				flush()
				continue
			}
			cur.Nodes = append(cur.Nodes, id)
			cur.Pts = append(cur.Pts, geo.ToUTM(lon, lat))
		}
		flush()
	}
	return out, nil
}

func scan(ctx context.Context, path string, ways bool, fn func(osm.Object)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := osmpbf.New(ctx, f, runtime.GOMAXPROCS(0))
	defer s.Close()
	s.SkipRelations = true
	if ways {
		s.SkipNodes = true
	} else {
		s.SkipWays = true
	}
	for s.Scan() {
		fn(s.Object())
	}
	return s.Err()
}
