// Package rail judges Metrorail expansion plans by the station pairs they connect, not
// only by the people new stations reach on foot. A plan is a set of services (ordered
// station lists with a headway); today's network comes from WMATA's rail GTFS. For each
// scenario every station gets a walking catchment of residents and jobs, every station
// pair a door-to-door time (walk, wait, ride, transfers), and the report counts the
// resident-job pairs within a threshold, before and after, and what each part of the
// plan adds. `loopy -h rail` is the user's guide; rail.json holds the plan.
package rail

import (
	"encoding/json"
	"fmt"
	"os"
	"slices"

	"github.com/leiaSQ/loopy/internal/rail/stage"
)

type Config struct {
	Import    Import     `json:"import"`
	Params    Params     `json:"params"`
	Scenarios []Scenario `json:"scenarios"`
	// Variants are scenarios built from another by taking services or stations out,
	// so the report can say what each part of a plan adds.
	Variants []Variant `json:"variants"`
	// Staging, when set, orders the plan's construction (loopy rail stage).
	Staging *Staging `json:"staging,omitempty"`
}

// Import names where the plan's geometry comes from. GDB is read only by `loopy rail
// import`, which converts the layers to GeoJSON under data/rail/ with GDAL's ogr2ogr.
type Import struct {
	GDB      string `json:"gdb"`
	Lines    string `json:"lines"`    // plan track segments (layer name)
	Stations string `json:"stations"` // plan stations; name field NAME
	Loops    string `json:"loops"`    // circle lines
	// LoopWhere is an ogr2ogr -where filter on the loops layer.
	LoopWhere string `json:"loop_where"`
	// LoopStations is a CSV (name, lon, lat, ...) of the circle line's stations, kept
	// in the repo because they were placed by hand, not drawn in the GDB.
	LoopStations string `json:"loop_stations"`
}

type Params struct {
	Walk            float64          `json:"walk_m"`          // catchment along the street network
	WalkSpeed       float64          `json:"walk_speed_mps"`  // for access, egress and transfer walks
	TransferPenalty float64          `json:"transfer_min"`    // added to every transfer, on top of the wait
	TransferWalk    float64          `json:"transfer_walk_m"` // stations this close (straight line) link by walking
	MergeDist       float64          `json:"merge_m"`         // a plan or loop station this close to another is the same station
	OnLine          float64          `json:"on_line_m"`       // a station this close to a track line is on it
	Detour          float64          `json:"detour"`          // track length over straight line when no drawn line joins two stations
	Peak            [2]string        `json:"peak"`            // window for today's headways and run times, "07:00"
	Thresholds      []float64        `json:"thresholds_min"`
	Headline        float64          `json:"headline_min"` // the threshold the summary and rankings use
	Classes         map[string]Class `json:"classes"`
	// Costs price what a variant leaves out, so the report can rank parts by pairs per
	// dollar. Millions, by construction type.
	Costs *Costs `json:"costs,omitempty"`
	// Capacity, when set, runs planned services as often as the track allows and
	// their headway_min goes unused.
	Capacity *Capacity `json:"capacity,omitempty"`
	// Feeder, when set, lets people reach stations by one bus ride as well as on foot,
	// from the newest bus GTFS (loopy fetch gtfs).
	Feeder *Feeder `json:"feeder,omitempty"`
}

// Class prices running time between stations that today's timetable does not cover:
// accelerate to MaxKmh (if the spacing allows), cruise, brake, then dwell.
type Class struct {
	MaxKmh float64 `json:"max_kmh"`
	Accel  float64 `json:"accel_mps2"` // also used for braking
	Dwell  float64 `json:"dwell_s"`
}

// Costs and Build price construction; the staging package owns them so the browser
// planner can reprice projects.
type (
	Costs = stage.Costs
	Build = stage.Build
)

type Scenario struct {
	Name string `json:"name"`
	Note string `json:"note,omitempty"`
	// GTFS builds the scenario from today's rail timetable instead of Services.
	GTFS     bool      `json:"gtfs,omitempty"`
	Services []Service `json:"services,omitempty"`
}

// Service is one line or branch: trains running Stations in order (and back).
type Service struct {
	Name    string  `json:"name"`
	Class   string  `json:"class"`
	Headway float64 `json:"headway_min,omitempty"`
	Ring    bool    `json:"ring,omitempty"` // the last station runs on to the first
	// Express services skip stations other services stop at, on their track; with
	// params.capacity they share it.
	Express bool `json:"express,omitempty"`
	// TPHWith names a service this one runs as many trains as (with params.capacity):
	// the two halves of a line whose trains alternate between two ends, as Yellow
	// turning at Mt Vernon Sq and running on to Greenbelt.
	TPHWith  string   `json:"tph_with,omitempty"`
	Stations []string `json:"stations"`
	Note     string   `json:"note,omitempty"`
}

type Variant struct {
	Name string `json:"name"`
	From string `json:"from"`
	// DropServices removes whole services; DropStations removes stations from every
	// service, whose neighbours then join directly, timed like any other pair.
	DropServices []string `json:"drop_services,omitempty"`
	DropStations []string `json:"drop_stations,omitempty"`
	// ReplaceServices swaps in services by name (or adds them): a counterfactual
	// routing, such as Blue back on today's trunk without the Georgetown tunnel.
	ReplaceServices []Service `json:"replace_services,omitempty"`
	// Build is what the missing part would cost to build, for value for money.
	Build []Build `json:"build,omitempty"`
	Note  string  `json:"note,omitempty"`
}

func Load(path string) (*Config, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	c := &Config{}
	if err := json.Unmarshal(b, c); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return c, c.check()
}

func (c *Config) check() error {
	p := &c.Params
	if p.Walk <= 0 || p.WalkSpeed <= 0 || p.Headline <= 0 {
		return fmt.Errorf("rail config: walk_m, walk_speed_mps and headline_min must be positive")
	}
	if !slices.Contains(p.Thresholds, p.Headline) {
		p.Thresholds = append(p.Thresholds, p.Headline)
		slices.Sort(p.Thresholds)
	}
	needHead := 1.0
	if p.Capacity != nil {
		if err := p.Capacity.check(); err != nil {
			return err
		}
		needHead = 0
	}
	names := map[string]bool{}
	for _, s := range c.Scenarios {
		if names[s.Name] {
			return fmt.Errorf("rail config: scenario %q twice", s.Name)
		}
		names[s.Name] = true
		for _, sv := range s.Services {
			if _, ok := p.Classes[sv.Class]; !ok {
				return fmt.Errorf("rail config: scenario %q service %q: class %q is not in params.classes", s.Name, sv.Name, sv.Class)
			}
			if sv.Headway < needHead || len(sv.Stations) < 2 {
				return fmt.Errorf("rail config: scenario %q service %q needs headway_min (or params.capacity) and two or more stations", s.Name, sv.Name)
			}
		}
	}
	for _, v := range c.Variants {
		for _, sv := range v.ReplaceServices {
			if _, ok := p.Classes[sv.Class]; !ok || sv.Headway < needHead || len(sv.Stations) < 2 {
				return fmt.Errorf("rail config: variant %q service %q needs a known class, headway_min (or params.capacity) and two or more stations", v.Name, sv.Name)
			}
		}
		if names[v.Name] {
			return fmt.Errorf("rail config: variant %q reuses a scenario name", v.Name)
		}
		if !names[v.From] {
			return fmt.Errorf("rail config: variant %q: from %q is not a scenario defined before it", v.Name, v.From)
		}
		names[v.Name] = true
	}
	if c.Staging != nil {
		return c.Staging.check(names)
	}
	return nil
}

// Expand returns the scenarios followed by the variants made concrete.
func (c *Config) Expand() []Scenario {
	out := slices.Clone(c.Scenarios)
	byName := map[string]Scenario{}
	for _, s := range out {
		byName[s.Name] = s
	}
	for _, v := range c.Variants {
		base := byName[v.From]
		s := Scenario{Name: v.Name, Note: v.Note, GTFS: base.GTFS}
		repl := map[string]Service{}
		for _, r := range v.ReplaceServices {
			repl[r.Name] = r
		}
		for _, sv := range base.Services {
			if slices.Contains(v.DropServices, sv.Name) {
				continue
			}
			if r, ok := repl[sv.Name]; ok {
				sv = r
				delete(repl, sv.Name)
			}
			sv.Stations = slices.DeleteFunc(slices.Clone(sv.Stations), func(n string) bool {
				return slices.ContainsFunc(v.DropStations, func(d string) bool { return Norm(d) == Norm(n) })
			})
			if len(sv.Stations) >= 2 {
				s.Services = append(s.Services, sv)
			}
		}
		for _, r := range v.ReplaceServices {
			if _, left := repl[r.Name]; left {
				s.Services = append(s.Services, r)
			}
		}
		out = append(out, s)
		byName[s.Name] = s
	}
	return out
}
