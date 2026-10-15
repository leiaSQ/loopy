package rail

import (
	"encoding/csv"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"strconv"
	"strings"
	"unicode"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
)

// Station is one station complex. Plan and circle-line stations within MergeDist of an
// existing one join it (a transfer), keeping their own name as an alias and their own
// point, so a service calling there by that name boards where that line's platform is.
type Station struct {
	ID      int
	Name    string
	Kind    string   // existing | plan | loop: where the station first came from
	GTFS    string   // parent stop_id, existing stations only
	Pt      geo.XY   // representative point
	Access  []geo.XY // where people walk to: entrances, or the platform point
	aliases map[string]geo.XY
}

// PtFor is where the platform of the line that calls the station by name is.
func (s *Station) PtFor(name string) geo.XY {
	if p, ok := s.aliases[Norm(name)]; ok {
		return p
	}
	return s.Pt
}

// Registry holds every station any scenario can use, findable by any of its names.
type Registry struct {
	St     []*Station
	byName map[string]*Station
	merge  float64
	Log    []string // merges and renames, for the report's notes
}

// sameName is how far a station may be from one of the same name and still be it.
const sameName = 1000.0

func NewRegistry(merge float64) *Registry {
	return &Registry{byName: map[string]*Station{}, merge: merge}
}

// Norm folds a station name for matching: case, punctuation and spacing are ignored,
// so "Mt Vernon Sq" and "MT VERNON SQ" agree; spelling differences do not.
func Norm(s string) string {
	var b strings.Builder
	space := false
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			if space && b.Len() > 0 {
				b.WriteByte(' ')
			}
			space = false
			b.WriteRune(r)
		default:
			space = true
		}
	}
	return b.String()
}

func (r *Registry) Find(name string) *Station { return r.byName[Norm(name)] }

// addExisting adds a station from the GTFS; existing stations never merge with each
// other, however close (Farragut North and West are two stations).
func (r *Registry) addExisting(id, name string, pts []geo.XY) {
	s := &Station{ID: len(r.St), Name: name, Kind: "existing", GTFS: id, Pt: pts[0], Access: pts,
		aliases: map[string]geo.XY{Norm(name): pts[0]}}
	r.St = append(r.St, s)
	r.byName[Norm(name)] = s
}

// Add places a plan or loop station: it joins the nearest station within the merge
// distance, or becomes a new one. A name already taken by a station too far away to be
// the same place gets a numbered suffix, which the log reports.
func (r *Registry) Add(name, kind string, p geo.XY) *Station {
	var near *Station
	best := r.merge
	// The same name within sameName is the same station drawn a little off (the plan
	// marks its transfers with the existing station's name).
	if s := r.byName[Norm(name)]; s != nil {
		if d := geo.Dist(p, s.Pt); d <= sameName {
			near, best = s, d
		}
	}
	for _, s := range r.St {
		if near != nil && Norm(near.Name) == Norm(name) {
			break
		}
		for _, q := range append([]geo.XY{s.Pt}, s.Access...) {
			if d := geo.Dist(p, q); d <= best {
				near, best = s, d
			}
		}
	}
	if near != nil {
		if prev := r.byName[Norm(name)]; prev != nil && prev != near {
			r.Log = append(r.Log, fmt.Sprintf("%s %q is %.0f m from %s but its name belongs to another station; kept as an alias of %s only", kind, name, best, near.Name, near.Name))
		} else {
			r.byName[Norm(name)] = near
		}
		if _, ok := near.aliases[Norm(name)]; !ok {
			near.aliases[Norm(name)] = p
			near.Access = append(near.Access, p)
			if Norm(name) != Norm(near.Name) || best > r.merge {
				r.Log = append(r.Log, fmt.Sprintf("%s %q joins %s (%.0f m)", kind, name, near.Name, best))
			}
		}
		return near
	}
	n := name
	for i := 2; r.byName[Norm(n)] != nil; i++ {
		n = fmt.Sprintf("%s (%d)", name, i)
	}
	if n != name {
		r.Log = append(r.Log, fmt.Sprintf("%s %q: another station already has that name; this one is %q", kind, name, n))
	}
	s := &Station{ID: len(r.St), Name: n, Kind: kind, Pt: p, Access: []geo.XY{p}, aliases: map[string]geo.XY{Norm(n): p}}
	r.St = append(r.St, s)
	r.byName[Norm(n)] = s
	return s
}

// AddGTFS adds today's stations with their entrances.
func (r *Registry) AddGTFS(sts []gtfs.Station) {
	for _, s := range sts {
		r.addExisting(s.ID, s.Name, s.Pts)
	}
}

// ---------------------------------------------------------------- inputs

// Feature is a GeoJSON feature reduced to what the plan needs, projected to UTM.
type Feature struct {
	Props map[string]any
	Pt    geo.XY     // Point geometry
	Lines [][]geo.XY // LineString / MultiLineString geometry
}

func (f Feature) Str(key string) string {
	if v, ok := f.Props[key]; ok && v != nil {
		return strings.TrimSpace(fmt.Sprint(v))
	}
	return ""
}

// ReadGeoJSON reads a FeatureCollection in lon/lat (what `loopy rail import` writes).
func ReadGeoJSON(path string) ([]Feature, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var fc struct {
		Features []struct {
			Properties map[string]any `json:"properties"`
			Geometry   *struct {
				Type        string          `json:"type"`
				Coordinates json.RawMessage `json:"coordinates"`
			} `json:"geometry"`
		} `json:"features"`
	}
	if err := json.Unmarshal(b, &fc); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	proj := func(c []float64) geo.XY { return geo.ToUTM(c[0], c[1]) }
	line := func(cs [][]float64) []geo.XY {
		out := make([]geo.XY, len(cs))
		for i, c := range cs {
			out[i] = proj(c)
		}
		return out
	}
	var out []Feature
	for _, f := range fc.Features {
		ft := Feature{Props: f.Properties}
		if g := f.Geometry; g != nil {
			var err error
			switch g.Type {
			case "Point":
				var c []float64
				if err = json.Unmarshal(g.Coordinates, &c); err == nil {
					ft.Pt = proj(c)
				}
			case "LineString":
				var c [][]float64
				if err = json.Unmarshal(g.Coordinates, &c); err == nil {
					ft.Lines = [][]geo.XY{line(c)}
				}
			case "MultiLineString":
				var c [][][]float64
				if err = json.Unmarshal(g.Coordinates, &c); err == nil {
					// Flattened ArcGIS curves come as consecutive parts; parts whose ends
					// touch are one line, so stations on different parts still share it.
					for _, l := range c {
						pts := line(l)
						if n := len(ft.Lines); n > 0 && len(pts) > 0 {
							last := ft.Lines[n-1]
							if geo.Dist(last[len(last)-1], pts[0]) < 5 {
								ft.Lines[n-1] = append(last, pts[1:]...)
								continue
							}
						}
						ft.Lines = append(ft.Lines, pts)
					}
				}
			default:
				err = fmt.Errorf("geometry type %s", g.Type)
			}
			if err != nil {
				return nil, fmt.Errorf("%s: %w", path, err)
			}
		}
		out = append(out, ft)
	}
	return out, nil
}

// LoopStation is one row of the circle line's station CSV.
type LoopStation struct {
	Name string
	Pt   geo.XY
}

// ReadLoopStations reads a CSV with at least name, lon and lat columns, in line order.
func ReadLoopStations(path string) ([]LoopStation, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	cr := csv.NewReader(f)
	hdr, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	col := map[string]int{}
	for i, h := range hdr {
		col[strings.TrimSpace(h)] = i
	}
	for _, need := range []string{"name", "lon", "lat"} {
		if _, ok := col[need]; !ok {
			return nil, fmt.Errorf("%s: no %q column", path, need)
		}
	}
	var out []LoopStation
	for {
		rec, err := cr.Read()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		lon, err1 := strconv.ParseFloat(rec[col["lon"]], 64)
		lat, err2 := strconv.ParseFloat(rec[col["lat"]], 64)
		if err1 != nil || err2 != nil || math.IsNaN(lon+lat) {
			return nil, fmt.Errorf("%s: bad lon/lat on %q", path, rec[col["name"]])
		}
		out = append(out, LoopStation{rec[col["name"]], geo.ToUTM(lon, lat)})
	}
	return out, nil
}
