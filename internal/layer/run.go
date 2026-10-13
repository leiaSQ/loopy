package layer

import (
	"context"
	"fmt"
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

	dirs Dirs
	id   string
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
	if err := r.diagnostics(b); err != nil {
		return err
	}
	if n == 3 {
		return nil
	}
	return fmt.Errorf("phase %d is not built yet (phases 1-3 ran)", n)
}

func (r *Run) scaffold() error {
	if err := r.dirs.MkdirAll(); err != nil {
		return err
	}
	return r.Cfg.EnsureInputs(r.Inputs, r.Logf)
}
