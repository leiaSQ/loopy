// Package render draws static map figures (PDF, SVG, PNG) with tdewolff/canvas.
//
// A Map is a frame of fixed paper width over a UTM extent, plus a band underneath for
// the title, legends and scale bar. Layers are drawn in map metres and may spill past
// the frame; Finish paints the margins opaque afterwards, which is cheaper and more
// robust than clipping every path.
package render

import (
	"fmt"
	"image/color"
	"image/png"
	"math"
	"os"
	"path/filepath"
	"strings"

	"github.com/tdewolff/canvas"
	"github.com/tdewolff/canvas/renderers/pdf"
	"github.com/tdewolff/canvas/renderers/rasterizer"
	"github.com/tdewolff/canvas/renderers/svg"
	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"

	"github.com/leiaSQ/loopy/internal/geo"
)

const (
	margin = 6.0  // mm around the map frame
	band   = 44.0 // mm under the frame for title and legends
)

type Map struct {
	Extent geo.BBox
	W, H   float64 // frame size, mm
	s      float64 // mm per metre
	x0, y0 float64 // the frame's bottom left corner on the page, mm
	clip   bool    // cut layers at the frame, for maps that share a page

	c     *canvas.Canvas
	ctx   *canvas.Context
	fonts *canvas.FontFamily
	bold  *canvas.FontFamily

	legendX float64 // where the next legend block goes, mm
}

// New makes a map of the given frame width (mm) over extent. The height follows from the
// extent's aspect ratio.
func New(extent geo.BBox, widthMM float64) *Map {
	ew, eh := extent.Max.X-extent.Min.X, extent.Max.Y-extent.Min.Y
	m := &Map{Extent: extent, W: widthMM, H: widthMM * eh / ew, s: widthMM / ew, x0: margin, y0: band + margin}
	m.c = canvas.New(m.W+2*margin, m.H+2*margin+band)
	m.ctx = canvas.NewContext(m.c)
	m.ctx.SetFillColor(color.White)
	m.ctx.DrawPath(0, 0, canvas.Rectangle(m.c.W, m.c.H))
	m.fonts = loadFamily("Inter", canvas.FontRegular, goregular.TTF)
	m.bold = loadFamily("Inter", canvas.FontBold, gobold.TTF)
	m.legendX = margin
	return m
}

// loadFamily prefers an installed system font and falls back to the Go fonts compiled
// into the binary, so figures render the same on a machine without Inter.
func loadFamily(name string, style canvas.FontStyle, fallback []byte) *canvas.FontFamily {
	f := canvas.NewFontFamily(name)
	if err := f.LoadSystemFont(name, style); err != nil {
		f = canvas.NewFontFamily("Go")
		f.MustLoadFont(fallback, 0, style)
	}
	return f
}

// MM converts a projected point to page millimetres.
func (m *Map) MM(p geo.XY) (float64, float64) {
	return m.x0 + (p.X-m.Extent.Min.X)*m.s, m.y0 + (p.Y-m.Extent.Min.Y)*m.s
}

// MetresToMM is the page size of a ground distance, for strokes sized in metres.
func (m *Map) MetresToMM(d float64) float64 { return d * m.s }

func (m *Map) visible(pts []geo.XY, pad float64) bool {
	bb := geo.EmptyBBox()
	for _, p := range pts {
		bb.Extend(p)
	}
	e := m.Extent.Pad(pad)
	return !(bb.Max.X < e.Min.X || bb.Min.X > e.Max.X || bb.Max.Y < e.Min.Y || bb.Min.Y > e.Max.Y)
}

func (m *Map) path(pts []geo.XY) *canvas.Path {
	p := &canvas.Path{}
	for i, q := range pts {
		x, y := m.MM(q)
		if i == 0 {
			p.MoveTo(x, y)
		} else {
			p.LineTo(x, y)
		}
	}
	return p
}

// Stroke styles a line.
type Stroke struct {
	Color  color.Color
	Width  float64   // mm
	Dashes []float64 // mm; nil = solid
	Butt   bool      // butt caps instead of round
}

// Line draws a polyline.
func (m *Map) Line(pts []geo.XY, st Stroke) {
	if len(pts) < 2 || !m.visible(pts, 100) {
		return
	}
	m.ctx.SetFillColor(canvas.Transparent)
	m.ctx.SetStrokeColor(st.Color)
	m.ctx.SetStrokeWidth(st.Width)
	if st.Butt {
		m.ctx.SetStrokeCapper(canvas.ButtCap)
	} else {
		m.ctx.SetStrokeCapper(canvas.RoundCap)
	}
	m.ctx.SetStrokeJoiner(canvas.RoundJoin)
	m.ctx.SetDashes(0, st.Dashes...)
	if m.clip {
		for _, part := range clipLine(pts, m.Extent) {
			m.ctx.DrawPath(0, 0, m.path(part))
		}
	} else {
		m.ctx.DrawPath(0, 0, m.path(pts))
	}
	m.ctx.SetDashes(0)
}

// Polygon fills rings (outer and holes) even-odd.
func (m *Map) Polygon(rings [][]geo.XY, fill color.Color, outline *Stroke) {
	p := &canvas.Path{}
	for _, r := range rings {
		if !m.visible(r, 0) {
			continue
		}
		if m.clip {
			if r = clipRing(r, m.Extent); len(r) < 3 {
				continue
			}
		}
		rp := m.path(r)
		rp.Close()
		p = p.Append(rp)
	}
	if p.Empty() {
		return
	}
	m.ctx.SetFillColor(fill)
	m.ctx.SetFillRule(canvas.EvenOdd)
	if outline != nil {
		m.ctx.SetStrokeColor(outline.Color)
		m.ctx.SetStrokeWidth(outline.Width)
	} else {
		m.ctx.SetStrokeColor(canvas.Transparent)
	}
	m.ctx.DrawPath(0, 0, p)
	m.ctx.SetStrokeColor(canvas.Transparent)
}

// Dot draws a circle of radius r mm.
func (m *Map) Dot(p geo.XY, r float64, fill, stroke color.Color, strokeW float64) {
	if !m.Extent.Pad(50).Contains(p) || m.clip && !m.Extent.Contains(p) {
		return
	}
	x, y := m.MM(p)
	m.ctx.SetFillColor(fill)
	m.ctx.SetStrokeColor(stroke)
	m.ctx.SetStrokeWidth(strokeW)
	m.ctx.DrawPath(x, y, canvas.Circle(r))
	m.ctx.SetStrokeColor(canvas.Transparent)
}

// RailColor is the station marker fill: WMATA's own dark brown-grey pylon colour.
var RailColor = color.RGBA{0x3d, 0x37, 0x33, 0xff}

// RailMarker draws a Metrorail station as a rounded square with a white "M".
func (m *Map) RailMarker(p geo.XY) {
	x, y := m.MM(p)
	const r = 1.9
	m.ctx.SetFillColor(RailColor)
	m.ctx.SetStrokeColor(color.White)
	m.ctx.SetStrokeWidth(0.4)
	m.ctx.DrawPath(x-r, y-r, canvas.RoundedRectangle(2*r, 2*r, 0.5))
	m.ctx.SetStrokeColor(canvas.Transparent)
	m.ctx.DrawText(x, y-1.05, canvas.NewTextLine(m.bold.Face(7, color.White), "M", canvas.Center))
}

// Label writes text at a map point, offset (dx, dy) mm, with a white halo so it reads
// over any layer.
func (m *Map) Label(p geo.XY, dx, dy float64, text string, sizePt float64, bold bool) {
	if !m.Extent.Contains(p) {
		return
	}
	x, y := m.MM(p)
	fam := m.fonts
	if bold {
		fam = m.bold
	}
	halo := fam.Face(sizePt, color.White)
	face := fam.Face(sizePt, color.RGBA{0x22, 0x22, 0x22, 0xff})
	for _, o := range [][2]float64{{-.25, 0}, {.25, 0}, {0, -.25}, {0, .25}, {-.18, -.18}, {.18, .18}, {-.18, .18}, {.18, -.18}} {
		m.ctx.DrawText(x+dx+o[0], y+dy+o[1], canvas.NewTextLine(halo, text, canvas.Left))
	}
	m.ctx.DrawText(x+dx, y+dy, canvas.NewTextLine(face, text, canvas.Left))
}

// Finish paints the margins, frame, title, subtitle, scale bar and north arrow. Call it
// after the map layers and before the legend methods, which draw into the band it clears.
func (m *Map) Finish(title, subtitle string) {
	white := color.White
	m.ctx.SetStrokeColor(canvas.Transparent)
	m.ctx.SetFillColor(white)
	cw, ch := m.c.W, m.c.H
	m.ctx.DrawPath(0, 0, canvas.Rectangle(cw, band+margin))    // bottom band
	m.ctx.DrawPath(0, ch-margin, canvas.Rectangle(cw, margin)) // top
	m.ctx.DrawPath(0, 0, canvas.Rectangle(margin, ch))         // left
	m.ctx.DrawPath(cw-margin, 0, canvas.Rectangle(margin, ch)) // right
	m.ctx.SetFillColor(canvas.Transparent)
	m.ctx.SetStrokeColor(color.RGBA{0x55, 0x55, 0x55, 0xff})
	m.ctx.SetStrokeWidth(0.3)
	m.ctx.DrawPath(margin, band+margin, canvas.Rectangle(m.W, m.H))
	m.titles(title, subtitle, m.W)
	m.scaleBar()
	m.northArrow()
}

// titles writes the title and subtitle at the top of the band, width mm wide.
func (m *Map) titles(title, subtitle string, width float64) {
	ink := color.RGBA{0x1a, 0x1a, 0x1a, 0xff}
	m.ctx.DrawText(margin, band-1, canvas.NewTextLine(m.bold.Face(12, ink), title, canvas.Left))
	// The subtitle wraps to the frame width, at most two lines; the legends start below.
	sub := m.fonts.Face(7.5, color.RGBA{0x55, 0x55, 0x55, 0xff})
	var lines []string
	for _, w := range strings.Fields(subtitle) {
		if n := len(lines); n > 0 && canvas.NewTextLine(sub, lines[n-1]+" "+w, canvas.Left).Bounds().W() <= width {
			lines[n-1] += " " + w
		} else {
			lines = append(lines, w)
		}
	}
	for i, l := range lines[:min(len(lines), 2)] {
		m.ctx.DrawText(margin, band-6.5-float64(i)*3.4, canvas.NewTextLine(sub, l, canvas.Left))
	}
}

// scaleBar draws a bar of a round length about a fifth of the frame wide, bottom right
// inside the frame.
func (m *Map) scaleBar() {
	ground := (m.Extent.Max.X - m.Extent.Min.X) / 5
	step := math.Pow(10, math.Floor(math.Log10(ground)))
	for _, k := range []float64{5, 2, 1} {
		if k*step <= ground {
			ground = k * step
			break
		}
	}
	w := ground * m.s
	x0, y0 := m.x0+m.W-w-4, m.y0+4
	m.ctx.SetStrokeColor(canvas.Transparent)
	m.ctx.SetFillColor(color.RGBA{0xff, 0xff, 0xff, 0xd0})
	m.ctx.DrawPath(x0-2, y0-2, canvas.Rectangle(w+4, 7))
	for i := range 4 {
		c := color.Color(color.Black)
		if i%2 == 1 {
			c = color.White
		}
		m.ctx.SetFillColor(c)
		m.ctx.SetStrokeColor(color.Black)
		m.ctx.SetStrokeWidth(0.2)
		m.ctx.DrawPath(x0+float64(i)*w/4, y0, canvas.Rectangle(w/4, 1.2))
	}
	label := fmt.Sprintf("%g m", ground)
	if ground >= 1000 {
		label = fmt.Sprintf("%g km", ground/1000)
	}
	m.ctx.DrawText(x0+w/2, y0+2, canvas.NewTextLine(m.fonts.Face(6.5, color.Black), label, canvas.Center))
}

// northArrow: UTM grid north, which in zone 18 near DC is within 1.4° of true north.
func (m *Map) northArrow() {
	x, y := m.x0+m.W-6, m.y0+m.H-12
	p := &canvas.Path{}
	p.MoveTo(0, 8)
	p.LineTo(2.4, 0)
	p.LineTo(0, 2)
	p.LineTo(-2.4, 0)
	p.Close()
	m.ctx.SetFillColor(color.RGBA{0x22, 0x22, 0x22, 0xff})
	m.ctx.SetStrokeColor(color.White)
	m.ctx.SetStrokeWidth(0.4)
	m.ctx.DrawPath(x, y, p)
	m.ctx.DrawText(x, y+9, canvas.NewTextLine(m.bold.Face(7, color.Black), "N", canvas.Center))
}

// RampLegend draws a horizontal continuous colour ramp with tick labels.
func (m *Map) RampLegend(title string, cm Colormap, lo, hi float64, ticks []float64, unit string) {
	x, y, w := m.legendX, band-21, 60.0
	m.legendTitle(x, y+6, title)
	const n = 60
	m.ctx.SetStrokeColor(canvas.Transparent)
	for i := range n {
		t := (float64(i) + 0.5) / n
		m.ctx.SetFillColor(cm.At(t))
		m.ctx.DrawPath(x+float64(i)*w/n, y, canvas.Rectangle(w/n+0.05, 3))
	}
	face := m.fonts.Face(6.5, color.Black)
	for _, tk := range ticks {
		tx := x + (tk-lo)/(hi-lo)*w
		m.ctx.DrawText(tx, y-3, canvas.NewTextLine(face, fmt.Sprintf("%g", tk), canvas.Center))
	}
	m.ctx.DrawText(x+w+2, y+0.6, canvas.NewTextLine(face, unit, canvas.Left))
	m.legendX += w + 22
}

// SizeKey is one circle of a SizeLegend, R mm in radius.
type SizeKey struct {
	R     float64
	Label string
	Fill  color.Color
}

// SizeLegend draws a row of labelled circles with a line of small print (the source)
// below. under puts it in the space beneath a RampLegend already drawn at the left of
// the band.
func (m *Map) SizeLegend(title string, keys []SizeKey, note string, under bool) {
	x, y := m.legendX, band-15
	if under {
		x, y = margin, band-29
	}
	t := canvas.NewTextLine(m.bold.Face(7, color.Black), title, canvas.Left)
	m.ctx.DrawText(x, y, t)
	face := m.fonts.Face(6.5, color.Black)
	cx := x
	for _, k := range keys {
		r := k.R
		m.ctx.SetFillColor(k.Fill)
		m.ctx.SetStrokeColor(color.RGBA{0x22, 0x22, 0x22, 0xff})
		m.ctx.SetStrokeWidth(0.25)
		m.ctx.DrawPath(cx+r, y-4.6, canvas.Circle(r))
		m.ctx.SetStrokeColor(canvas.Transparent)
		l := canvas.NewTextLine(face, k.Label, canvas.Left)
		m.ctx.DrawText(cx+2*r+1, y-5.4, l)
		cx += 2*r + 1 + l.Bounds().W() + 4
	}
	n := canvas.NewTextLine(m.fonts.Face(5.5, color.RGBA{0x66, 0x66, 0x66, 0xff}), note, canvas.Left)
	m.ctx.DrawText(x, y-10.4, n)
	if !under {
		m.legendX = max(cx, x+t.Bounds().W(), x+n.Bounds().W()) + 8
	}
}

// Stamp writes a warning across the top left of the map frame, for figures that must not
// be mistaken for real results. Call it after Finish.
func (m *Map) Stamp(text string) {
	t := canvas.NewTextLine(m.bold.Face(16, color.RGBA{0xc0, 0x10, 0x10, 0xff}), text, canvas.Left)
	x, y := margin+4, band+margin+m.H-10
	m.ctx.SetFillColor(color.White)
	m.ctx.SetStrokeColor(color.RGBA{0xc0, 0x10, 0x10, 0xff})
	m.ctx.SetStrokeWidth(0.6)
	m.ctx.DrawPath(x-2, y-2.4, canvas.Rectangle(t.Bounds().W()+4, 8.4))
	m.ctx.SetStrokeColor(canvas.Transparent)
	m.ctx.DrawText(x, y, t)
}

// Swatch is one entry of a categorical legend.
type Swatch struct {
	Label  string
	Fill   color.Color // nil for a line swatch
	Stroke *Stroke
}

// SwatchLegend draws a column of labelled swatches.
func (m *Map) SwatchLegend(title string, items []Swatch) {
	x, y := m.legendX, band-15
	m.legendTitle(x, y, title)
	face := m.fonts.Face(6.5, color.Black)
	widest := canvas.NewTextLine(m.bold.Face(7, color.Black), title, canvas.Left).Bounds().W() - 6.5
	for i, it := range items {
		yy := y - 4.2 - float64(i)*3.4
		switch {
		case it.Fill != nil && it.Stroke != nil: // an outlined area
			m.ctx.SetFillColor(it.Fill)
			m.ctx.SetStrokeColor(it.Stroke.Color)
			m.ctx.SetStrokeWidth(it.Stroke.Width)
			m.ctx.DrawPath(x, yy, canvas.Rectangle(5, 2.6))
		case it.Fill != nil:
			m.ctx.SetFillColor(it.Fill)
			m.ctx.SetStrokeColor(color.RGBA{0x88, 0x88, 0x88, 0xff})
			m.ctx.SetStrokeWidth(0.15)
			m.ctx.DrawPath(x, yy, canvas.Rectangle(5, 2.6))
		case it.Stroke != nil:
			m.ctx.SetFillColor(canvas.Transparent)
			m.ctx.SetStrokeColor(it.Stroke.Color)
			m.ctx.SetStrokeWidth(math.Min(it.Stroke.Width, 2.4))
			m.ctx.SetStrokeCapper(canvas.ButtCap)
			m.ctx.SetDashes(0, it.Stroke.Dashes...)
			p := &canvas.Path{}
			p.MoveTo(0, 1.3)
			p.LineTo(5, 1.3)
			m.ctx.DrawPath(x, yy, p)
			m.ctx.SetDashes(0)
		}
		m.ctx.SetStrokeColor(canvas.Transparent)
		t := canvas.NewTextLine(face, it.Label, canvas.Left)
		m.ctx.DrawText(x+6.5, yy+0.4, t)
		widest = math.Max(widest, t.Bounds().W())
	}
	m.legendX += 6.5 + widest + 10
}

// Note writes a line of small print at the bottom right of the band (sources, caveats).
func (m *Map) Note(lines ...string) {
	face := m.fonts.Face(5.5, color.RGBA{0x66, 0x66, 0x66, 0xff})
	for i, l := range lines {
		m.ctx.DrawText(m.c.W-margin, 3+float64(len(lines)-1-i)*2.6, canvas.NewTextLine(face, l, canvas.Right))
	}
}

func (m *Map) legendTitle(x, y float64, s string) {
	m.ctx.DrawText(x, y, canvas.NewTextLine(m.bold.Face(7, color.Black), s, canvas.Left))
}

// Write renders to path; the format follows the extension (.pdf, .svg, .png). The
// format packages are used directly rather than through canvas/renderers, which would
// link in go-chart and gonum/plot backends loopy never uses.
func (m *Map) Write(path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	switch ext := strings.ToLower(filepath.Ext(path)); ext {
	case ".pdf":
		r := pdf.New(f, m.c.W, m.c.H, nil)
		m.c.RenderTo(r)
		err = r.Close()
	case ".svg":
		r := svg.New(f, m.c.W, m.c.H, nil)
		m.c.RenderTo(r)
		err = r.Close()
	case ".png":
		err = png.Encode(f, rasterizer.Draw(m.c, canvas.DPMM(8), canvas.DefaultColorSpace))
	default:
		err = fmt.Errorf("%s: unknown format %q (want .pdf, .svg or .png)", path, ext)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	return err
}
