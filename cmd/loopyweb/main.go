//go:build js && wasm

// Command loopyweb is the staging planner compiled to WebAssembly for the page loopy
// rail web writes. The page hands it the model (projects, unit costs, the table of
// pairs per buildable set) once, then the visitor's assumptions; it answers with the
// best three schedules, drawn.
package main

import (
	"encoding/json"
	"fmt"
	"syscall/js"

	"github.com/leiaSQ/loopy/internal/rail/stage"
)

type model struct {
	Projects []stage.Project `json:"projects"`
	Table    json.RawMessage `json:"table"`
}

type inputs struct {
	Params   stage.Params `json:"params"`
	Costs    stage.Costs  `json:"costs"`
	NoGrowth bool         `json:"no_growth"`
	Starts   int          `json:"starts"`
}

type plan struct {
	SVG      string        `json:"svg"`
	Subtitle string        `json:"subtitle"`
	Summary  stage.Summary `json:"summary"`
	Steps    []step        `json:"steps"`
}

type step struct {
	Project string   `json:"project"`
	Team    string   `json:"team"`
	Cost    float64  `json:"cost_musd"`
	Design  *float64 `json:"design_start,omitempty"` // calendar years; absent if not within the horizon
	Build   *float64 `json:"build_start,omitempty"`
	Open    *float64 `json:"open,omitempty"`
	Waited  float64  `json:"paused_years"`
	Gain    float64  `json:"gain"`
}

var (
	m     model
	table *stage.Table
)

func fail(err error) any {
	b, _ := json.Marshal(map[string]string{"error": err.Error()})
	return string(b)
}

func initModel(_ js.Value, args []js.Value) any {
	if err := json.Unmarshal([]byte(args[0].String()), &m); err != nil {
		return fail(err)
	}
	t, err := stage.ParseTable(m.Table)
	if err != nil {
		return fail(err)
	}
	if !t.Complete() {
		return fail(fmt.Errorf("the staging table is incomplete (%d of %d sets)", len(t.Sets), t.Total))
	}
	table = t
	return `{}`
}

func run(_ js.Value, args []js.Value) any {
	if table == nil {
		return fail(fmt.Errorf("model not loaded"))
	}
	var in inputs
	if err := json.Unmarshal([]byte(args[0].String()), &in); err != nil {
		return fail(err)
	}
	table.NoGrowth = in.NoGrowth
	pl, err := stage.New(in.Params, m.Projects, &in.Costs, table)
	if err != nil {
		return fail(err)
	}
	plans, err := pl.Best(stage.Search{Plans: 3, Prefix: 3, Starts: in.Starts, Seed: 1})
	if err != nil {
		return fail(err)
	}
	cal := func(t float64) *float64 {
		if t > float64(in.Params.Years) {
			return nil
		}
		y := float64(in.Params.StartYear) + t
		return &y
	}
	var out []plan
	for k, p := range plans {
		sum := pl.Summarize(p, table.TodayPairs)
		o := plan{Subtitle: sum.Subtitle(pl), Summary: sum}
		o.SVG = pl.SVG(p, stage.Chart{ID: fmt.Sprintf("p%d", k+1), Title: fmt.Sprintf("Plan %d", k+1), Subtitle: o.Subtitle})
		for _, s := range p.Steps {
			team := ""
			if s.Team >= 0 {
				team = string(rune('A' + s.Team))
			}
			o.Steps = append(o.Steps, step{Project: s.Project, Team: team, Cost: s.Cost, Design: cal(s.DesignStart),
				Build: cal(s.BuildStart), Open: cal(s.Open), Waited: s.Waited, Gain: s.Gain})
		}
		out = append(out, o)
	}
	b, err := json.Marshal(map[string]any{"plans": out})
	if err != nil {
		return fail(err)
	}
	return string(b)
}

func main() {
	js.Global().Set("loopyInit", js.FuncOf(initModel))
	js.Global().Set("loopyPlan", js.FuncOf(run))
	js.Global().Call("loopyReady")
	select {}
}
