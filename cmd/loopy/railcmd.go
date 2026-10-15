package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/leiaSQ/loopy/internal/geo"
	"github.com/leiaSQ/loopy/internal/gtfs"
	"github.com/leiaSQ/loopy/internal/rail"
	"github.com/leiaSQ/loopy/internal/rail/stage"
	"github.com/leiaSQ/loopy/internal/walkshed"
)

func railCmd() *command {
	fs := flag.NewFlagSet("rail", flag.ContinueOnError)
	o := &mapOpts{}
	o.cm.define(fs)
	railCfg := fs.String("rail-config", "rail.json", "rail plan: where its geometry comes from, the parameters, and the scenarios' services")
	csvOut := fs.String("csv", "", "also write one row per station (catchment and jobs reached in each scenario) to this CSV")
	fs.StringVar(&o.people, "people", "layer", "residents and jobs from: layer (the corrected layer) | raw (2020 Census + LODES as downloaded)")
	fs.StringVar(&o.layerCfg, "layer-config", "layer.json", "with -people layer: the layer config naming which vintage's layer to read")
	rate := fs.Int("rate", 300, "fetch: bandwidth cap in KB/s (0 = none), so a running poller keeps its share")
	force := fs.Bool("force", false, "fetch: download feeds again even if present")
	svgOut := fs.String("svg", "", "stage: also draw the plans as a timeline (SVG) in this file")
	siteOut := fs.String("out", "site", "web: directory to write the planning page into")
	return &command{name: "rail", fs: fs, run: func(ctx context.Context, args []string) error {
		cfg, err := rail.Load(*railCfg)
		if err != nil {
			return err
		}
		mode := "report"
		if len(args) > 0 {
			mode = args[0]
		}
		switch mode {
		case "import":
			return rail.Convert(ctx, cfg.Import, o.cm.data, log.Printf)
		case "fetch":
			if cfg.Params.Feeder == nil {
				return errors.New("rail config has no params.feeder.feeds to fetch")
			}
			if err := rail.FetchFeeds(ctx, o.cm.data, cfg.Params.Feeder.Feeds, *rate*1000, *force, log.Printf); err != nil {
				return err
			}
			if cfg.Staging != nil {
				return cfg.Staging.Growth.Fetch(ctx, o.cm.data, *rate*1000, log.Printf)
			}
			return nil
		case "report", "stations", "stage", "table", "web":
		case "pair":
			if len(args) != 3 {
				return errors.New("usage: loopy rail pair STATION STATION")
			}
		default:
			return errors.New("usage: loopy rail [flags] [import | fetch | stations | report | stage | table | web | pair A B]")
		}

		reg, b, err := railNetwork(o.cm.data, cfg)
		if err != nil {
			return err
		}
		if mode == "stations" {
			return listStations(reg)
		}
		if mode == "stage" || mode == "table" || mode == "web" {
			return railStage(ctx, o, cfg, reg, b, mode, *svgOut, *siteOut)
		}
		var nets []*rail.Net
		from := map[string]string{}
		build := map[string][]rail.Build{}
		for _, v := range cfg.Variants {
			from[v.Name] = v.From
			build[v.Name] = v.Build
		}
		for _, sc := range cfg.Expand() {
			var n *rail.Net
			if sc.GTFS {
				n, err = b.Today(sc.Name, sc.Note)
			} else {
				n, err = b.Plan(sc)
			}
			if err != nil {
				return err
			}
			nets = append(nets, n)
		}
		if len(nets) == 0 || !cfg.Scenarios[0].GTFS {
			return errors.New("rail config: the first scenario must be today's network (\"gtfs\": true); everything compares against it")
		}

		sheds, off, feederNote, err := railSheds(ctx, o, cfg, reg)
		if err != nil {
			return err
		}
		var notes []string
		if r, n := b.Calibration("heavy"); n > 0 {
			notes = append(notes, fmt.Sprintf("The heavy class's run-time model is %.2f× today's timetable on the %d station pairs both cover; legs priced by it carry that bias.", r, n))
		}
		if len(off) > 0 {
			notes = append(notes, fmt.Sprintf("No street within %.0f m of: %v; they count no one.", 300.0, off))
		}
		notes = append(notes, reg.Log...)
		if feederNote != "" {
			notes = append(notes, feederNote)
		}
		if pn := peopleNote[o.people]; pn != "" {
			notes = append(notes, pn)
		}

		var results []*rail.Result
		for _, n := range nets {
			r := rail.Evaluate(n, cfg.Params, sheds)
			r.From, r.Build = from[n.Name], build[n.Name]
			results = append(results, r)
		}
		if mode == "pair" {
			return rail.Pair(os.Stdout, reg, results, args[1], args[2])
		}
		rail.Report(os.Stdout, reg, results, notes)
		if *csvOut != "" {
			if err := rail.WriteStations(*csvOut, reg, results); err != nil {
				return err
			}
			log.Printf("wrote %s", *csvOut)
		}
		return nil
	}}
}

// railNetwork loads every station any scenario can use (today's from the rail GTFS,
// then the plan's and the circle line's, merged where they meet) and the builder that
// turns scenarios into networks.
func railNetwork(data string, cfg *rail.Config) (*rail.Registry, *rail.Builder, error) {
	path := gtfs.RailPath(data)
	sts, err := gtfs.LoadStations(path)
	if err != nil {
		return nil, nil, err
	}
	feed, err := gtfs.Load(path, nil, true)
	if err != nil {
		return nil, nil, err
	}
	reg := rail.NewRegistry(cfg.Params.MergeDist)
	reg.AddGTFS(sts)
	files := rail.PlanFiles(data)
	read := func(p string) ([]rail.Feature, error) {
		fs, err := rail.ReadGeoJSON(p)
		if errors.Is(err, os.ErrNotExist) {
			return nil, fmt.Errorf("%w (run: loopy rail import)", err)
		}
		return fs, err
	}
	pst, err := read(files.Stations)
	if err != nil {
		return nil, nil, err
	}
	for _, f := range pst {
		if n := f.Str("NAME"); n != "" {
			reg.Add(n, "plan", f.Pt)
		}
	}
	if cfg.Import.LoopStations != "" {
		ls, err := rail.ReadLoopStations(cfg.Import.LoopStations)
		if err != nil {
			return nil, nil, err
		}
		for _, s := range ls {
			reg.Add(s.Name, "loop", s.Pt)
		}
	}
	lines, err := read(files.Lines)
	if err != nil {
		return nil, nil, err
	}
	rings, err := read(files.Loops)
	if err != nil {
		return nil, nil, err
	}
	b, err := rail.NewBuilder(reg, cfg.Params, feed, lines, rings)
	return reg, b, err
}

func listStations(reg *rail.Registry) error {
	byKind := map[string][]string{}
	for _, s := range reg.St {
		byKind[s.Kind] = append(byKind[s.Kind], s.Name)
	}
	for _, k := range []string{"existing", "plan", "loop"} {
		names := byKind[k]
		sort.Strings(names)
		fmt.Printf("%s (%d):\n", k, len(names))
		for _, n := range names {
			fmt.Printf("  %s\n", n)
		}
	}
	for _, l := range reg.Log {
		fmt.Println("note:", l)
	}
	return nil
}

func feedNames(paths []string) []string {
	var out []string
	for i, p := range paths {
		if i == 0 {
			out = append(out, "Metrobus")
			continue
		}
		out = append(out, strings.TrimSuffix(filepath.Base(p), ".zip"))
	}
	return out
}

// railSheds builds every station's walking and feeder-bus catchments.
func railSheds(ctx context.Context, o *mapOpts, cfg *rail.Config, reg *rail.Registry) (*rail.Sheds, []string, string, error) {
	area := railArea(cfg, reg)
	net := loadNetworkIn(ctx, o.cm.data, area)
	if net == nil {
		return nil, nil, "", errors.New("rail needs the street network (run: loopy fetch osm)")
	}
	blocks := loadBlocksIn(o, area)
	if len(blocks) == 0 {
		return nil, nil, "", errors.New("rail needs residents and jobs (run: loopy fetch census, and loopy layer for the corrected layer)")
	}
	log.Printf("walksheds: %d stations over %d blocks", len(reg.St), len(blocks))
	g := walkshed.Build(net)
	var feederNote string
	sheds, off := rail.NewSheds(reg, g, blocks, cfg.Params.Walk)
	if f := cfg.Params.Feeder; f != nil {
		v, ok := gtfs.Latest(o.cm.data)
		if !ok {
			return nil, nil, "", errors.New("feeder buses need WMATA's bus GTFS (run: loopy fetch gtfs)")
		}
		paths := []string{v.Path}
		for _, src := range f.Feeds {
			p := rail.FeedPath(o.cm.data, src.Name)
			if _, err := os.Stat(p); err != nil {
				log.Printf("warning: feeder %s not downloaded (run: loopy rail fetch); left out", src.Name)
				continue
			}
			paths = append(paths, p)
		}
		all := map[int][]rail.StopCost{}
		for _, p := range paths {
			bus, err := gtfs.Load(p, nil, true)
			if err != nil {
				return nil, nil, "", fmt.Errorf("feeder %s: %w", p, err)
			}
			stops, err := rail.FeederStops(bus, reg, cfg.Params)
			if err != nil {
				return nil, nil, "", fmt.Errorf("feeder %s: %w", p, err)
			}
			n := 0
			for id, cs := range stops {
				all[id] = append(all[id], cs...)
				n += len(cs)
			}
			log.Printf("feeders: %s: %d routes, %d stop-to-station links", filepath.Base(p), len(bus.Routes), n)
		}
		if err := sheds.AddFeeders(g, all, cfg.Params); err != nil {
			return nil, nil, "", err
		}
		feederNote = fmt.Sprintf("Feeder bus feeds: %d (%s).", len(paths), strings.Join(feedNames(paths), ", "))
	}

	return sheds, off, feederNote, nil
}

func railArea(cfg *rail.Config, reg *rail.Registry) geo.BBox {
	area := geo.EmptyBBox()
	for _, s := range reg.St {
		area.Extend(s.Pt)
	}
	return area.Pad(cfg.Params.Walk + 500)
}

// railStage orders the plan's construction (loopy rail stage), fills the table of
// pairs per buildable set (loopy rail table), or writes the planning page (loopy rail
// web).
func railStage(ctx context.Context, o *mapOpts, cfg *rail.Config, reg *rail.Registry, b *rail.Builder, mode, svgOut, siteOut string) error {
	sg := cfg.Staging
	if sg == nil {
		return errors.New("rail config has no \"staging\" section")
	}
	var plan rail.Scenario
	for _, sc := range cfg.Scenarios {
		if sc.Name == sg.Plan {
			plan = sc
		}
	}
	tablePath := sg.Table
	if tablePath == "" {
		tablePath = filepath.Join("rail", "staging_table.json")
	}
	tablePath = filepath.Join(o.cm.data, tablePath)
	fp := sg.Fingerprint(plan, cfg.Params, o.people)
	var table *stage.Table
	if t, err := stage.ReadTable(tablePath); err == nil && t.Fingerprint == fp {
		table = t
	} else if err == nil {
		log.Printf("staging: %s was made with other inputs; ignoring it", tablePath)
	}
	if mode == "web" {
		if table == nil || !table.Complete() {
			return errors.New("the page needs the complete staging table (run: loopy rail table)")
		}
		notes, err := siteAssumptions(cfg, b, plan)
		if err != nil {
			return err
		}
		return writeSite(ctx, siteOut, cfg, table, notes)
	}

	pl, err := stage.New(sg.Params, sg.StageProjects(), cfg.Params.Costs, nil)
	if err != nil {
		return err
	}
	var today func(int) float64
	if mode == "stage" && table != nil && table.Complete() {
		log.Printf("staging: scoring from %s", tablePath)
		pl.Eval, today = table, table.TodayPairs
	} else {
		sheds, _, _, err := railSheds(ctx, o, cfg, reg)
		if err != nil {
			return err
		}
		raw, ok := blocksCache["raw"]
		if !ok {
			return errors.New("staging needs the raw 2020 blocks")
		}
		if err := sg.Growth.Load(o.cm.data, raw, railArea(cfg, reg)); err != nil {
			return err
		}
		live := &rail.Live{S: sg, Plan: plan, Build: b.Plan, Zones: sheds.Zones(cfg.Params.WalkSpeed), P: cfg.Params, Logf: log.Printf}
		todayNet, err := b.Today("today", "")
		if err != nil {
			return err
		}
		todayReach := live.Zones.Reach(todayNet, todayNet.Route(cfg.Params, len(todayNet.Used)), cfg.Params.Headline)
		if mode == "table" {
			masks := stage.Masks(pl.After())
			if table == nil {
				table = &stage.Table{Fingerprint: fp, Knots: rail.TableKnots(sg.Growth.BaseYear), Unit: 1e7, Headline: cfg.Params.Headline}
				for _, p := range sg.Projects {
					table.Projects = append(table.Projects, p.Name)
				}
			}
			table.Total = len(masks)
			if err := os.MkdirAll(filepath.Dir(tablePath), 0o755); err != nil {
				return err
			}
			log.Printf("staging table: %d buildable sets, %d stored", len(masks), len(table.Sets))
			if err := live.FillTable(table, masks, todayReach, func() error { return table.Write(tablePath) }); err != nil {
				return err
			}
			if err := table.Write(tablePath); err != nil {
				return err
			}
			log.Printf("wrote %s", tablePath)
			return nil
		}
		log.Printf("staging: no complete table for these inputs, so scoring networks as needed and finding one plan (loopy rail table makes the three)")
		pl.Eval = live
		today = func(y int) float64 { return live.PairsWith(todayReach, y) }
	}
	search := stage.Search{Plans: 3, Prefix: 3, Starts: 16, Seed: 1, Logf: log.Printf}
	if _, ok := pl.Eval.(*rail.Live); ok {
		search = stage.Search{Plans: 1, Logf: log.Printf}
	}
	plans, err := pl.Best(search)
	if err != nil {
		return err
	}
	pl.Report(os.Stdout, plans, today)
	if svgOut != "" {
		if err := os.WriteFile(svgOut, []byte(pl.Figure(plans, today)), 0o644); err != nil {
			return err
		}
		log.Printf("wrote %s", svgOut)
	}
	return nil
}
