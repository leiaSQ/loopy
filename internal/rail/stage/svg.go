package stage

import (
	"fmt"
	"html"
	"math"
	"strings"
)

// Chart draws a schedule as a timeline: years across, one row per team, a box per
// project in its service's colour (hatched pale while designed, solid while built,
// striped where construction stood still for money). Bands mark the capital cycles.
// The SVG styles its text with CSS variables (--ink, --muted, --surface, --band), so a
// page can theme it; a standalone file falls back to its own light and dark values.
type Chart struct {
	ID       string // prefixes pattern IDs, unique within a page
	Title    string
	Subtitle string
}

const (
	chartW   = 1000.0
	chartL   = 64.0
	chartR   = 16.0
	rowH     = 56.0
	boxH     = 30.0
	chartTop = 52.0
)

func (pl *Planner) SVG(p Plan, c Chart) string {
	P := pl.P
	teams := max(P.Teams, 1)
	H := pl.ChartHeight()
	years := float64(P.Years)
	x := func(t float64) float64 { return chartL + math.Min(math.Max(t, 0), years)/years*(chartW-chartL-chartR) }
	var b strings.Builder
	f := func(format string, a ...any) { fmt.Fprintf(&b, format, a...) }
	id := c.ID
	f(`<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" class="loopy-chart" role="img" aria-label="%s">`, chartW, H, html.EscapeString(c.Title))
	// Plain colours, so any SVG viewer draws them; a page restyles the classes.
	f(`<style>.loopy-chart{font-family:system-ui,-apple-system,"Segoe UI",sans-serif}`)
	f(`.loopy-chart .ink{fill:#1d1d1f}.loopy-chart .muted{fill:#5f6368}.loopy-chart .band{fill:#000;fill-opacity:.045}`)
	f(`.loopy-chart .rule{stroke:#5f6368;stroke-opacity:.5}.loopy-chart .edge{stroke:#1d1d1f;stroke-opacity:.35}`)
	f(`.loopy-chart .halo{paint-order:stroke;stroke:#fff;stroke-width:3px;stroke-linejoin:round}`)
	f(`@media (prefers-color-scheme:dark){.loopy-chart .ink{fill:#ececef}.loopy-chart .muted{fill:#a0a4ab}.loopy-chart .band{fill:#fff;fill-opacity:.06}`)
	f(`.loopy-chart .halo{stroke:#17181b}.loopy-chart .edge{stroke:#ececef}}</style>`)
	f(`<defs><pattern id="%s-hatch" width="6" height="6" patternUnits="userSpaceOnUse" patternTransform="rotate(45)"><line x1="0" y1="0" x2="0" y2="6" stroke="#000" stroke-opacity=".18" stroke-width="2"/></pattern>`, id)
	f(`<pattern id="%s-pause" width="7" height="7" patternUnits="userSpaceOnUse" patternTransform="rotate(-45)"><rect width="7" height="7" fill="#fff" fill-opacity=".35"/><line x1="0" y1="0" x2="0" y2="7" stroke="#fff" stroke-width="3"/></pattern></defs>`, id)
	f(`<text x="0" y="17" class="ink" font-size="15" font-weight="600">%s</text>`, html.EscapeString(c.Title))
	f(`<text x="0" y="36" class="muted" font-size="12">%s</text>`, html.EscapeString(c.Subtitle))

	// Capital cycles as alternate bands, labelled with the fiscal year they start.
	cycle, label := 5.0, "%d"
	if P.Budget != nil {
		cycle, label = P.Budget.CycleYears, "FY%d"
	}
	axisY := chartTop + float64(teams)*rowH
	for k := 0; float64(k)*cycle < years; k++ {
		t0, t1 := float64(k)*cycle, math.Min(float64(k+1)*cycle, years)
		if k%2 == 0 {
			f(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.1f" class="band"/>`, x(t0), chartTop, x(t1)-x(t0), axisY-chartTop)
		}
		f(`<line x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f" class="rule"/>`, x(t0), x(t0), axisY, axisY+6)
		yr := P.StartYear + int(math.Round(t0))
		f(`<text x="%.1f" y="%.1f" class="muted" font-size="11" text-anchor="middle">%s</text>`, x(t0), axisY+19, fmt.Sprintf(label, yr))
	}
	for k := 0; k <= P.Years; k++ {
		f(`<line x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f" class="rule" stroke-opacity=".25"/>`, x(float64(k)), x(float64(k)), axisY, axisY+3)
	}
	f(`<line x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f" class="rule"/>`, chartL, chartW-chartR, axisY, axisY)
	if last := math.Floor((years-1e-9)/cycle) * cycle; x(years)-x(last) > 48 {
		f(`<text x="%.1f" y="%.1f" class="muted" font-size="11" text-anchor="end">%d</text>`, chartW-chartR, axisY+19, P.StartYear+P.Years)
	}
	for k := range teams {
		f(`<text x="0" y="%.1f" class="ink" font-size="12" font-weight="600">Team %c</text>`, chartTop+float64(k)*rowH+rowH/2-2, 'A'+k)
	}

	var labels strings.Builder // drawn after every box, so no box covers them
	for i, s := range p.Steps {
		if s.Team < 0 || math.IsInf(s.DesignStart, 1) {
			continue
		}
		top := chartTop + float64(s.Team)*rowH + 6
		col := pl.Projects[s.Index].Color
		if col == "" {
			col = "#888"
		}
		end := math.Min(s.Open, years)
		tip := pl.tooltip(s)
		f(`<g><title>%s</title>`, html.EscapeString(tip))
		if de := math.Min(s.DesignEnd, years); de > s.DesignStart {
			f(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.0f" fill="%s" fill-opacity=".3"/>`, x(s.DesignStart), top, x(de)-x(s.DesignStart), boxH, col)
			f(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.0f" fill="url(#%s-hatch)"/>`, x(s.DesignStart), top, x(de)-x(s.DesignStart), boxH, id)
		}
		if !math.IsInf(s.BuildStart, 1) && s.BuildStart > s.DesignEnd+1e-6 {
			// Designed, waiting for the track crew or a prerequisite.
			f(`<line x1="%.1f" x2="%.1f" y1="%.1f" y2="%.1f" stroke="%s" stroke-width="2" stroke-dasharray="3 3"/>`, x(s.DesignEnd), x(s.BuildStart), top+boxH/2, top+boxH/2, col)
		}
		if !math.IsInf(s.BuildStart, 1) && s.BuildStart < years {
			w := math.Max(x(end)-x(s.BuildStart), 1.5)
			f(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.0f" fill="%s" class="edge" stroke-width=".8"/>`, x(s.BuildStart), top, w, boxH, col)
			for _, sp := range s.Paused {
				if sp.From < years {
					f(`<rect x="%.1f" y="%.1f" width="%.1f" height="%.0f" fill="url(#%s-pause)"/>`, x(sp.From), top, x(math.Min(sp.To, years))-x(sp.From), boxH, id)
				}
			}
		}
		// Name across the whole box, clipped to it; the open year under its end.
		x0, x1 := x(s.DesignStart), x(end)
		if math.IsInf(s.BuildStart, 1) {
			x1 = x(math.Min(s.DesignEnd, years))
		}
		f(`<clipPath id="%s-c%d"><rect x="%.1f" y="%.1f" width="%.1f" height="%.0f"/></clipPath>`, id, i, x0, top, math.Max(x1-x0, 0), boxH)
		fmt.Fprintf(&labels, `<text x="%.1f" y="%.1f" class="ink halo" font-size="11" clip-path="url(#%s-c%d)">%s</text>`, x0+3, top+boxH/2+4, id, i, html.EscapeString(s.Project))
		if s.Open < years {
			fmt.Fprintf(&labels, `<text x="%.1f" y="%.1f" class="muted" font-size="10" text-anchor="end">%d</text>`, x(s.Open), top+boxH+11, P.StartYear+int(math.Ceil(s.Open-1e-6)))
		} // a box cut off at the right edge opens after the horizon
		f(`</g>`)
	}
	b.WriteString(labels.String())
	f(`</svg>`)
	return b.String()
}

func (pl *Planner) tooltip(s Step) string {
	y := func(t float64) string {
		if math.IsInf(t, 1) || t > float64(pl.P.Years) {
			return fmt.Sprintf("after %d", pl.P.StartYear+pl.P.Years)
		}
		return fmt.Sprintf("%.1f", float64(pl.P.StartYear)+t)
	}
	out := fmt.Sprintf("%s — Team %c, %.1f km, $%.1f bn\ndesign %s–%s", s.Project, 'A'+s.Team, s.Km, s.Cost/1000, y(s.DesignStart), y(s.DesignEnd))
	if !math.IsInf(s.BuildStart, 1) {
		out += fmt.Sprintf(", build %s–%s", y(s.BuildStart), y(s.Open))
	}
	if s.Waited > 0.05 {
		out += fmt.Sprintf("\npaused %.1f years for money", s.Waited)
	}
	if s.Gain > 0 {
		out += fmt.Sprintf("\n+%.1f bn pairs within the headline in its opening year", s.Gain/1e9)
	}
	return out
}

// ChartHeight is a chart's height in its own units.
func (pl *Planner) ChartHeight() float64 { return chartTop + float64(max(pl.P.Teams, 1))*rowH + 30 }

// Figure stacks the plans' charts into one SVG.
func (pl *Planner) Figure(plans []Plan, today func(year int) float64) string {
	h := pl.ChartHeight()
	gap := 24.0
	total := float64(len(plans))*(h+gap) - gap
	var b strings.Builder
	fmt.Fprintf(&b, `<svg xmlns="http://www.w3.org/2000/svg" viewBox="0 0 %.0f %.0f" width="%.0f" height="%.0f">`, chartW, total, chartW, total)
	for k, p := range plans {
		svg := pl.SVG(p, Chart{ID: fmt.Sprintf("p%d", k+1), Title: fmt.Sprintf("Plan %d", k+1), Subtitle: pl.Summarize(p, today).Subtitle(pl)})
		svg = strings.Replace(svg, `<svg xmlns="http://www.w3.org/2000/svg" `, fmt.Sprintf(`<svg y="%.0f" width="%.0f" height="%.0f" `, float64(k)*(h+gap), chartW, h), 1)
		b.WriteString(svg)
	}
	b.WriteString(`</svg>`)
	return b.String()
}
