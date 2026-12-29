package render

import (
	"image/color"
	"math"

	"github.com/tdewolff/canvas"

	"github.com/leiaSQ/loopy/internal/geo"
)

const (
	panelGap  = 4.0  // mm between panels
	panelHead = 14.5 // mm above them for headings
)

// Panels makes n maps of one extent side by side on a page widthMM wide inside its
// margins. They share the band below: use the first one's legends, Note and Write, and
// finish them all with FinishPanels.
func Panels(extent geo.BBox, widthMM float64, n int) []*Map {
	first := New(extent, (widthMM-panelGap*float64(n-1))/float64(n))
	first.c = canvas.New(widthMM+2*margin, first.H+2*margin+band+panelHead)
	first.ctx = canvas.NewContext(first.c)
	first.ctx.SetFillColor(color.White)
	first.ctx.DrawPath(0, 0, canvas.Rectangle(first.c.W, first.c.H))
	first.clip = true
	out := []*Map{first}
	for i := 1; i < n; i++ {
		m := *first
		m.x0 += float64(i) * (m.W + panelGap)
		out = append(out, &m)
	}
	return out
}

// Heading is what stands over a panel: a bold line, and plain ones under it.
type Heading struct {
	Title string
	Lines []string
}

// FinishPanels frames the panels and writes their headings and the figure's title.
func FinishPanels(ms []*Map, title, subtitle string, heads []Heading) {
	ink := color.RGBA{0x1a, 0x1a, 0x1a, 0xff}
	for i, m := range ms {
		m.frame(0.3)
		y := m.y0 + m.H + panelHead - 3.5
		m.ctx.DrawText(m.x0, y, canvas.NewTextLine(m.bold.Face(8.5, ink), heads[i].Title, canvas.Left))
		for k, l := range heads[i].Lines {
			m.ctx.DrawText(m.x0, y-4-3.3*float64(k), canvas.NewTextLine(m.fonts.Face(7, ink), l, canvas.Left))
		}
	}
	m := ms[0]
	m.titles(title, subtitle, m.c.W-2*margin)
	m.scaleBar()
	m.northArrow()
}

func (m *Map) frame(w float64) {
	m.ctx.SetFillColor(canvas.Transparent)
	m.ctx.SetStrokeColor(color.RGBA{0x55, 0x55, 0x55, 0xff})
	m.ctx.SetStrokeWidth(w)
	m.ctx.DrawPath(m.x0, m.y0, canvas.Rectangle(m.W, m.H))
	m.ctx.SetStrokeColor(canvas.Transparent)
}

// Inset is a map of another extent, widthMM wide, in a corner of this one: left or
// right, top or bottom. Draw its layers, then call Close.
func (m *Map) Inset(extent geo.BBox, widthMM float64, right, top bool) *Map {
	in := *m
	in.Extent, in.clip = extent, true
	in.s = widthMM / (extent.Max.X - extent.Min.X)
	in.W, in.H = widthMM, in.s*(extent.Max.Y-extent.Min.Y)
	in.x0, in.y0 = m.x0+1.2, m.y0+1.2
	if right {
		in.x0 = m.x0 + m.W - in.W - 1.2
	}
	if top {
		in.y0 = m.y0 + m.H - in.H - 1.2
	}
	in.ctx.SetFillColor(color.White)
	in.ctx.SetStrokeColor(color.White)
	in.ctx.SetStrokeWidth(1.4)
	in.ctx.DrawPath(in.x0, in.y0, canvas.Rectangle(in.W, in.H))
	in.ctx.SetStrokeColor(canvas.Transparent)
	return &in
}

// Close frames an inset.
func (m *Map) Close() { m.frame(0.35) }

// Box outlines an extent, for showing where an inset is.
func (m *Map) Box(b geo.BBox) {
	m.Line([]geo.XY{b.Min, {X: b.Max.X, Y: b.Min.Y}, b.Max, {X: b.Min.X, Y: b.Max.Y}, b.Min},
		Stroke{Color: color.RGBA{0x22, 0x22, 0x22, 0xff}, Width: 0.3})
}

// PinColor is a map pin's fill.
var PinColor = color.RGBA{0xc2, 0x18, 0x5b, 0xff}

// Pin drops a map pin of height h mm with its point at p.
func (m *Map) Pin(p geo.XY, h float64) {
	if !m.Extent.Contains(p) {
		return
	}
	x, y := m.MM(p)
	r := h * 0.32
	cy := h - r
	path := &canvas.Path{}
	path.MoveTo(0, 0)
	const from, to = -0.2 * math.Pi, 1.2 * math.Pi // round the head, right side to left
	for i := range 25 {
		a := from + (to-from)*float64(i)/24
		path.LineTo(r*math.Cos(a), cy+r*math.Sin(a))
	}
	path.Close()
	m.ctx.SetFillColor(PinColor)
	m.ctx.SetStrokeColor(color.White)
	m.ctx.SetStrokeWidth(0.3)
	m.ctx.DrawPath(x, y, path)
	m.ctx.SetFillColor(color.White)
	m.ctx.SetStrokeColor(canvas.Transparent)
	m.ctx.DrawPath(x, y+cy, canvas.Circle(r*0.42))
}

// clipLine is the parts of a line inside b.
func clipLine(pts []geo.XY, b geo.BBox) [][]geo.XY {
	var out [][]geo.XY
	var cur []geo.XY
	flush := func() {
		if len(cur) > 1 {
			out = append(out, cur)
		}
		cur = nil
	}
	for i := 0; i+1 < len(pts); i++ {
		p, q := pts[i], pts[i+1]
		dx, dy := q.X-p.X, q.Y-p.Y
		t0, t1 := 0.0, 1.0
		for _, e := range [][2]float64{{-dx, p.X - b.Min.X}, {dx, b.Max.X - p.X}, {-dy, p.Y - b.Min.Y}, {dy, b.Max.Y - p.Y}} {
			switch {
			case e[0] == 0:
				if e[1] < 0 {
					t0 = 2
				}
			case e[0] < 0:
				t0 = math.Max(t0, e[1]/e[0])
			default:
				t1 = math.Min(t1, e[1]/e[0])
			}
		}
		if t0 > t1 {
			flush()
			continue
		}
		if t0 > 0 || cur == nil {
			flush()
			cur = []geo.XY{{X: p.X + t0*dx, Y: p.Y + t0*dy}}
		}
		cur = append(cur, geo.XY{X: p.X + t1*dx, Y: p.Y + t1*dy})
		if t1 < 1 {
			flush()
		}
	}
	flush()
	return out
}

// clipRing is a ring cut to b. Where it leaves and comes back it runs along the edge.
func clipRing(r []geo.XY, b geo.BBox) []geo.XY {
	for side := range 4 {
		in := func(p geo.XY) float64 { // how far inside
			return [4]float64{p.X - b.Min.X, b.Max.X - p.X, p.Y - b.Min.Y, b.Max.Y - p.Y}[side]
		}
		var out []geo.XY
		for i := range r {
			p, q := r[i], r[(i+1)%len(r)]
			a, c := in(p), in(q)
			if a >= 0 {
				out = append(out, p)
			}
			if (a >= 0) != (c >= 0) {
				t := a / (a - c)
				out = append(out, geo.XY{X: p.X + t*(q.X-p.X), Y: p.Y + t*(q.Y-p.Y)})
			}
		}
		if r = out; len(r) == 0 {
			return nil
		}
	}
	return r
}

// Clip is rings cut to a box.
func Clip(rings [][]geo.XY, b geo.BBox) (out [][]geo.XY) {
	for _, r := range rings {
		if c := clipRing(r, b); len(c) > 2 {
			out = append(out, c)
		}
	}
	return out
}
