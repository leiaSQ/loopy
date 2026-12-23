package osm

import (
	"context"
	"encoding/gob"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/paulmach/osm"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Road is a stretch of road as a bus driver sees it. Network's ways are for drawing and
// walking and carry none of this.
type Road struct {
	ID      int64
	Class   string
	Name    string
	Nodes   []int64
	Pts     []geo.XY
	Dir     int8 // 0 both ways, 1 only along Nodes, -1 only against them
	Highway bool // a motorway, its ramps, or a parkway closed to commercial vehicles
	Barred  bool // not a public street for a bus: private, no access, or a service road
}

// Turn is a turn restriction at a node: no turning From -> To there, or with Only
// nothing but To.
type Turn struct {
	From, Via, To int64
	Only          bool
}

type DriveNet struct {
	Roads   []Road
	Turns   []Turn
	Blocked []int64 // nodes no bus passes: bollards, closed gates
}

// parkways are the National Park Service's: commercial vehicles are banned, though OSM
// tags stretches of them as ordinary primary roads.
var parkways = regexp.MustCompile(`^(George Washington Memorial|Rock Creek and Potomac|Clara Barton|Suitland|Baltimore-Washington) Parkway`)

// busAccess is what the tags say about buses: the most specific access tag present.
func busAccess(t osm.Tags) string {
	for _, k := range []string{"bus", "psv", "motor_vehicle", "vehicle", "access"} {
		if v := t.Find(k); v != "" {
			return v
		}
	}
	return ""
}

func closed(v string) bool {
	switch v {
	case "", "yes", "designated", "permissive", "public", "hov", "bus", "discouraged", "unknown":
		return false
	}
	return true // no, private, permit, customers, destination, military, ...
}

// classifyRoad gives a road's rules, ok=false if it is not a road.
func classifyRoad(t osm.Tags) (r Road, ok bool) {
	r.Class, r.Name = t.Find("highway"), t.Find("name")
	busway := r.Class == "busway" || r.Class == "bus_guideway"
	if !busway && !slices.Contains(RoadClasses, r.Class) {
		return r, false
	}
	r.Highway = r.Class == "motorway" || r.Class == "motorway_link" || t.Find("motorroad") == "yes" || parkways.MatchString(r.Name)
	v := busAccess(t)
	forBuses := !closed(t.Find("bus")) && t.Find("bus") != "" || !closed(t.Find("psv")) && t.Find("psv") != ""
	r.Barred = closed(v) || (r.Class == "service" && !forBuses)

	switch t.Find("oneway") {
	case "yes", "true", "1":
		r.Dir = 1
	case "-1", "reverse":
		r.Dir = -1
	case "no":
	default:
		if j := t.Find("junction"); j == "roundabout" || j == "circular" || r.Class == "motorway" {
			r.Dir = 1
		}
	}
	if t.Find("oneway:bus") == "no" || t.Find("oneway:psv") == "no" {
		r.Dir = 0
	}
	return r, true
}

// blocksBus says whether a barrier on a road stops a bus. A gate counts only when it is
// tagged as closed to the public; most mapped gates stand open.
func blocksBus(t osm.Tags) bool {
	v := busAccess(t)
	switch t.Find("barrier") {
	case "bollard", "block", "jersey_barrier", "log", "debris", "planter", "chain":
		return v == "" || closed(v)
	case "gate", "lift_gate", "swing_gate", "sliding_gate":
		return closed(v)
	}
	return false
}

// turnOf reads a turn restriction a bus must obey all day. Ones that need more than a
// node in between (mostly U-turns across a median), or hold only at some hours, are
// left out.
func turnOf(r *osm.Relation) (Turn, bool) {
	kind := r.Tags.Find("restriction")
	if v := r.Tags.Find("restriction:bus"); v != "" {
		kind = v
	}
	except := r.Tags.Find("except")
	if r.Tags.Find("type") != "restriction" || strings.Contains(except, "psv") || slices.Contains(strings.Split(except, ";"), "bus") ||
		strings.Contains(kind, "@") || strings.HasSuffix(kind, "_on_red") {
		return Turn{}, false
	}
	t := Turn{Only: strings.HasPrefix(kind, "only_")}
	if !t.Only && !strings.HasPrefix(kind, "no_") {
		return Turn{}, false
	}
	for _, m := range r.Members {
		switch {
		case m.Role == "from" && m.Type == osm.TypeWay:
			t.From = m.Ref
		case m.Role == "to" && m.Type == osm.TypeWay:
			t.To = m.Ref
		case m.Role == "via" && m.Type == osm.TypeNode:
			t.Via = m.Ref
		}
	}
	return t, t.From != 0 && t.Via != 0 && t.To != 0
}

// cacheFresh says whether a cache file is newer than every extract.
func cacheFresh(cache, dir string) bool {
	st, err := os.Stat(cache)
	if err != nil {
		return false
	}
	for _, s := range States {
		if p, err := os.Stat(pbfPath(dir, s)); err == nil && p.ModTime().After(st.ModTime()) {
			return false
		}
	}
	return true
}

// Drive reads the area's roads with the rules a bus follows, cached beside the extracts.
func Drive(ctx context.Context, dir string, logf func(string, ...any)) (*DriveNet, error) {
	cache := filepath.Join(dir, "osm", "drive.gob")
	if cacheFresh(cache, dir) {
		if f, err := os.Open(cache); err == nil {
			defer f.Close()
			var n DriveNet
			if err := gob.NewDecoder(f).Decode(&n); err == nil {
				return &n, nil
			}
		}
	}
	t0 := time.Now()
	n := &DriveNet{}
	seen, seenTurn := map[int64]bool{}, map[int64]bool{}
	for _, s := range States {
		if err := n.read(ctx, pbfPath(dir, s), seen, seenTurn); err != nil {
			return nil, fmt.Errorf("%w (run: loopy fetch osm)", err)
		}
	}
	slices.Sort(n.Blocked)
	n.Blocked = slices.Compact(n.Blocked)
	logf("osm: %d roads, %d turn restrictions, %d barriers (%s)", len(n.Roads), len(n.Turns), len(n.Blocked), time.Since(t0).Round(time.Second))
	tmp := cache + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return nil, err
	}
	if err := gob.NewEncoder(f).Encode(n); err != nil {
		f.Close()
		return nil, err
	}
	if err := f.Close(); err != nil {
		return nil, err
	}
	return n, os.Rename(tmp, cache)
}

// read adds one extract, in readExtract's two passes. seen are the ways and turns
// already read from a neighbouring state's file, which repeats those on the border.
func (n *DriveNet) read(ctx context.Context, path string, seen, seenTurn map[int64]bool) error {
	var roads []Road
	var need []int64
	err := scanKinds(ctx, path, false, true, true, func(o osm.Object) {
		switch o := o.(type) {
		case *osm.Way:
			r, ok := classifyRoad(o.Tags)
			if !ok || seen[int64(o.ID)] {
				return
			}
			r.ID = int64(o.ID)
			for _, w := range o.Nodes {
				r.Nodes = append(r.Nodes, int64(w.ID))
			}
			need = append(need, r.Nodes...)
			roads = append(roads, r)
		case *osm.Relation:
			if t, ok := turnOf(o); ok && !seenTurn[int64(o.ID)] {
				seenTurn[int64(o.ID)] = true
				n.Turns = append(n.Turns, t)
			}
		}
	})
	if err != nil {
		return err
	}
	slices.Sort(need)
	need = slices.Compact(need)
	pts := make([]geo.XY, len(need))
	in := make([]bool, len(need))
	err = scanKinds(ctx, path, true, false, false, func(o osm.Object) {
		nd := o.(*osm.Node)
		i, ok := slices.BinarySearch(need, int64(nd.ID))
		if !ok || nd.Lon < Area[0] || nd.Lon > Area[2] || nd.Lat < Area[1] || nd.Lat > Area[3] {
			return
		}
		pts[i], in[i] = geo.ToUTM(nd.Lon, nd.Lat), true
		if blocksBus(nd.Tags) {
			n.Blocked = append(n.Blocked, need[i])
		}
	})
	if err != nil {
		return err
	}
	for _, r := range roads {
		seen[r.ID] = true
		ids := r.Nodes
		r.Nodes = nil
		flush := func() {
			if len(r.Pts) >= 2 {
				n.Roads = append(n.Roads, r)
			}
			r.Nodes, r.Pts = nil, nil
		}
		for _, id := range ids {
			i, _ := slices.BinarySearch(need, id)
			if !in[i] {
				flush() // the road leaves the area
				continue
			}
			r.Nodes, r.Pts = append(r.Nodes, id), append(r.Pts, pts[i])
		}
		flush()
	}
	return nil
}
