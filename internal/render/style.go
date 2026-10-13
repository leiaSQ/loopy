package render

import (
	"image/color"
	"math"
)

// Colormap is a piecewise-linear ramp over [0, 1].
type Colormap []color.RGBA

func (c Colormap) At(t float64) color.RGBA {
	if math.IsNaN(t) {
		return color.RGBA{0xbb, 0xbb, 0xbb, 0xff}
	}
	t = math.Max(0, math.Min(1, t))
	f := t * float64(len(c)-1)
	i := min(int(f), len(c)-2)
	u := f - float64(i)
	a, b := c[i], c[i+1]
	mix := func(x, y uint8) uint8 { return uint8(math.Round(float64(x) + u*(float64(y)-float64(x)))) }
	return color.RGBA{mix(a.R, b.R), mix(a.G, b.G), mix(a.B, b.B), 0xff}
}

func hex(s string) color.RGBA {
	var r, g, b uint8
	for i, p := range []*uint8{&r, &g, &b} {
		v := 0
		for _, ch := range s[2*i : 2*i+2] {
			v *= 16
			switch {
			case ch >= '0' && ch <= '9':
				v += int(ch - '0')
			case ch >= 'a' && ch <= 'f':
				v += int(ch-'a') + 10
			case ch >= 'A' && ch <= 'F':
				v += int(ch-'A') + 10
			}
		}
		*p = uint8(v)
	}
	return color.RGBA{r, g, b, 0xff}
}

// Hex parses "rrggbb" (a GTFS route_color).
func Hex(s string) (color.RGBA, bool) {
	if len(s) != 6 {
		return color.RGBA{}, false
	}
	return hex(s), true
}

// SpeedRamp is ColorBrewer RdYlBu (11-class), slow red to fast blue. It is
// colourblind-safe, which red-to-green speed maps are not.
var SpeedRamp = Colormap{
	hex("a50026"), hex("d73027"), hex("f46d43"), hex("fdae61"), hex("fee090"),
	hex("ffffbf"), hex("e0f3f8"), hex("abd9e9"), hex("74add1"), hex("4575b4"), hex("313695"),
}

// Density classes: residents + jobs per km², ColorBrewer Purples. Fixed breaks so two
// figures of different areas are comparable.
var (
	DensityBreaks = []float64{2500, 5000, 10000, 20000, 40000}
	DensityFills  = []color.RGBA{hex("f2f0f7"), hex("dadaeb"), hex("bcbddc"), hex("9e9ac8"), hex("807dba"), hex("6a51a3")}
)

func DensityFill(d float64) color.RGBA {
	for i, b := range DensityBreaks {
		if d < b {
			return DensityFills[i]
		}
	}
	return DensityFills[len(DensityFills)-1]
}

// Alpha returns c with alpha a (0..1), premultiplied as image/color expects.
func Alpha(c color.RGBA, a float64) color.RGBA {
	return color.RGBA{uint8(float64(c.R) * a), uint8(float64(c.G) * a), uint8(float64(c.B) * a), uint8(255 * a)}
}

// Road styling by OSM class: width in mm at the default figure scale, and grey level.
type RoadStyle struct {
	Width float64
	Color color.RGBA
}

var roadStyles = map[string]RoadStyle{
	"motorway": {0.9, hex("b9b9b9")}, "trunk": {0.8, hex("c4c4c4")}, "primary": {0.7, hex("cccccc")},
	"secondary": {0.55, hex("d2d2d2")}, "tertiary": {0.45, hex("d8d8d8")},
	"motorway_link": {0.4, hex("c4c4c4")}, "trunk_link": {0.35, hex("cccccc")}, "primary_link": {0.35, hex("d2d2d2")},
	"secondary_link": {0.3, hex("d8d8d8")}, "tertiary_link": {0.3, hex("dddddd")},
	"unclassified": {0.3, hex("dedede")}, "residential": {0.3, hex("e0e0e0")}, "living_street": {0.25, hex("e3e3e3")},
	"service": {0.15, hex("e8e8e8")},
}

// Road returns the style for a road class, scaled by k, and false for classes not drawn.
func Road(class string, k float64) (RoadStyle, bool) {
	s, ok := roadStyles[class]
	s.Width *= k
	return s, ok
}

// Major reports whether a class is tertiary or above (labelled, and used for bypasses).
func Major(class string) bool {
	switch class {
	case "motorway", "trunk", "primary", "secondary", "tertiary",
		"motorway_link", "trunk_link", "primary_link", "secondary_link", "tertiary_link":
		return true
	}
	return false
}
