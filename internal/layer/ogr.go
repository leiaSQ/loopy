package layer

import (
	"archive/zip"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// ogrConvert turns a source GDAL reads but Go does not (a File Geodatabase, an XLSX
// sheet) into a format the pipeline parses, under interim/converted/. It reruns only
// when the source's manifest hash changes. args are extra ogr2ogr arguments placed
// before the destination and source (e.g. -t_srs EPSG:4326). This is the pipeline's
// one external dependency, and only for sources that need it.
func (r *Run) ogrConvert(ctx context.Context, src, dstName, format string, args ...string) (string, error) {
	if _, err := exec.LookPath("ogr2ogr"); err != nil {
		return "", fmt.Errorf("reading %s needs GDAL's ogr2ogr on PATH (dnf install gdal / apt install gdal-bin)", filepath.Base(src))
	}
	sum, err := sha256File(src)
	if err != nil {
		return "", err
	}
	dir := filepath.Join(r.dirs.Interim(), "converted")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	dst := filepath.Join(dir, dstName)
	stamp := dst + ".sha256"
	if b, err := os.ReadFile(stamp); err == nil && strings.TrimSpace(string(b)) == sum+" "+strings.Join(args, " ") {
		if _, err := os.Stat(dst); err == nil {
			return dst, nil
		}
	}
	in := src
	if strings.HasSuffix(strings.ToLower(src), ".zip") {
		in = "/vsizip/" + src
		if inner := zipGDB(src); inner != "" {
			in += "/" + inner
		}
	}
	tmp := dst + ".part" + filepath.Ext(dst)
	_ = os.Remove(tmp)
	cmd := exec.CommandContext(ctx, "ogr2ogr", append(append([]string{"-f", format}, args...), tmp, in)...)
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("ogr2ogr %s: %w\n%s", filepath.Base(src), err, out)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return "", err
	}
	r.Logf("converted %s -> %s", filepath.Base(src), dst)
	return dst, os.WriteFile(stamp, []byte(sum+" "+strings.Join(args, " ")+"\n"), 0o644)
}

// zipGDB finds a .gdb directory inside a zip: GDAL opens /vsizip/x.zip/name.gdb, not
// the zip itself.
func zipGDB(path string) string {
	zr, err := zip.OpenReader(path)
	if err != nil {
		return ""
	}
	defer zr.Close()
	for _, f := range zr.File {
		if i := strings.Index(f.Name, ".gdb/"); i >= 0 {
			return f.Name[:i+4]
		}
	}
	return ""
}
