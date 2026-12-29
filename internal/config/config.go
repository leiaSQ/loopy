// Package config reads loopy.json: the route groups an analysis runs over, the loop
// deviations being judged, and the time-of-day periods speeds are aggregated by.
package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"time"
)

type Config struct {
	// Groups maps a group name to GTFS route_ids. A route_id on its own is also accepted
	// wherever a group is (see Routes), so single-route work needs no config entry.
	Groups map[string][]string `json:"groups"`
	Loops  []Loop              `json:"loops"`
	// Diversions are other routes sent through the streets a cut loop leaves.
	Diversions []Diversion `json:"diversions,omitempty"`
	Periods    []Period    `json:"periods"`
}

// Loop is one scheduled deviation: the stretch of a route's trip between the stop where
// it leaves its corridor and the stop where it rejoins.
type Loop struct {
	Name      string `json:"name"`
	Route     string `json:"route"`     // GTFS route_id
	Direction *int   `json:"direction"` // GTFS direction_id; nil = both
	EntryStop string `json:"entry_stop"`
	ExitStop  string `json:"exit_stop"`
	// Bypass is the straight-through path a bus would take if the loop were cut, as
	// lon/lat waypoints from the entry stop to the exit stop. It is routed over the road
	// network; empty means a straight line, which understates the bypass.
	Bypass [][2]float64 `json:"bypass,omitempty"`
	Note   string       `json:"note,omitempty"`
}

// Diversion is a route taken off its path to call at other stops and brought back to it.
type Diversion struct {
	Name  string       `json:"name"`
	Route string       `json:"route"`
	Label string       `json:"label,omitempty"` // for tables and figures; default Name
	Paths []DivertPath `json:"paths"`           // one per direction
}

// DivertPath replaces the stretch between two of the route's stops, Leave and Rejoin,
// both of which it still calls at.
type DivertPath struct {
	Direction int    `json:"direction"`
	Leave     string `json:"leave"`
	Rejoin    string `json:"rejoin"`
	// Via is what the bus passes in between, in order: a stop_id it calls at, or
	// "lon,lat" to drive through. The streets between them are routed.
	Via []string `json:"via"`
}

func (c *Config) Diversion(name string) (*Diversion, error) {
	var names []string
	for i := range c.Diversions {
		if c.Diversions[i].Name == name {
			return &c.Diversions[i], nil
		}
		names = append(names, c.Diversions[i].Name)
	}
	return nil, fmt.Errorf("no diversion %q in config (have: %s)", name, strings.Join(names, ", "))
}

// Period is a named time-of-day window in service-local time (America/New_York).
type Period struct {
	Name  string   `json:"name"`
	Start string   `json:"start"` // "HH:MM"
	End   string   `json:"end"`   // "HH:MM", exclusive; may be past 24:00 for late night
	Days  []string `json:"days"`  // "mon".."sun"; empty = every day
}

// Defaults are the periods used when the config defines none. They follow WMATA's own
// peak definitions loosely; override them in loopy.json for anything published.
var DefaultPeriods = []Period{
	{Name: "am", Start: "06:00", End: "09:00", Days: weekdays},
	{Name: "midday", Start: "09:00", End: "15:00", Days: weekdays},
	{Name: "pm", Start: "15:00", End: "19:00", Days: weekdays},
	{Name: "evening", Start: "19:00", End: "24:00", Days: weekdays},
	{Name: "weekend", Start: "06:00", End: "24:00", Days: []string{"sat", "sun"}},
	{Name: "all", Start: "00:00", End: "28:00"},
}

var weekdays = []string{"mon", "tue", "wed", "thu", "fri"}

// Load reads path. A missing file is not an error: it yields an empty config with the
// default periods, so single-route commands work before any config exists.
func Load(path string) (*Config, error) {
	c := &Config{}
	b, err := os.ReadFile(path)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return nil, err
	default:
		if err := json.Unmarshal(b, c); err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	if len(c.Periods) == 0 {
		c.Periods = DefaultPeriods
	}
	for _, p := range c.Periods {
		if _, _, err := p.window(); err != nil {
			return nil, fmt.Errorf("%s: period %q: %w", path, p.Name, err)
		}
	}
	return c, nil
}

// Routes resolves a comma-separated list of group names and route_ids into route_ids.
func (c *Config) Routes(sel string) []string {
	var out []string
	for s := range strings.SplitSeq(sel, ",") {
		s = strings.TrimSpace(s)
		if s == "" {
			continue
		}
		if g, ok := c.Groups[s]; ok {
			out = append(out, g...)
		} else {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func (c *Config) Loop(name string) (*Loop, error) {
	for i := range c.Loops {
		if c.Loops[i].Name == name {
			return &c.Loops[i], nil
		}
	}
	names := make([]string, len(c.Loops))
	for i, l := range c.Loops {
		names[i] = l.Name
	}
	return nil, fmt.Errorf("no loop %q in config (have: %s)", name, strings.Join(names, ", "))
}

func (c *Config) Period(name string) (*Period, error) {
	for i := range c.Periods {
		if c.Periods[i].Name == name {
			return &c.Periods[i], nil
		}
	}
	return nil, fmt.Errorf("no period %q (have: %s)", name, strings.Join(c.PeriodNames(), ", "))
}

func (c *Config) PeriodNames() []string {
	out := make([]string, len(c.Periods))
	for i, p := range c.Periods {
		out[i] = p.Name
	}
	return out
}

// Contains reports whether a moment falls in the period, given as the weekday of the
// service day it belongs to and minutes since that day's midnight. Those differ from the
// wall clock after midnight: a 01:00 Saturday trip is Friday's service at minute 1500,
// and a period "19:00".."26:00" catches it.
func (p *Period) Contains(serviceDay time.Weekday, minutesIntoServiceDay int) bool {
	if len(p.Days) > 0 && !slices.Contains(p.Days, strings.ToLower(serviceDay.String()[:3])) {
		return false
	}
	lo, hi, _ := p.window()
	return minutesIntoServiceDay >= lo && minutesIntoServiceDay < hi
}

func (p *Period) window() (lo, hi int, err error) {
	if lo, err = hhmm(p.Start); err != nil {
		return
	}
	if hi, err = hhmm(p.End); err != nil {
		return
	}
	if hi <= lo {
		err = fmt.Errorf("end %s is not after start %s", p.End, p.Start)
	}
	return
}

func hhmm(s string) (int, error) {
	var h, m int
	if _, err := fmt.Sscanf(s, "%d:%d", &h, &m); err != nil || m < 0 || m > 59 || h < 0 || h > 30 {
		return 0, fmt.Errorf("bad time %q, want HH:MM", s)
	}
	return h*60 + m, nil
}

// Example is written by `loopy init`.
const Example = `{
  "groups": {
    "example": ["C51", "C53"]
  },
  "loops": [
    {
      "name": "example-loop",
      "route": "C51",
      "direction": 0,
      "entry_stop": "REPLACE_WITH_STOP_ID",
      "exit_stop": "REPLACE_WITH_STOP_ID",
      "bypass": [],
      "note": "stop_ids are GTFS stop_id values; find them with: loopy stops -route C51"
    }
  ]
}
`
