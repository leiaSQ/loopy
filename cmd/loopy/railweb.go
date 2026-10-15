package main

import (
	"bytes"
	"compress/gzip"
	"context"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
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
func writeSite(ctx context.Context, out string, cfg *rail.Config, table *stage.Table) error {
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
	files := map[string][]byte{
		"index.html": siteIndex,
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
