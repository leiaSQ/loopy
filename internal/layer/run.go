package layer

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Run is one invocation of the pipeline.
type Run struct {
	Cfg    *Config
	Data   string // loopy -data
	Inputs string // directory of user-edited CSVs
	Rate   int    // download cap, bytes/s (Phase 2)
	Force  bool   // Phase 2: download again even if present
	Logf   func(string, ...any)

	dirs  Dirs
	id    string
	areas *namedAreas // OSM campus outlines, once loaded
}

// RunID names a run in the ledger: the config's hash plus the start time, so a ledger
// row can always be traced to the exact settings that made it.
func (r *Run) RunID() string { return r.id }

// Phases run in order. Phase 1 (scaffolding) runs before every other phase, and Phase 2
// (downloads) only when asked for, so a build never touches the network.
const LastPhase = 9

// Execute runs phase n. For n >= 3 it rebuilds from raw through phase n, since every
// stage's ledger depends on the stages before it.
func (r *Run) Execute(ctx context.Context, n int) error {
	if n < 1 || n > LastPhase {
		return fmt.Errorf("phase %d: want 1..%d", n, LastPhase)
	}
	r.dirs = r.Cfg.Dirs(r.Data)
	r.id = fmt.Sprintf("%s-%s", r.Cfg.Hash(), time.Now().UTC().Format("20060102T150405Z"))
	if err := r.scaffold(); err != nil {
		return err
	}
	switch n {
	case 1:
		r.Logf("phase 1: %s ready under %s; inputs in %s", r.Cfg.Path(), r.dirs.Root, r.Inputs)
		return nil
	case 2:
		return r.acquire(ctx)
	}

	b, err := r.loadBase()
	if err != nil {
		return err
	}
	p := filepath.Join(r.dirs.Interim(), "blocks_base.gpkg")
	if err := writeBlocksGPKG(p, "blocks_base", "Raw blocks: TIGER, PL 94-171, LODES WAC by job type", b, b.T); err != nil {
		return err
	}
	r.Logf("wrote %s", p)
	fp, err := r.loadFootprints(ctx, b)
	if err != nil {
		return err
	}
	if err := r.diagnostics(b, fp); err != nil {
		return err
	}
	if n == 3 {
		return nil
	}

	// Phases 4 on change values, all through one ledger, rebuilt from raw every run.
	st := r.newStage(b)
	na, err := r.loadAreas(ctx, b)
	if err != nil {
		return err
	}
	r.areas = na
	st.fp = fp
	loc := &locator{fp: fp, na: na, ix: st.ix}
	fmt.Fprintf(&st.md, "# Run report\n\nRun %s, config `%s`, phases 4 to %d.\n", r.id, r.Cfg.Path(), n)
	steps := []struct {
		n int
		f func() error
	}{
		{4, func() error { return r.schools(st) }},
		{5, func() error { return r.federal(st, loc) }},
		{6, func() error { return r.other(st, fp, loc) }},
		{7, func() error { return r.rake(ctx, st) }},
		{8, func() error { return r.final(st) }},
	}
	for _, s := range steps {
		if s.n > n {
			break
		}
		if err := s.f(); err != nil {
			return fmt.Errorf("phase %d: %w", s.n, err)
		}
	}
	if err := st.ledgered(); err != nil {
		return fmt.Errorf("the ledger does not reconcile: %w", err)
	}
	// The published ledger and run report always describe the published layer: a run
	// that stops before Phase 8 writes its own under interim/ and leaves them alone.
	ledger, report := r.dirs.Ledger(), r.dirs.RunReport()
	if n < 8 {
		ledger = filepath.Join(r.dirs.Interim(), fmt.Sprintf("adjustment_ledger_phase%d.csv", n))
		report = filepath.Join(r.dirs.Interim(), fmt.Sprintf("run_report_phase%d.md", n))
	}
	if err := st.l.WriteCSV(ledger); err != nil {
		return err
	}
	if err := os.WriteFile(report, []byte(st.md.String()), 0o644); err != nil {
		return err
	}
	r.Logf("ledger %s (%d rows, reconciled); report %s", ledger, len(st.l.Entries), report)
	if n >= 9 {
		if err := r.qa(st, st.opm); err != nil {
			return err
		}
		r.Logf("phase 9: %s", r.dirs.QAReport())
	}
	return nil
}

func (r *Run) scaffold() error {
	if err := r.dirs.MkdirAll(); err != nil {
		return err
	}
	return r.Cfg.EnsureInputs(r.Inputs, r.Logf)
}
