package main

import (
	"context"
	"flag"
	"log"

	"github.com/leiaSQ/loopy/internal/layer"
)

// ---------------------------------------------------------------------------- layer

func layerCmd() *command {
	fs := flag.NewFlagSet("layer", flag.ContinueOnError)
	var cm common
	cm.define(fs)
	phase := fs.Int("phase", layer.LastPhase, "build through this phase, from raw: 1 scaffold, 2 download, 3 diagnostics, 4 schools, 5 federal, 6 other corrections, 7 control to COG, 8 final layer, 9 QA")
	lc := layerConfigFlag(fs)
	inputs := fs.String("inputs", "layer/inputs", "directory of the hand-edited input CSVs (tracked in git; lat/lon files at the top, block-keyed files under <vintage>/)")
	rate := fs.Int("rate", 300, "phase 2: bandwidth cap in KB/s (0 = none)")
	force := fs.Bool("force", false, "phase 2: download again even if the files are present")
	return &command{name: "layer", fs: fs, run: func(ctx context.Context, args []string) error {
		return runLayer(ctx, cm.data, *lc, *inputs, *phase, *rate, *force)
	}}
}

func layerConfigFlag(fs *flag.FlagSet) *string {
	return fs.String("layer-config", "layer.json", "layer config: data vintages, URLs, study counties and every tunable. A new Census or LODES release is a new config file, not a code change")
}

func runLayer(ctx context.Context, data, cfgPath, inputs string, phase, rate int, force bool) error {
	cfg, err := layer.LoadConfig(cfgPath)
	if err != nil {
		return err
	}
	r := &layer.Run{Cfg: cfg, Data: data, Inputs: inputs, Rate: rate * 1000, Force: force, Logf: log.Printf}
	return r.Execute(ctx, phase)
}
