// Package geo holds the projection and the linear-referencing primitives every other
// package measures with.
//
// Everything analytical happens in UTM zone 18N (EPSG:32618), in metres. The whole WMATA
// service area sits inside zone 18 (lon -78..-72), so one planar frame covers it with a
// scale error under 0.04%, and distances, bins and walk thresholds can be plain Euclidean
// arithmetic instead of geodesics. Lon/lat survives only at the edges: input feeds and
// GeoJSON export.
package geo

import "math"

// WGS84 ellipsoid and the UTM zone 18 constants.
const (
	wgsA  = 6378137.0
	wgsF  = 1 / 298.257223563
	utmK0 = 0.9996
	utmE0 = 500000.0
	lon0  = -75.0 * math.Pi / 180 // zone 18 central meridian
)

var (
	e2  = wgsF * (2 - wgsF)
	ep2 = e2 / (1 - e2)
	e4  = e2 * e2
	e6  = e4 * e2
	// e1 for the inverse footpoint-latitude series.
	e1 = (1 - math.Sqrt(1-e2)) / (1 + math.Sqrt(1-e2))
)

// XY is a projected point in UTM 18N metres.
type XY struct{ X, Y float64 }

// ToUTM projects WGS84 lon/lat (degrees) to UTM 18N. Snyder's series (USGS PP 1395,
// eqs. 8-9..8-15) is accurate to well under a millimetre within a zone, which is far
// below GPS noise; it is used instead of a PROJ binding to keep the build cgo-free.
func ToUTM(lon, lat float64) XY {
	phi := lat * math.Pi / 180
	lam := lon * math.Pi / 180
	sin, cos, tan := math.Sin(phi), math.Cos(phi), math.Tan(phi)

	n := wgsA / math.Sqrt(1-e2*sin*sin)
	t := tan * tan
	c := ep2 * cos * cos
	a := (lam - lon0) * cos
	m := meridianArc(phi)

	a2 := a * a
	x := utmK0 * n * (a + (1-t+c)*a*a2/6 + (5-18*t+t*t+72*c-58*ep2)*a*a2*a2/120)
	y := utmK0 * (m + n*tan*(a2/2+(5-t+9*c+4*c*c)*a2*a2/24+(61-58*t+t*t+600*c-330*ep2)*a2*a2*a2/720))
	return XY{X: x + utmE0, Y: y}
}

// FromUTM is the inverse of ToUTM: UTM 18N metres to lon/lat degrees.
func FromUTM(p XY) (lon, lat float64) {
	x := p.X - utmE0
	mu := p.Y / utmK0 / (wgsA * (1 - e2/4 - 3*e4/64 - 5*e6/256))
	phi1 := mu + (3*e1/2-27*e1*e1*e1/32)*math.Sin(2*mu) +
		(21*e1*e1/16-55*e1*e1*e1*e1/32)*math.Sin(4*mu) +
		(151*e1*e1*e1/96)*math.Sin(6*mu) +
		(1097*e1*e1*e1*e1/512)*math.Sin(8*mu)

	sin, cos, tan := math.Sin(phi1), math.Cos(phi1), math.Tan(phi1)
	c1 := ep2 * cos * cos
	t1 := tan * tan
	n1 := wgsA / math.Sqrt(1-e2*sin*sin)
	r1 := wgsA * (1 - e2) / math.Pow(1-e2*sin*sin, 1.5)
	d := x / (n1 * utmK0)
	d2 := d * d

	phi := phi1 - (n1*tan/r1)*(d2/2-
		(5+3*t1+10*c1-4*c1*c1-9*ep2)*d2*d2/24+
		(61+90*t1+298*c1+45*t1*t1-252*ep2-3*c1*c1)*d2*d2*d2/720)
	lam := lon0 + (d-(1+2*t1+c1)*d*d2/6+
		(5-2*c1+28*t1-3*c1*c1+8*ep2+24*t1*t1)*d*d2*d2/120)/cos
	return lam * 180 / math.Pi, phi * 180 / math.Pi
}

func meridianArc(phi float64) float64 {
	return wgsA * ((1-e2/4-3*e4/64-5*e6/256)*phi -
		(3*e2/8+3*e4/32+45*e6/1024)*math.Sin(2*phi) +
		(15*e4/256+45*e6/1024)*math.Sin(4*phi) -
		(35*e6/3072)*math.Sin(6*phi))
}

// Dist is the planar distance between two projected points.
func Dist(a, b XY) float64 { return math.Hypot(b.X-a.X, b.Y-a.Y) }

// BBox is an axis-aligned box in whatever frame its points are in.
type BBox struct{ Min, Max XY }

// EmptyBBox returns a box that any Extend makes valid.
func EmptyBBox() BBox {
	return BBox{Min: XY{math.Inf(1), math.Inf(1)}, Max: XY{math.Inf(-1), math.Inf(-1)}}
}

func (b *BBox) Extend(p XY) {
	b.Min.X, b.Min.Y = math.Min(b.Min.X, p.X), math.Min(b.Min.Y, p.Y)
	b.Max.X, b.Max.Y = math.Max(b.Max.X, p.X), math.Max(b.Max.Y, p.Y)
}

func (b BBox) Contains(p XY) bool {
	return p.X >= b.Min.X && p.X <= b.Max.X && p.Y >= b.Min.Y && p.Y <= b.Max.Y
}

// Pad grows the box by m on every side.
func (b BBox) Pad(m float64) BBox {
	return BBox{Min: XY{b.Min.X - m, b.Min.Y - m}, Max: XY{b.Max.X + m, b.Max.Y + m}}
}

func (b BBox) Empty() bool { return b.Min.X > b.Max.X || b.Min.Y > b.Max.Y }
