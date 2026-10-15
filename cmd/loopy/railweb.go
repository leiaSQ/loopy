package main

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/leiaSQ/loopy/internal/rail"
	"github.com/leiaSQ/loopy/internal/rail/stage"
)

//go:embed web/index.html
var siteIndex []byte

// writeSite writes the planning page: index.html, data.js (the projects, the default
// assumptions and the table of pairs) and plan.js (Go's wasm loader and the planner,
// cmd/loopyweb, built here). The wasm and the data travel gzipped and base64-encoded
// inside .js files, so the site is only .html and .js: hosts that limit file types
// (Neocities' free plan, for one) serve it as well as any other.
func writeSite(ctx context.Context, out string, cfg *rail.Config, table *stage.Table, notes []string) error {
	sg := cfg.Staging
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	tmp, err := os.MkdirTemp("", "loopyweb")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	wasm := filepath.Join(tmp, "plan.wasm")
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-ldflags=-s -w", "-o", wasm, "github.com/leiaSQ/loopy/cmd/loopyweb")
	build.Env = append(os.Environ(), "GOOS=js", "GOARCH=wasm")
	build.Stderr = os.Stderr
	log.Printf("web: building the planner for the browser (go build, GOOS=js GOARCH=wasm)")
	if err := build.Run(); err != nil {
		return fmt.Errorf("building cmd/loopyweb (run loopy from the repository, with Go installed): %w", err)
	}
	root, err := exec.CommandContext(ctx, "go", "env", "GOROOT").Output()
	if err != nil {
		return err
	}
	loader, err := os.ReadFile(filepath.Join(strings.TrimSpace(string(root)), "lib", "wasm", "wasm_exec.js"))
	if err != nil {
		return err
	}
	bin, err := os.ReadFile(wasm)
	if err != nil {
		return err
	}
	tb, err := json.Marshal(table)
	if err != nil {
		return err
	}
	model, err := json.Marshal(map[string]any{
		"generated": time.Now().Format(time.DateOnly),
		"headline":  cfg.Params.Headline,
		"params":    sg.Params,
		"costs":     cfg.Params.Costs,
		"projects":  sg.StageProjects(),
		"table":     json.RawMessage(tb),
		"knots":     table.Knots,
		"notes":     notes,
	})
	if err != nil {
		return err
	}
	gz := func(b []byte) (string, error) {
		var buf bytes.Buffer
		w, _ := gzip.NewWriterLevel(&buf, gzip.BestCompression)
		if _, err := w.Write(b); err != nil {
			return "", err
		}
		if err := w.Close(); err != nil {
			return "", err
		}
		return base64.StdEncoding.EncodeToString(buf.Bytes()), nil
	}
	wz, err := gz(bin)
	if err != nil {
		return err
	}
	mz, err := gz(model)
	if err != nil {
		return err
	}
	// Versioned script URLs: a browser holding the last publish's data.js or plan.js
	// (GitHub Pages lets it keep them 10 minutes) fetches the new ones with the page.
	sum := sha256.Sum256([]byte(wz + mz))
	v := hex.EncodeToString(sum[:6])
	index := strings.NewReplacer(`src="data.js"`, `src="data.js?v=`+v+`"`, `src="plan.js"`, `src="plan.js?v=`+v+`"`).Replace(string(siteIndex))
	files := map[string][]byte{
		"index.html": []byte(index),
		"plan.js":    append(append(loader, "\nwindow.LOOPY_WASM = \""...), wz+"\";\n"...),
		"data.js":    []byte("window.LOOPY_DATA = \"" + mz + "\";\n"),
		".nojekyll":  nil, // GitHub Pages serves the files as they are
	}
	for name, b := range files {
		if err := os.WriteFile(filepath.Join(out, name), b, 0o644); err != nil {
			return err
		}
		log.Printf("web: wrote %s (%.1f MB)", filepath.Join(out, name), float64(len(b))/1e6)
	}
	return nil
}

// siteAssumptions lists, in a line each, what the page takes as fixed: the network
// model's parameters as rail.json sets them and the service the plan's track allows.
func siteAssumptions(cfg *rail.Config, b *rail.Builder, plan rail.Scenario) ([]string, error) {
	p, sg := cfg.Params, cfg.Staging
	peak := fmt.Sprintf("%s–%s", p.Peak[0], p.Peak[1])
	out := []string{
		fmt.Sprintf("Score: residents × jobs whose door-to-door trip by Metrorail takes %.0f min or less in the morning peak (%s).", p.Headline, peak),
	}
	access := fmt.Sprintf("Access: a walk of up to %.0f m along streets at %.1f m/s", p.Walk, p.WalkSpeed)
	if f := p.Feeder; f != nil {
		access += fmt.Sprintf(", or one bus ride (Metrobus and %d local operators, today's routes) within %.0f min door to station plus %.0f min to change to the train", len(f.Feeds), f.MaxAccess, f.Penalty)
	}
	out = append(out, access+".",
		fmt.Sprintf("Trips: wait half the headway; each transfer adds the platform walk, half the next headway and %.0f min; stations within %.0f m connect on foot.", p.TransferPenalty, p.TransferWalk))
	if c := p.Capacity; c != nil {
		full, err := b.Plan(plan)
		if err != nil {
			return nil, err
		}
		none, err := b.Plan(sg.Scenario(plan, sg.Built(0)))
		if err != nil {
			return nil, err
		}
		var pockets []string
		for _, n := range []*rail.Net{full, none} {
			for _, sv := range n.Svcs[:len(n.Svcs)-n.Common] {
				for _, e := range sv.Ends {
					if at, ok := strings.CutPrefix(e, "pocket track at "); ok && !slices.Contains(pockets, at) {
						pockets = append(pockets, at)
					}
				}
			}
		}
		for name, t := range c.Turns {
			if t == c.PocketTph && !slices.Contains(pockets, name) {
				pockets = append(pockets, name)
			}
		}
		slices.Sort(pockets)
		svc := fmt.Sprintf("Service: every line runs as often as its track allows, rebalanced as each project opens: %s trains an hour each way on any stretch of track, %s at a terminus, %s where a line turns on a pocket track",
			num(c.TrunkTph), num(c.TerminalTph), num(c.PocketTph))
		if len(pockets) > 0 {
			svc += " (" + strings.Join(pockets, ", ") + ")"
		}
		out = append(out, svc+"; lines meeting at a limit share it evenly. Today's network runs as timetabled.")
		var f []string
		for _, sv := range full.Svcs[:len(full.Svcs)-full.Common] {
			f = append(f, fmt.Sprintf("%s %s", sv.Name, num(sv.TPH)))
		}
		out = append(out, "With every project open, trains an hour: "+strings.Join(f, ", ")+".")
		for _, sv := range none.Svcs[:len(none.Svcs)-none.Common] {
			k := slices.IndexFunc(none.Svcs, func(o *rail.Svc) bool { return o.Name == sv.TPHWith })
			if sv.TPHWith == "" || k < 0 {
				continue
			}
			o := none.Svcs[k]
			out = append(out, fmt.Sprintf("Until its own track opens, %s alternates: half its trains end at %s, half run on to %s.",
				o.Name, o.Stops[len(o.Stops)-1].Name, sv.Stops[len(sv.Stops)-1].Name))
		}
	}
	var cls []string
	for _, name := range slices.Sorted(maps.Keys(p.Classes)) {
		c := p.Classes[name]
		cls = append(cls, fmt.Sprintf("%s %.0f km/h, %.1f m/s², %.0f s dwell", name, c.MaxKmh, c.Accel, c.Dwell))
	}
	out = append(out, fmt.Sprintf("Run times: today's timetable where trains already run; new track by class (%s).", strings.Join(cls, "; ")))
	if g := sg.Growth; g.Cell > 0 {
		out = append(out, fmt.Sprintf("Growth: residents follow their %.0f km area's 2010–2020 census trend (×%s to ×%s), jobs the region's; off, %d counts throughout.", g.Cell/1000, num(g.MinFactor), num(g.MaxFactor), g.BaseYear))
	}
	out = append(out,
		"Construction: one crew lays all new track, one project at a time; a team carries each project from design to opening.",
		"“Over today's network” compares with today's lines as timetabled, so it includes the extra trains above.",
		"Infill stations on existing lines (River Terrace) are left out of the schedule and count as open throughout.",
		"Not modelled: crowding, fleet and yards, operating cost, changes to the bus network.")
	return out, nil
}

func num(v float64) string { return strconv.FormatFloat(v, 'f', -1, 64) }
