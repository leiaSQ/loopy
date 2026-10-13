package osm

import (
	"context"
	"math"
	"os"
	"runtime"
	"slices"
	"strconv"
	"strings"

	"github.com/paulmach/osm"
	"github.com/paulmach/osm/osmpbf"

	"github.com/leiaSQ/loopy/internal/geo"
)

// Building is one OSM building outline, reduced to what the people layer uses: where
// it is, how much floor it has, and what kind of building the mapper said it is.
type Building struct {
	ID     string  // "w123" or "r456"
	Lon    float64 // area-weighted centroid
	Lat    float64
	Area   float64 // footprint, m² (holes removed)
	Levels float64 // building:levels; 0 when not mapped
	Kind   string  // the building=* value ("yes" when unspecified)
	Name   string
}

// Buildings reads every building way and building multipolygon from an extract whose
// centroid keep accepts. Three passes, so no pass holds more than it needs: relations
// (to learn which untagged ways are parts of building multipolygons), ways (node lists
// of buildings and those parts), then the coordinates of just those nodes.
func Buildings(ctx context.Context, path string, keep func(lon, lat float64) bool) ([]Building, error) {
	type rel struct {
		id           int64
		tags         osm.Tags
		outer, inner []int64
	}
	var rels []rel
	part := map[int64]bool{}
	err := scanKinds(ctx, path, false, false, true, func(o osm.Object) {
		r := o.(*osm.Relation)
		if r.Tags.Find("type") != "multipolygon" || r.Tags.Find("building") == "" {
			return
		}
		x := rel{id: int64(r.ID), tags: r.Tags}
		for _, m := range r.Members {
			if m.Type != osm.TypeWay {
				continue
			}
			if m.Role == "inner" {
				x.inner = append(x.inner, m.Ref)
			} else {
				x.outer = append(x.outer, m.Ref)
			}
			part[m.Ref] = true
		}
		rels = append(rels, x)
	})
	if err != nil {
		return nil, err
	}

	// Ways: flattened node lists, indexed by way.
	type way struct {
		id       int64
		tags     osm.Tags // nil for untagged multipolygon parts
		lo, hi   int      // span in nodes
		building bool
	}
	var ways []way
	var nodes []int64
	err = scanKinds(ctx, path, false, true, false, func(o osm.Object) {
		w := o.(*osm.Way)
		b := w.Tags.Find("building") != ""
		if !b && !part[int64(w.ID)] {
			return
		}
		x := way{id: int64(w.ID), lo: len(nodes), building: b}
		if b {
			x.tags = w.Tags
		}
		for _, n := range w.Nodes {
			nodes = append(nodes, int64(n.ID))
		}
		x.hi = len(nodes)
		ways = append(ways, x)
	})
	if err != nil {
		return nil, err
	}
	need := slices.Clone(nodes)
	slices.Sort(need)
	need = slices.Compact(need)
	lonlat := make([][2]int32, len(need))
	found := make([]bool, len(need))
	err = scanKinds(ctx, path, true, false, false, func(o osm.Object) {
		n := o.(*osm.Node)
		if i, ok := slices.BinarySearch(need, int64(n.ID)); ok {
			lonlat[i] = [2]int32{int32(math.Round(n.Lon * 1e7)), int32(math.Round(n.Lat * 1e7))}
			found[i] = true
		}
	})
	if err != nil {
		return nil, err
	}
	coords := func(ids []int64) ([][2]float64, bool) {
		out := make([][2]float64, len(ids))
		for k, id := range ids {
			i, ok := slices.BinarySearch(need, id)
			if !ok || !found[i] {
				return nil, false // a node outside the extract: an incomplete outline
			}
			out[k] = [2]float64{float64(lonlat[i][0]) / 1e7, float64(lonlat[i][1]) / 1e7}
		}
		return out, true
	}
	wayIdx := make(map[int64]int, len(ways))
	for i, w := range ways {
		wayIdx[w.id] = i
	}

	var out []Building
	add := func(id string, tags osm.Tags, outers, inners [][][2]float64) {
		var area, cx, cy float64
		for _, r := range outers {
			a, x, y := ringAreaCentroid(r)
			area += a
			cx += a * x
			cy += a * y
		}
		if area <= 0 {
			return
		}
		lon, lat := geo.FromUTM(geo.XY{X: cx / area, Y: cy / area})
		for _, r := range inners {
			a, _, _ := ringAreaCentroid(r)
			area -= a
		}
		if area <= 0 || !keep(lon, lat) {
			return
		}
		out = append(out, Building{ID: id, Lon: lon, Lat: lat, Area: area, Levels: levels(tags),
			Kind: tags.Find("building"), Name: tags.Find("name")})
	}
	for _, w := range ways {
		if !w.building {
			continue
		}
		ids := nodes[w.lo:w.hi]
		if len(ids) < 4 || ids[0] != ids[len(ids)-1] {
			continue // not a closed outline
		}
		pts, ok := coords(ids)
		if !ok {
			continue
		}
		add("w"+strconv.FormatInt(w.id, 10), w.tags, [][][2]float64{pts}, nil)
	}
	for _, r := range rels {
		ring := func(members []int64) [][][2]float64 {
			var segs [][][2]float64
			for _, id := range members {
				i, ok := wayIdx[id]
				if !ok {
					return nil
				}
				pts, ok := coords(nodes[ways[i].lo:ways[i].hi])
				if !ok {
					return nil
				}
				segs = append(segs, pts)
			}
			return assemble(segs)
		}
		outers := ring(r.outer)
		if outers == nil {
			continue
		}
		add("r"+strconv.FormatInt(r.id, 10), r.tags, outers, ring(r.inner))
	}
	return out, nil
}

// ringAreaCentroid is a ring's area (m², unsigned) and centroid in UTM metres.
func ringAreaCentroid(r [][2]float64) (a, cx, cy float64) {
	p := make([]geo.XY, len(r))
	for i, q := range r {
		p[i] = geo.ToUTM(q[0], q[1])
	}
	for i := 0; i+1 < len(p); i++ {
		c := p[i].X*p[i+1].Y - p[i+1].X*p[i].Y
		a += c
		cx += (p[i].X + p[i+1].X) * c
		cy += (p[i].Y + p[i+1].Y) * c
	}
	if a == 0 {
		return 0, 0, 0
	}
	cx /= 3 * a
	cy /= 3 * a
	return math.Abs(a / 2), cx, cy
}

// assemble joins way segments end to end into closed rings. Segments that never close
// are dropped: a broken multipolygon gives no area rather than a wrong one.
func assemble(segs [][][2]float64) [][][2]float64 {
	var rings [][][2]float64
	used := make([]bool, len(segs))
	for i := range segs {
		if used[i] || len(segs[i]) < 2 {
			continue
		}
		used[i] = true
		cur := slices.Clone(segs[i])
		for cur[0] != cur[len(cur)-1] {
			grown := false
			for j := range segs {
				if used[j] || len(segs[j]) < 2 {
					continue
				}
				s := segs[j]
				switch cur[len(cur)-1] {
				case s[0]:
					cur = append(cur, s[1:]...)
				case s[len(s)-1]:
					rev := slices.Clone(s)
					slices.Reverse(rev)
					cur = append(cur, rev[1:]...)
				default:
					continue
				}
				used[j], grown = true, true
				break
			}
			if !grown {
				break
			}
		}
		if len(cur) >= 4 && cur[0] == cur[len(cur)-1] {
			rings = append(rings, cur)
		}
	}
	return rings
}

// levels reads building:levels ("3", "2.5", "3;4" takes the first); 0 when absent or
// implausible.
func levels(t osm.Tags) float64 {
	s := t.Find("building:levels")
	if i := strings.IndexAny(s, ";,"); i >= 0 {
		s = s[:i]
	}
	v, err := strconv.ParseFloat(strings.TrimSpace(s), 64)
	if err != nil || v < 1 || v > 200 {
		return 0
	}
	return v
}

// scanKinds reads one object type per pass; the scanner skips decoding the others.
func scanKinds(ctx context.Context, path string, nodes, ways, rels bool, fn func(osm.Object)) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	s := osmpbf.New(ctx, f, runtime.GOMAXPROCS(0))
	defer s.Close()
	s.SkipNodes, s.SkipWays, s.SkipRelations = !nodes, !ways, !rels
	for s.Scan() {
		fn(s.Object())
	}
	return s.Err()
}
