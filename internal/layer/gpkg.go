package layer

import (
	"database/sql"
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"os"
	"strings"

	_ "modernc.org/sqlite" // pure Go: keeps CGO_ENABLED=0 builds working
)

// GPKG writes OGC GeoPackage 1.4 files: just enough of the spec (core tables, feature
// and attribute tables, standard geometry blobs) for QGIS and GDAL to open them. Data is
// stored in EPSG:4326 lon/lat.
type GPKG struct {
	db   *sql.DB
	path string
}

const srs4326 = `GEOGCS["WGS 84",DATUM["WGS_1984",SPHEROID["WGS 84",6378137,298.257223563,AUTHORITY["EPSG","7030"]],AUTHORITY["EPSG","6326"]],PRIMEM["Greenwich",0,AUTHORITY["EPSG","8901"]],UNIT["degree",0.0174532925199433,AUTHORITY["EPSG","9122"]],AUTHORITY["EPSG","4326"]]`

// CreateGPKG replaces any file at path. Outputs are rebuilt whole on every run.
func CreateGPKG(path string) (*GPKG, error) {
	tmp := path + ".part"
	_ = os.Remove(tmp)
	db, err := sql.Open("sqlite", tmp)
	if err != nil {
		return nil, err
	}
	db.SetMaxOpenConns(1)
	stmts := []string{
		`PRAGMA application_id = 1196444487`, // "GPKG"
		`PRAGMA user_version = 10400`,
		`PRAGMA journal_mode = OFF`,
		`PRAGMA synchronous = OFF`,
		`CREATE TABLE gpkg_spatial_ref_sys (srs_name TEXT NOT NULL, srs_id INTEGER PRIMARY KEY,
			organization TEXT NOT NULL, organization_coordsys_id INTEGER NOT NULL,
			definition TEXT NOT NULL, description TEXT)`,
		`CREATE TABLE gpkg_contents (table_name TEXT NOT NULL PRIMARY KEY, data_type TEXT NOT NULL,
			identifier TEXT UNIQUE, description TEXT DEFAULT '',
			last_change DATETIME NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
			min_x DOUBLE, min_y DOUBLE, max_x DOUBLE, max_y DOUBLE, srs_id INTEGER,
			CONSTRAINT fk_gc_r_srs_id FOREIGN KEY (srs_id) REFERENCES gpkg_spatial_ref_sys(srs_id))`,
		`CREATE TABLE gpkg_geometry_columns (table_name TEXT NOT NULL, column_name TEXT NOT NULL,
			geometry_type_name TEXT NOT NULL, srs_id INTEGER NOT NULL, z TINYINT NOT NULL, m TINYINT NOT NULL,
			CONSTRAINT pk_geom_cols PRIMARY KEY (table_name, column_name),
			CONSTRAINT fk_gc_tn FOREIGN KEY (table_name) REFERENCES gpkg_contents(table_name),
			CONSTRAINT fk_gc_srs FOREIGN KEY (srs_id) REFERENCES gpkg_spatial_ref_sys (srs_id))`,
		`INSERT INTO gpkg_spatial_ref_sys VALUES
			('Undefined cartesian SRS', -1, 'NONE', -1, 'undefined', NULL),
			('Undefined geographic SRS', 0, 'NONE', 0, 'undefined', NULL),
			('WGS 84 geodetic', 4326, 'EPSG', 4326, '` + srs4326 + `', 'longitude/latitude coordinates in decimal degrees on the WGS 84 spheroid')`,
	}
	for _, s := range stmts {
		if _, err := db.Exec(s); err != nil {
			db.Close()
			return nil, fmt.Errorf("%s: %w", path, err)
		}
	}
	return &GPKG{db: db, path: path}, nil
}

// Close finishes the file and moves it into place.
func (g *GPKG) Close() error {
	if err := g.db.Close(); err != nil {
		return err
	}
	return os.Rename(g.path+".part", g.path)
}

// Field is one attribute column. Type is REAL, INTEGER or TEXT.
type Field struct{ Name, Type string }

// Geometry is a Point or a Polygon in lon/lat.
type Geometry interface{ wkb(b []byte) []byte }

type Point [2]float64

// Polygon is a list of rings as a shapefile lists them: outer rings clockwise, holes
// counter-clockwise, in any order. It is written as a MultiPolygon.
type Polygon [][][2]float64

// Layer writes one table. geomType "" makes a plain attribute table; otherwise
// "POINT" or "MULTIPOLYGON". rows yields each row's geometry (nil for attributes) and
// values in fields order; it stops at the first error it returns.
func (g *GPKG) Layer(name, description, geomType string, fields []Field, rows func(yield func(Geometry, []any) bool) error) error {
	if !validIdent(name) {
		return fmt.Errorf("gpkg: bad table name %q", name)
	}
	cols := []string{"fid INTEGER PRIMARY KEY AUTOINCREMENT"}
	names := []string{}
	if geomType != "" {
		cols = append(cols, "geom "+geomType)
		names = append(names, "geom")
	}
	for _, f := range fields {
		if !validIdent(f.Name) {
			return fmt.Errorf("gpkg: bad column name %q", f.Name)
		}
		cols = append(cols, fmt.Sprintf("%q %s", f.Name, f.Type))
		names = append(names, fmt.Sprintf("%q", f.Name))
	}
	tx, err := g.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec(fmt.Sprintf("CREATE TABLE %q (%s)", name, strings.Join(cols, ", "))); err != nil {
		return fmt.Errorf("gpkg %s: %w", name, err)
	}
	ins, err := tx.Prepare(fmt.Sprintf("INSERT INTO %q (%s) VALUES (%s)", name, strings.Join(names, ", "),
		strings.TrimSuffix(strings.Repeat("?, ", len(names)), ", ")))
	if err != nil {
		return err
	}
	env := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	var werr error
	err = rows(func(geom Geometry, vals []any) bool {
		args := vals
		if geomType != "" {
			if geom == nil {
				werr = fmt.Errorf("gpkg %s: row without geometry", name)
				return false
			}
			blob, e := geomBlob(geom)
			extend(&env, e)
			args = append([]any{blob}, vals...)
		}
		if _, werr = ins.Exec(args...); werr != nil {
			werr = fmt.Errorf("gpkg %s: %w", name, werr)
			return false
		}
		return true
	})
	if err = errors.Join(err, werr); err != nil {
		return err
	}
	if geomType == "" {
		_, err = tx.Exec(`INSERT INTO gpkg_contents (table_name, data_type, identifier, description) VALUES (?, 'attributes', ?, ?)`,
			name, name, description)
	} else {
		var bbox []any
		if env[0] <= env[2] {
			bbox = []any{env[0], env[1], env[2], env[3]}
		} else {
			bbox = []any{nil, nil, nil, nil}
		}
		_, err = tx.Exec(`INSERT INTO gpkg_contents (table_name, data_type, identifier, description, min_x, min_y, max_x, max_y, srs_id)
			VALUES (?, 'features', ?, ?, ?, ?, ?, ?, 4326)`, append([]any{name, name, description}, bbox...)...)
		if err == nil {
			_, err = tx.Exec(`INSERT INTO gpkg_geometry_columns VALUES (?, 'geom', ?, 4326, 0, 0)`, name, geomType)
		}
	}
	if err != nil {
		return err
	}
	return tx.Commit()
}

func validIdent(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !(r == '_' || r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9') {
			return false
		}
	}
	return true
}

func extend(env *[4]float64, e [4]float64) {
	env[0] = min(env[0], e[0])
	env[1] = min(env[1], e[1])
	env[2] = max(env[2], e[2])
	env[3] = max(env[3], e[3])
}

// geomBlob is the GeoPackage binary header (magic, version 0, little-endian, xy
// envelope, srs 4326) followed by standard little-endian WKB.
func geomBlob(g Geometry) ([]byte, [4]float64) {
	env := envelope(g)
	b := []byte{'G', 'P', 0, 0b0000_0011} // flags: envelope type 1 (xy), little-endian
	b = binary.LittleEndian.AppendUint32(b, 4326)
	// GeoPackage envelope order is minx, maxx, miny, maxy.
	for _, v := range []float64{env[0], env[2], env[1], env[3]} {
		b = binary.LittleEndian.AppendUint64(b, math.Float64bits(v))
	}
	return g.wkb(b), env
}

func envelope(g Geometry) [4]float64 {
	env := [4]float64{math.Inf(1), math.Inf(1), math.Inf(-1), math.Inf(-1)}
	add := func(p [2]float64) { extend(&env, [4]float64{p[0], p[1], p[0], p[1]}) }
	switch g := g.(type) {
	case Point:
		add(g)
	case Polygon:
		for _, r := range g {
			for _, p := range r {
				add(p)
			}
		}
	}
	return env
}

func appendPt(b []byte, p [2]float64) []byte {
	b = binary.LittleEndian.AppendUint64(b, math.Float64bits(p[0]))
	return binary.LittleEndian.AppendUint64(b, math.Float64bits(p[1]))
}

func (p Point) wkb(b []byte) []byte {
	b = append(b, 1)
	b = binary.LittleEndian.AppendUint32(b, 1)
	return appendPt(b, p)
}

func (p Polygon) wkb(b []byte) []byte {
	parts := p.parts()
	b = append(b, 1)
	b = binary.LittleEndian.AppendUint32(b, 6) // MultiPolygon
	b = binary.LittleEndian.AppendUint32(b, uint32(len(parts)))
	for _, rings := range parts {
		b = append(b, 1)
		b = binary.LittleEndian.AppendUint32(b, 3) // Polygon
		b = binary.LittleEndian.AppendUint32(b, uint32(len(rings)))
		for _, r := range rings {
			b = binary.LittleEndian.AppendUint32(b, uint32(len(r)))
			for _, pt := range r {
				b = appendPt(b, pt)
			}
		}
	}
	return b
}

// parts groups shapefile rings into polygons: each clockwise ring is an outer, and
// each counter-clockwise ring is a hole of the outer that contains it. A hole inside no
// outer is kept as an outer of its own rather than dropped.
func (p Polygon) parts() [][][][2]float64 {
	var outers [][][][2]float64
	var holes [][][2]float64
	for _, r := range p {
		if len(r) < 4 {
			continue
		}
		if signedArea(r) < 0 { // clockwise
			outers = append(outers, [][][2]float64{r})
		} else {
			holes = append(holes, r)
		}
	}
	for _, h := range holes {
		placed := false
		for i := range outers {
			if inRing(h[0], outers[i][0]) {
				outers[i] = append(outers[i], h)
				placed = true
				break
			}
		}
		if !placed {
			outers = append(outers, [][][2]float64{h})
		}
	}
	return outers
}

func signedArea(r [][2]float64) float64 {
	var a float64
	for i := range len(r) - 1 {
		a += r[i][0]*r[i+1][1] - r[i+1][0]*r[i][1]
	}
	return a / 2
}

// inRing is the even-odd point-in-polygon test.
func inRing(p [2]float64, r [][2]float64) bool {
	in := false
	for i, j := 0, len(r)-1; i < len(r); j, i = i, i+1 {
		a, b := r[i], r[j]
		if (a[1] > p[1]) != (b[1] > p[1]) && p[0] < (b[0]-a[0])*(p[1]-a[1])/(b[1]-a[1])+a[0] {
			in = !in
		}
	}
	return in
}

// Contains reports whether p is inside the polygon (inside an outer, not in a hole).
func (p Polygon) Contains(pt [2]float64) bool {
	in := false
	for _, r := range p {
		if len(r) >= 4 && inRing(pt, r) {
			in = !in // even-odd across all rings handles holes and multipart alike
		}
	}
	return in
}
