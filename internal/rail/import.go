package rail

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

// Files are where `loopy rail import` puts the plan, under the data directory.
type Files struct{ Lines, Stations, Loops string }

func PlanFiles(data string) Files {
	d := filepath.Join(data, "rail")
	return Files{filepath.Join(d, "plan_lines.geojson"), filepath.Join(d, "plan_stations.geojson"), filepath.Join(d, "loops.geojson")}
}

// Convert converts the plan's layers from the File Geodatabase to GeoJSON in lon/lat,
// curves flattened, with GDAL's ogr2ogr: Go has no FileGDB reader, and this runs once
// per plan edit.
func Convert(ctx context.Context, im Import, data string, logf func(string, ...any)) error {
	if _, err := exec.LookPath("ogr2ogr"); err != nil {
		return fmt.Errorf("loopy rail import needs GDAL's ogr2ogr on PATH (dnf install gdal / apt install gdal-bin)")
	}
	gdb := im.GDB
	if strings.HasPrefix(gdb, "~/") {
		home, _ := os.UserHomeDir()
		gdb = filepath.Join(home, gdb[2:])
	}
	if _, err := os.Stat(gdb); err != nil {
		return fmt.Errorf("import.gdb: %w", err)
	}
	f := PlanFiles(data)
	if err := os.MkdirAll(filepath.Dir(f.Lines), 0o755); err != nil {
		return err
	}
	jobs := []struct {
		layer, dst, where string
	}{{im.Lines, f.Lines, ""}, {im.Stations, f.Stations, ""}, {im.Loops, f.Loops, im.LoopWhere}}
	for _, j := range jobs {
		if j.layer == "" {
			continue
		}
		tmp := j.dst + ".part"
		_ = os.Remove(tmp)
		args := []string{"-f", "GeoJSON", "-t_srs", "EPSG:4326", "-nlt", "CONVERT_TO_LINEAR", "-dim", "XY"}
		if j.where != "" {
			args = append(args, "-where", j.where)
		}
		args = append(args, tmp, gdb, j.layer)
		if out, err := exec.CommandContext(ctx, "ogr2ogr", args...).CombinedOutput(); err != nil {
			return fmt.Errorf("ogr2ogr %s: %w\n%s", j.layer, err, out)
		}
		if err := os.Rename(tmp, j.dst); err != nil {
			return err
		}
		logf("%s -> %s", j.layer, j.dst)
	}
	return nil
}
