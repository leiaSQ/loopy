package layer

import (
	"database/sql"
	"encoding/binary"
	"math"
	"path/filepath"
	"testing"
)

func square(x0, y0, s float64, cw bool) [][2]float64 {
	r := [][2]float64{{x0, y0}, {x0 + s, y0}, {x0 + s, y0 + s}, {x0, y0 + s}, {x0, y0}}
	if cw {
		for i, j := 0, len(r)-1; i < j; i, j = i+1, j-1 {
			r[i], r[j] = r[j], r[i]
		}
	}
	return r
}

func TestGPKGRoundTrip(t *testing.T) {
	p := filepath.Join(t.TempDir(), "t.gpkg")
	g, err := CreateGPKG(p)
	if err != nil {
		t.Fatal(err)
	}
	// One block with a hole, listed hole first, plus a second part.
	poly := Polygon{square(1, 1, 1, false), square(0, 0, 3, true), square(10, 10, 1, true)}
	fields := []Field{{"block_geoid", "TEXT"}, {"JOBS", "REAL"}}
	err = g.Layer("blocks", "test", "MULTIPOLYGON", fields, func(yield func(Geometry, []any) bool) error {
		yield(poly, []any{"110010001001000", 12.0})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	err = g.Layer("totals", "", "", []Field{{"county", "TEXT"}, {"n", "INTEGER"}}, func(yield func(Geometry, []any) bool) error {
		yield(nil, []any{"11001", 5})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := g.Close(); err != nil {
		t.Fatal(err)
	}

	db, err := sql.Open("sqlite", p)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var appID, ver int
	db.QueryRow("PRAGMA application_id").Scan(&appID)
	db.QueryRow("PRAGMA user_version").Scan(&ver)
	if appID != 0x47504B47 || ver != 10400 {
		t.Errorf("application_id %x user_version %d", appID, ver)
	}
	var blob []byte
	var jobs float64
	if err := db.QueryRow(`SELECT geom, JOBS FROM blocks`).Scan(&blob, &jobs); err != nil {
		t.Fatal(err)
	}
	if string(blob[:2]) != "GP" || binary.LittleEndian.Uint32(blob[4:]) != 4326 || jobs != 12 {
		t.Fatalf("bad header or value: % x, %g", blob[:8], jobs)
	}
	minx := float64frombits(blob[8:])
	maxy := float64frombits(blob[32:])
	if minx != 0 || maxy != 11 {
		t.Errorf("envelope minx %g maxy %g, want 0 and 11", minx, maxy)
	}
	w := blob[40:]
	if w[0] != 1 || binary.LittleEndian.Uint32(w[1:]) != 6 || binary.LittleEndian.Uint32(w[5:]) != 2 {
		t.Errorf("want a 2-part MultiPolygon, got type %d parts %d", binary.LittleEndian.Uint32(w[1:]), binary.LittleEndian.Uint32(w[5:]))
	}
	// First part: outer + the hole.
	if rings := binary.LittleEndian.Uint32(w[14:]); rings != 2 {
		t.Errorf("first part has %d rings, want 2", rings)
	}
	var kind string
	db.QueryRow(`SELECT data_type FROM gpkg_contents WHERE table_name='totals'`).Scan(&kind)
	if kind != "attributes" {
		t.Errorf("totals data_type %q", kind)
	}
}

func float64frombits(b []byte) float64 {
	return math.Float64frombits(binary.LittleEndian.Uint64(b))
}

func TestPolygonContains(t *testing.T) {
	poly := Polygon{square(0, 0, 3, true), square(1, 1, 1, false)}
	for _, c := range []struct {
		p    [2]float64
		want bool
	}{{[2]float64{0.5, 0.5}, true}, {[2]float64{1.5, 1.5}, false}, {[2]float64{5, 5}, false}} {
		if got := poly.Contains(c.p); got != c.want {
			t.Errorf("Contains(%v) = %v", c.p, got)
		}
	}
}
